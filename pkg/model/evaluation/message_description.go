package evaluation

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	model_format "bonanza.build/pkg/model/format"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	model_evaluation_description_pb "bonanza.build/pkg/proto/model/evaluation/description"
)

// MessageDescriptionSegment is a part of a human readable description
// of a message.
type MessageDescriptionSegment struct {
	Text string
	// Whether the text was obtained from a field of the message, as
	// opposed to being literal text contained in the template. This
	// allows tools to display these parts differently (e.g., in a
	// monospace font).
	IsField bool
}

// MessageDescription is a human readable description of a message,
// such as "Analyzing //foo:bar" for an evaluation key.
type MessageDescription struct {
	Segments []MessageDescriptionSegment
	// If the message contains a field of type ProgressCounter, the
	// value of that field. This can be used by tools to display a
	// progress bar. This field is only set for progress messages.
	Counter model_evaluation_pb.ProgressCounterView
}

// String returns the description of the message as plain text.
func (d MessageDescription) String() string {
	var sb strings.Builder
	for _, segment := range d.Segments {
		sb.WriteString(segment.Text)
	}
	return sb.String()
}

// messageDescriptionTemplatePart is a part of a message description
// template that has been parsed. It either contains literal text, or a
// path of fields whose value needs to be substituted.
type messageDescriptionTemplatePart struct {
	literal   string
	fieldPath []reflection.FieldDescriptor
}

// compiledMessageDescription is a message description whose template
// has been parsed and validated against the message descriptor.
type compiledMessageDescription struct {
	parts []messageDescriptionTemplatePart
	// Path of fields leading to the ProgressCounter contained in the
	// message, if any.
	counterPath []reflection.FieldDescriptor
}

type compiledMessageDescriptionKey struct {
	messageDescriptor reflection.MessageDescriptor
	optionName        string
}

type compiledMessageDescriptionResult struct {
	compiledMessageDescription *compiledMessageDescription
	err                        error
}

// compiledMessageDescriptions caches the results of compiling message
// descriptions, keyed by message descriptor and the option from which
// the template was obtained.
var compiledMessageDescriptions sync.Map

var progressCounterFullName = model_format.TypeName((model_evaluation_pb.ProgressCounterView{}).Type())

// isProgressCounterField returns true if a field is a singular field of
// type ProgressCounter.
func isProgressCounterField(fieldDescriptor reflection.FieldDescriptor) bool {
	return fieldDescriptor.Kind() == reflection.MessageKind &&
		!fieldDescriptor.IsList() &&
		fieldDescriptor.Message().FullName() == progressCounterFullName
}

// isDescribableField returns true if the value of a field can be
// emitted as part of a message description.
func isDescribableField(fieldDescriptor reflection.FieldDescriptor) bool {
	if fieldDescriptor.IsMap() {
		return false
	}
	switch fieldDescriptor.Kind() {
	case reflection.BytesKind:
		return false
	case reflection.MessageKind:
		return isProgressCounterField(fieldDescriptor)
	default:
		return true
	}
}

// compileMessageDescriptionTemplate parses a message description
// template and resolves all placeholders to fields of the provided
// message.
func compileMessageDescriptionTemplate(messageDescriptor reflection.MessageDescriptor, template string) ([]messageDescriptionTemplatePart, error) {
	var parts []messageDescriptionTemplatePart
	var literal strings.Builder
	for len(template) > 0 {
		switch {
		case strings.HasPrefix(template, "{{"):
			literal.WriteByte('{')
			template = template[2:]
		case strings.HasPrefix(template, "}}"):
			literal.WriteByte('}')
			template = template[2:]
		case template[0] == '}':
			return nil, fmt.Errorf("unmatched \"}\" in template")
		case template[0] == '{':
			end := strings.IndexByte(template, '}')
			if end < 0 {
				return nil, fmt.Errorf("unterminated placeholder in template")
			}
			placeholder := template[1:end]
			template = template[end+1:]

			// Resolve the placeholder to a path of fields.
			var fieldPath []reflection.FieldDescriptor
			currentMessageDescriptor := messageDescriptor
			fieldNames := strings.Split(placeholder, ".")
			for i, fieldName := range fieldNames {
				if !currentMessageDescriptor.IsValid() {
					return nil, fmt.Errorf("placeholder %#v refers to a field contained in a field that is not a singular message", placeholder)
				}
				fieldDescriptor, ok := currentMessageDescriptor.FieldByJSONName(fieldName)
				if !ok {
					return nil, fmt.Errorf("placeholder %#v refers to field %#v, which does not exist in message %s", placeholder, fieldName, currentMessageDescriptor.FullName())
				}
				fieldPath = append(fieldPath, fieldDescriptor)
				if fieldDescriptor.Kind() == reflection.MessageKind && !fieldDescriptor.IsList() {
					currentMessageDescriptor = fieldDescriptor.Message()
				} else {
					currentMessageDescriptor = reflection.MessageDescriptor{}
				}
				if i == len(fieldNames)-1 && !isDescribableField(fieldDescriptor) {
					return nil, fmt.Errorf("placeholder %#v refers to field %#v, which is not of a scalar type", placeholder, fieldName)
				}
			}

			if literal.Len() > 0 {
				parts = append(parts, messageDescriptionTemplatePart{literal: literal.String()})
				literal.Reset()
			}
			parts = append(parts, messageDescriptionTemplatePart{fieldPath: fieldPath})
		default:
			end := strings.IndexAny(template, "{}")
			if end < 0 {
				end = len(template)
			}
			literal.WriteString(template[:end])
			template = template[end:]
		}
	}
	if literal.Len() > 0 {
		parts = append(parts, messageDescriptionTemplatePart{literal: literal.String()})
	}
	return parts, nil
}

// describeField returns the name of a field that is used in error
// messages, consisting of the name of the message and the field.
func describeField(fieldDescriptor reflection.FieldDescriptor) string {
	return fieldDescriptor.ContainingMessage().FullName() + "." + fieldDescriptor.JSONName()
}

// findProgressCounter traverses a progress message type and returns the
// path of fields leading to the ProgressCounter contained in it, if
// any. As progress messages may not contain any references to objects,
// this function also rejects message types that may contain them.
func findProgressCounter(messageDescriptor reflection.MessageDescriptor, path []reflection.FieldDescriptor, visited map[reflection.MessageDescriptor]struct{}, counterPath *[]reflection.FieldDescriptor) error {
	if _, ok := visited[messageDescriptor]; ok {
		return nil
	}
	visited[messageDescriptor] = struct{}{}
	defer delete(visited, messageDescriptor)

	for fieldDescriptor := range messageDescriptor.Fields() {
		if fieldDescriptor.Kind() != reflection.MessageKind {
			continue
		}
		fieldPath := append(append([]reflection.FieldDescriptor(nil), path...), fieldDescriptor)
		fieldMessageDescriptor := fieldDescriptor.Message()
		if fieldMessageDescriptor.FullName() == progressCounterFullName {
			if fieldDescriptor.IsList() {
				return fmt.Errorf("field %s is a repeated field of type %s", describeField(fieldDescriptor), progressCounterFullName)
			}
			if *counterPath != nil {
				return fmt.Errorf("fields %s and %s are both of type %s", describeField((*counterPath)[len(*counterPath)-1]), describeField(fieldDescriptor), progressCounterFullName)
			}
			*counterPath = fieldPath
			continue
		}
		// Message types embedded in this one are checked
		// recursively below.
		if fieldMessageDescriptor.IsLink() || fieldMessageDescriptor.IsLinkSet() {
			return fmt.Errorf("field %s is of type %s, which refers to objects", describeField(fieldDescriptor), fieldMessageDescriptor.FullName())
		}
		if fieldDescriptor.IsList() {
			// Counters contained in repeated fields cannot
			// be traversed.
			var nestedCounterPath []reflection.FieldDescriptor
			if err := findProgressCounter(fieldMessageDescriptor, nil, visited, &nestedCounterPath); err != nil {
				return err
			}
			if nestedCounterPath != nil {
				return fmt.Errorf("field %s is a repeated field containing a field of type %s", describeField(fieldDescriptor), progressCounterFullName)
			}
			continue
		}
		if err := findProgressCounter(fieldMessageDescriptor, fieldPath, visited, counterPath); err != nil {
			return err
		}
	}
	return nil
}

// getCompiledMessageDescription returns the compiled message
// description of a given message type, obtained from a given message
// option. If the message type does not have the option set, nil is
// returned.
func getCompiledMessageDescription(messageDescriptor reflection.MessageDescriptor, option reflection.Option[model_evaluation_description_pb.MessageDescriptionView]) (*compiledMessageDescription, error) {
	cacheKey := compiledMessageDescriptionKey{
		messageDescriptor: messageDescriptor,
		optionName:        option.Name(),
	}
	if result, ok := compiledMessageDescriptions.Load(cacheKey); ok {
		r := result.(compiledMessageDescriptionResult)
		return r.compiledMessageDescription, r.err
	}

	var result compiledMessageDescriptionResult
	if messageDescription, ok := option.GetFromMessage(messageDescriptor); ok {
		if parts, err := compileMessageDescriptionTemplate(messageDescriptor, messageDescription.GetTemplate()); err != nil {
			result.err = fmt.Errorf("invalid %s of message %s: %w", option.Name(), messageDescriptor.FullName(), err)
		} else {
			compiled := &compiledMessageDescription{parts: parts}
			if option.Name() == model_evaluation_description_pb.ProgressDescriptionOption.Name() {
				if err := findProgressCounter(messageDescriptor, nil, map[reflection.MessageDescriptor]struct{}{}, &compiled.counterPath); err != nil {
					result.err = fmt.Errorf("invalid progress message %s: %w", messageDescriptor.FullName(), err)
				}
			}
			if result.err == nil {
				result.compiledMessageDescription = compiled
			}
		}
	}
	compiledMessageDescriptions.Store(cacheKey, result)
	return result.compiledMessageDescription, result.err
}

// ValidateKeyDescription checks whether a message type has a key
// description, and whether its template is valid. This can be used by
// tests to ensure that all keys have valid descriptions.
func ValidateKeyDescription(messageDescriptor reflection.MessageDescriptor) (bool, error) {
	compiledMessageDescription, err := getCompiledMessageDescription(messageDescriptor, model_evaluation_description_pb.KeyDescriptionOption)
	return compiledMessageDescription != nil, err
}

// ValidateProgressDescription checks whether a message type has a
// progress description, whether its template is valid, and whether the
// message type is suitable for reporting progress. Messages used to
// report progress may not contain references to objects, and may
// contain at most one ProgressCounter.
func ValidateProgressDescription(messageDescriptor reflection.MessageDescriptor) (bool, error) {
	compiledMessageDescription, err := getCompiledMessageDescription(messageDescriptor, model_evaluation_description_pb.ProgressDescriptionOption)
	return compiledMessageDescription != nil, err
}

// formatSize formats a size in bytes using binary prefixes (e.g.,
// "12.3 MiB").
func formatSize(sizeBytes uint64) string {
	if sizeBytes < 1024 {
		return strconv.FormatUint(sizeBytes, 10) + " B"
	}
	size := float64(sizeBytes)
	for _, unit := range []string{"KiB", "MiB", "GiB", "TiB", "PiB"} {
		size /= 1024
		if size < 1024 || unit == "PiB" {
			return strconv.FormatFloat(size, 'f', 1, 64) + " " + unit
		}
	}
	panic("unreachable")
}

// formatProgressCounter converts a ProgressCounter to text (e.g.,
// "12.3 MiB of 40.1 MiB").
func formatProgressCounter(counter model_evaluation_pb.ProgressCounterView) string {
	format := func(v uint64) string { return strconv.FormatUint(v, 10) }
	if counter.GetUnit() == model_evaluation_pb.ProgressCounter_BYTES {
		format = formatSize
	}
	if counter.GetTotal() == 0 {
		return format(counter.GetCurrent())
	}
	return format(counter.GetCurrent()) + " of " + format(counter.GetTotal())
}

// getProgressCounter provides access to a ProgressCounter that is
// contained in a dynamic message. If the message is not set, a view
// that is not set is returned.
func getProgressCounter(message reflection.DynamicMessage) model_evaluation_pb.ProgressCounterView {
	if !message.IsSet() {
		return model_evaluation_pb.ProgressCounterView{}
	}
	// Progress counters don't contain any links.
	counter, err := protorecord.Parse[model_evaluation_pb.ProgressCounterView](message.Raw(), 0)
	if err != nil {
		return model_evaluation_pb.ProgressCounterView{}
	}
	return counter
}

// formatMessageDescriptionScalar converts a single scalar value
// contained in a field of a message to text.
func formatMessageDescriptionScalar(fieldDescriptor reflection.FieldDescriptor, value reflection.DynamicValue) string {
	switch fieldDescriptor.Kind() {
	case reflection.BoolKind:
		return strconv.FormatBool(value.Bool())
	case reflection.Int32Kind, reflection.Sint32Kind, reflection.Int64Kind, reflection.Sint64Kind, reflection.Sfixed32Kind, reflection.Sfixed64Kind:
		return strconv.FormatInt(value.Int(), 10)
	case reflection.Uint32Kind, reflection.Uint64Kind, reflection.Fixed32Kind, reflection.Fixed64Kind:
		return strconv.FormatUint(value.Uint(), 10)
	case reflection.EnumKind:
		if enumValue, ok := fieldDescriptor.Enum().ValueByNumber(value.Enum()); ok {
			return enumValue.Name()
		}
		return strconv.FormatInt(int64(value.Enum()), 10)
	case reflection.FloatKind, reflection.DoubleKind:
		return strconv.FormatFloat(value.Float(), 'g', -1, 64)
	case reflection.MessageKind:
		return formatProgressCounter(getProgressCounter(value.Message()))
	default:
		return value.String()
	}
}

// getFieldPathParent traverses into nested messages to obtain the
// message containing the last field of a path. Unset messages yield
// default values for all of their fields.
func getFieldPathParent(message reflection.DynamicMessage, fieldPath []reflection.FieldDescriptor) reflection.DynamicMessage {
	for _, fieldDescriptor := range fieldPath[:len(fieldPath)-1] {
		message = message.Get(fieldDescriptor).Message()
	}
	return message
}

func describeMessage(message reflection.DynamicMessage, option reflection.Option[model_evaluation_description_pb.MessageDescriptionView]) (MessageDescription, bool, error) {
	compiledMessageDescription, err := getCompiledMessageDescription(message.Descriptor(), option)
	if err != nil {
		return MessageDescription{}, false, err
	}
	if compiledMessageDescription == nil {
		return MessageDescription{}, false, nil
	}

	segments := make([]MessageDescriptionSegment, 0, len(compiledMessageDescription.parts))
	for _, part := range compiledMessageDescription.parts {
		if part.fieldPath == nil {
			segments = append(segments, MessageDescriptionSegment{Text: part.literal})
			continue
		}

		fieldDescriptor := part.fieldPath[len(part.fieldPath)-1]
		parent := getFieldPathParent(message, part.fieldPath)
		var text string
		if fieldDescriptor.IsList() {
			list := parent.GetList(fieldDescriptor)
			elements := make([]string, 0, list.Len())
			for value := range list.All() {
				elements = append(elements, formatMessageDescriptionScalar(fieldDescriptor, value))
			}
			text = strings.Join(elements, ", ")
		} else {
			text = formatMessageDescriptionScalar(fieldDescriptor, parent.Get(fieldDescriptor))
		}
		segments = append(segments, MessageDescriptionSegment{
			Text:    text,
			IsField: true,
		})
	}

	description := MessageDescription{Segments: segments}
	if counterPath := compiledMessageDescription.counterPath; counterPath != nil {
		counterField := counterPath[len(counterPath)-1]
		description.Counter = getProgressCounter(getFieldPathParent(message, counterPath).Get(counterField).Message())
	}
	return description, true, nil
}

// DescribeKey returns a human readable description of an evaluation
// key. If the message type of the key has no key description, false
// is returned.
func DescribeKey(key reflection.DynamicMessage) (MessageDescription, bool, error) {
	return describeMessage(key, model_evaluation_description_pb.KeyDescriptionOption)
}

// DescribeProgress returns a human readable description of a message
// that was reported by an evaluation function to indicate the progress
// of evaluating a key. If the message type has no progress
// description, false is returned.
func DescribeProgress(progress reflection.DynamicMessage) (MessageDescription, bool, error) {
	return describeMessage(progress, model_evaluation_description_pb.ProgressDescriptionOption)
}
