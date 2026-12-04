package reflection

import (
	"fmt"
	"strings"
	"sync"

	"bonanza.build/pkg/encoding/protorecord"
	descriptor_pb "bonanza.build/pkg/proto/encoding/protorecord/descriptor"
)

// This file implements the expansion of instances of templates.
// Descriptors of templates refer to type parameters, meaning they can't
// be used to process messages directly. When an instance of a template
// is requested, a descriptor of a synthetic file is created, containing
// the instance and the messages nested in it, in which type parameters
// have been replaced by the type arguments.
//
// Descriptors don't contain any links, meaning that all records are
// constructed with field layouts that indicate the absence of links.

// Numbers of the fields of the messages declared in descriptor.proto
// that are modified when expanding templates.
const (
	fileFieldMessages protorecord.FieldNumber = 1
	fileFieldPackage  protorecord.FieldNumber = 3

	messageFieldFullName           protorecord.FieldNumber = 1
	messageFieldFields             protorecord.FieldNumber = 2
	messageFieldOptions            protorecord.FieldNumber = 4
	messageFieldTypeParameterCount protorecord.FieldNumber = 7

	fieldFieldTypeFile      protorecord.FieldNumber = 5
	fieldFieldTypeIndex     protorecord.FieldNumber = 6
	fieldFieldOptions       protorecord.FieldNumber = 7
	fieldFieldTypeParameter protorecord.FieldNumber = 8
	fieldFieldTypeArguments protorecord.FieldNumber = 9

	optionFieldValue           protorecord.FieldNumber = 2
	optionFieldTypeExpressions protorecord.FieldNumber = 3

	typeFieldPackage  protorecord.FieldNumber = 1
	typeFieldMessages protorecord.FieldNumber = 2

	typeMessageFieldName      protorecord.FieldNumber = 1
	typeMessageFieldArguments protorecord.FieldNumber = 2
)

// recordField is a field of a record that is being rewritten.
type recordField struct {
	number  protorecord.FieldNumber
	payload []byte
	layout  protorecord.FieldLayout
	// Whether the field is present, even if its payload is empty.
	// This is the case for fields having explicit presence that are
	// set to their zero value.
	present bool
}

// readRecordFields returns the fields of a record that does not contain
// any links.
func readRecordFields(b []byte) []recordField {
	region, err := protorecord.NewRegion(b)
	if err != nil {
		panic(fmt.Sprintf("invalid record in descriptor: %s", err))
	}
	r, err := protorecord.ParseRecord(region)
	if err != nil {
		panic(fmt.Sprintf("invalid record in descriptor: %s", err))
	}
	var fields []recordField
	for number, field := range r.Fields() {
		fields = append(fields, recordField{
			number:  number,
			payload: field.Region.Raw(),
			layout:  field.Layout,
			present: true,
		})
	}
	return fields
}

// appendRecordFields appends a record containing a list of fields,
// which must be sorted by number. Fields that are not present are
// omitted.
func appendRecordFields(dst []byte, fields []recordField) []byte {
	var mask uint64
	var sizes []int
	var layouts []protorecord.FieldLayout
	var payloads [][]byte
	for _, field := range fields {
		if !field.present {
			continue
		}
		mask |= protorecord.RecordFieldBit(field.number)
		sizes = append(sizes, len(field.payload))
		layouts = append(layouts, field.layout)
		payloads = append(payloads, field.payload)
	}
	if mask == 0 {
		return dst
	}
	return protorecord.AppendRecord(dst, mask, sizes, layouts, func(dst []byte, i int) []byte {
		return append(dst, payloads[i]...)
	})
}

// elementsOf returns the elements of a repeated field. A field holding
// a single element is stored as if it were singular.
func elementsOf(field recordField) [][]byte {
	if field.layout == protorecord.FieldLayoutListOfFlaggedElements {
		r, err := protorecord.NewRegion(field.payload)
		if err != nil {
			panic(err)
		}
		l := protorecord.NewValidatedList(r)
		elements := make([][]byte, 0, l.Len())
		for i := range l.Len() {
			elements = append(elements, l.At(i).Raw())
		}
		return elements
	}
	return [][]byte{field.payload}
}

// repeatedField creates a repeated field holding a list of elements.
func repeatedField(number protorecord.FieldNumber, elements [][]byte) recordField {
	switch len(elements) {
	case 0:
		return recordField{number: number}
	case 1:
		return recordField{number: number, payload: elements[0], layout: protorecord.FieldLayoutValueWithoutLinks, present: true}
	default:
		sizes := make([]int, 0, len(elements))
		for _, element := range elements {
			sizes = append(sizes, len(element))
		}
		return recordField{
			number: number,
			payload: protorecord.AppendList(nil, sizes, protorecord.NoLinks, func(dst []byte, i int) []byte {
				return append(dst, elements[i]...)
			}),
			layout:  protorecord.FieldLayoutListOfFlaggedElements,
			present: true,
		}
	}
}

// setRecordField replaces or adds a field to a list of fields that is
// sorted by number. Fields set to an empty payload are removed.
func setRecordField(fields []recordField, field recordField) []recordField {
	for i := range fields {
		if fields[i].number == field.number {
			fields[i] = field
			return fields
		}
		if fields[i].number > field.number {
			return append(fields[:i], append([]recordField{field}, fields[i:]...)...)
		}
	}
	return append(fields, field)
}

// uintField creates an unsigned integer field having implicit
// presence, meaning that it is omitted if its value is zero.
func uintField(number protorecord.FieldNumber, v uint64) recordField {
	return recordField{number: number, payload: protorecord.AppendUint(nil, v), present: v != 0}
}

// stringField creates a string field having implicit presence.
func stringField(number protorecord.FieldNumber, v string) recordField {
	return recordField{number: number, payload: []byte(v), present: v != ""}
}

// getRecordField returns a field of a record, if present.
func getRecordField(fields []recordField, number protorecord.FieldNumber) (recordField, bool) {
	for _, field := range fields {
		if field.number == number {
			return field, true
		}
	}
	return recordField{}, false
}

// typeMessage is a message contained in the name of a type, together
// with the marshaled types of its type arguments.
type typeMessage struct {
	name      string
	arguments [][]byte
}

// marshalType marshals a message of type
// bonanza.encoding.protorecord.messagetype.Type.
func marshalType(packageName string, messages []typeMessage) []byte {
	encodedMessages := make([][]byte, 0, len(messages))
	for _, message := range messages {
		encodedMessages = append(encodedMessages, appendRecordFields(nil, []recordField{
			stringField(typeMessageFieldName, message.name),
			repeatedField(typeMessageFieldArguments, message.arguments),
		}))
	}
	return appendRecordFields(nil, []recordField{
		stringField(typeFieldPackage, packageName),
		repeatedField(typeFieldMessages, encodedMessages),
	})
}

// splitMessageNames splits the name of a message that is not an
// instance of a template, relative to its package, into the names of
// the message and the messages enclosing it.
func splitMessageNames(packageName, fullName string) []typeMessage {
	relativeName := fullName
	if packageName != "" {
		relativeName = strings.TrimPrefix(fullName, packageName+".")
	}
	var messages []typeMessage
	for _, name := range strings.Split(relativeName, ".") {
		messages = append(messages, typeMessage{name: name})
	}
	return messages
}

// substituteTypeExpression converts a type expression to a concrete
// type, by replacing type parameters by type arguments. The result is
// a marshaled bonanza.encoding.protorecord.messagetype.Type.
func substituteTypeExpression(expression descriptor_pb.TypeExpressionView, bindings []MessageDescriptor) ([]byte, error) {
	if expression.HasParameter() {
		argument, err := bindTypeParameter(bindings, expression.GetParameter())
		if err != nil {
			return nil, err
		}
		return argument.marshaledType(), nil
	}
	var messages []typeMessage
	for message := range expression.GetMessages().Values() {
		m := typeMessage{name: message.GetName()}
		for argument := range message.GetArguments().Values() {
			substituted, err := substituteTypeExpression(argument, bindings)
			if err != nil {
				return nil, err
			}
			m.arguments = append(m.arguments, substituted)
		}
		messages = append(messages, m)
	}
	return marshalType(expression.GetPackage(), messages), nil
}

// rewriteRecordAt replaces a message contained in a record at a given
// location.
func rewriteRecordAt(b []byte, steps []descriptor_pb.OptionLocation_StepView, replace func([]byte) ([]byte, error)) ([]byte, error) {
	if len(steps) == 0 {
		return replace(b)
	}
	step := steps[0]
	fields := readRecordFields(b)
	field, ok := getRecordField(fields, protorecord.FieldNumber(step.GetNumber()))
	if !ok {
		return nil, fmt.Errorf("field %d is not present", step.GetNumber())
	}
	elements := elementsOf(field)
	index := int(step.GetIndex())
	if index >= len(elements) {
		return nil, fmt.Errorf("field %d has %d elements, while element %d is requested", step.GetNumber(), len(elements), index)
	}
	rewritten, err := rewriteRecordAt(elements[index], steps[1:], replace)
	if err != nil {
		return nil, err
	}
	elements = append([][]byte(nil), elements...)
	elements[index] = rewritten
	if field.layout == protorecord.FieldLayoutListOfFlaggedElements {
		fields = setRecordField(fields, repeatedField(field.number, elements))
	} else {
		fields = setRecordField(fields, recordField{number: field.number, payload: rewritten, layout: field.layout, present: true})
	}
	return appendRecordFields(nil, fields), nil
}

// parseInstanceName splits the canonical name of an instance of a
// template (e.g., "pkg.Node<a.Value,a.Summary>.Parent") into the full
// name of the template, the canonical names of the type arguments, and
// the name of the nested message, if any (e.g., ".Parent").
func parseInstanceName(name string) (string, []string, string, bool) {
	start := strings.IndexByte(name, '<')
	if start < 0 {
		return "", nil, "", false
	}
	var arguments []string
	depth := 0
	argumentStart := start + 1
	for i := start; i < len(name); i++ {
		switch name[i] {
		case '<':
			depth++
		case ',':
			if depth == 1 {
				arguments = append(arguments, name[argumentStart:i])
				argumentStart = i + 1
			}
		case '>':
			depth--
			if depth == 0 {
				arguments = append(arguments, name[argumentStart:i])
				suffix := name[i+1:]
				if suffix != "" && suffix[0] != '.' {
					return "", nil, "", false
				}
				return name[:start], arguments, suffix, true
			}
		}
	}
	return "", nil, "", false
}

// instances contains the files created by expanding instances of
// templates. As descriptors are generated at compile time and are
// shared by all registries, instances are expanded and cached
// process-wide.
var instances = struct {
	lock  sync.Mutex
	files map[string]*FileDescriptor
}{
	files: map[string]*FileDescriptor{},
}

// instanceKey returns a key that uniquely identifies an instance of a
// template, given the descriptors of the template and its type
// arguments.
func instanceKey(template MessageDescriptor, arguments []MessageDescriptor) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%p:%d", template.file, template.index)
	for _, argument := range arguments {
		fmt.Fprintf(&b, ",%p:%d", argument.file, argument.index)
	}
	return b.String()
}

// bindTypeParameter returns the type argument for a type parameter,
// given its index.
func bindTypeParameter(bindings []MessageDescriptor, index uint32) (MessageDescriptor, error) {
	if int(index) >= len(bindings) {
		return MessageDescriptor{}, fmt.Errorf("type parameter %d does not exist, as only %d type arguments are provided", index, len(bindings))
	}
	return bindings[index], nil
}

// resolveTypeReference resolves a reference to a type argument, which
// is relative to a given file. Type parameters are resolved using the
// provided bindings. instances.lock must be held.
func resolveTypeReference(file *FileDescriptor, reference descriptor_pb.TypeReferenceView, bindings []MessageDescriptor) (MessageDescriptor, error) {
	if reference.HasParameter() {
		return bindTypeParameter(bindings, reference.GetParameter())
	}
	target := file.resolveFile(int(reference.GetFile())).Message(int(reference.GetIndex()))
	if reference.GetArguments().IsEmpty() {
		return target, nil
	}
	return resolveInstance(file, target, reference.GetArguments(), bindings)
}

// resolveInstance returns the descriptor of a message belonging to an
// instance of a template, given the descriptor of the message belonging
// to the template, and references to the type arguments.
// instances.lock must be held.
func resolveInstance(file *FileDescriptor, target MessageDescriptor, references protorecord.RepeatedMessage[descriptor_pb.TypeReferenceView], bindings []MessageDescriptor) (MessageDescriptor, error) {
	template, ok := target.template()
	if !ok {
		return MessageDescriptor{}, fmt.Errorf("message %s has type arguments, but is not a template or nested in one", target.FullName())
	}
	arguments := make([]MessageDescriptor, 0, references.Len())
	for reference := range references.Values() {
		argument, err := resolveTypeReference(file, reference, bindings)
		if err != nil {
			return MessageDescriptor{}, err
		}
		arguments = append(arguments, argument)
	}
	instance, err := instantiate(template, arguments)
	if err != nil {
		return MessageDescriptor{}, err
	}
	return instance.Message(target.index - template.index), nil
}

// instantiate returns a file containing an instance of a template and
// the messages nested in it, in which type parameters have been
// replaced by type arguments. instances.lock must be held.
func instantiate(template MessageDescriptor, arguments []MessageDescriptor) (*FileDescriptor, error) {
	key := instanceKey(template, arguments)
	if file, ok := instances.files[key]; ok {
		return file, nil
	}
	templateName := template.FullName()
	if count := template.TypeParameterCount(); count != len(arguments) {
		return nil, fmt.Errorf("template %s has %d type parameters, while %d type arguments are provided", templateName, count, len(arguments))
	}
	bindings := arguments
	argumentNames := make([]string, 0, len(arguments))
	argumentTypes := make([][]byte, 0, len(arguments))
	for _, argument := range arguments {
		argumentNames = append(argumentNames, argument.FullName())
		argumentTypes = append(argumentTypes, argument.marshaledType())
	}
	instanceName := templateName + "<" + strings.Join(argumentNames, ",") + ">"

	// Compute the types of the instance and the messages nested in
	// it. These are stored before the descriptors of the messages
	// are created, so that instances that refer to each other can be
	// expanded.
	templateFile := template.file
	first, last := template.index, templateGroupEnd(templateFile, template)
	templateMessages := splitMessageNames(templateFile.Package(), templateName)
	templateMessages[len(templateMessages)-1].arguments = argumentTypes
	file := &FileDescriptor{}
	for index := first; index < last; index++ {
		var marshaledType []byte
		if name := templateFile.Message(index).FullName(); name != "" {
			typeMessages := append([]typeMessage(nil), templateMessages...)
			if relativeName := strings.TrimPrefix(name, templateName); relativeName != "" {
				typeMessages = append(typeMessages, typeMessage{name: relativeName[1:]})
			}
			marshaledType = marshalType(templateFile.Package(), typeMessages)
		}
		file.types = append(file.types, marshaledType)
	}
	instances.files[key] = file

	// The template's file is the first dependency, so that
	// references to messages declared in it can be preserved.
	dependencyIndices := map[*FileDescriptor]int{}
	fileReference := func(f *FileDescriptor) uint64 {
		if f == file {
			return 0
		}
		index, ok := dependencyIndices[f]
		if !ok {
			index = len(file.dependencies)
			file.dependencies = append(file.dependencies, f)
			dependencyIndices[f] = index
		}
		return uint64(index) + 1
	}
	fileReference(templateFile)

	messages := make([][]byte, 0, last-first)
	for index := first; index < last; index++ {
		templateMessage := templateFile.Message(index)
		messageFields := readRecordFields(templateMessage.record().Raw())
		messageFields = setRecordField(messageFields, recordField{number: messageFieldTypeParameterCount})
		if name := templateMessage.FullName(); name != "" {
			messageFields = setRecordField(messageFields, stringField(messageFieldFullName, instanceName+strings.TrimPrefix(name, templateName)))
		}

		// Fields of the message.
		if fieldsField, ok := getRecordField(messageFields, messageFieldFields); ok {
			var fieldRecords [][]byte
			for i, fieldRecord := range elementsOf(fieldsField) {
				rewritten, err := instantiateField(templateMessage.Field(i), fieldRecord, bindings, fileReference)
				if err != nil {
					delete(instances.files, key)
					return nil, fmt.Errorf("field %s of message %s: %w", templateMessage.Field(i).JSONName(), templateMessage.FullName(), err)
				}
				fieldRecords = append(fieldRecords, rewritten)
			}
			messageFields = setRecordField(messageFields, repeatedField(messageFieldFields, fieldRecords))
		}

		// Options of the message.
		if optionsField, ok := getRecordField(messageFields, messageFieldOptions); ok {
			options, err := instantiateOptions(optionsField, bindings)
			if err != nil {
				delete(instances.files, key)
				return nil, fmt.Errorf("options of message %s: %w", templateMessage.FullName(), err)
			}
			messageFields = setRecordField(messageFields, repeatedField(messageFieldOptions, options))
		}
		messages = append(messages, appendRecordFields(nil, messageFields))
	}

	file.record = descriptor_pb.FileRecordView{
		Message: protorecord.NewValidatedMessage(appendRecordFields(nil, []recordField{
			repeatedField(fileFieldMessages, messages),
			stringField(fileFieldPackage, templateFile.Package()),
		})),
	}
	return file, nil
}

// instantiateField rewrites the descriptor of a field of a message
// belonging to a template, so that it no longer refers to type
// parameters. instances.lock must be held.
func instantiateField(field FieldDescriptor, fieldRecord []byte, bindings []MessageDescriptor, fileReference func(*FileDescriptor) uint64) ([]byte, error) {
	record := field.record()
	fields := readRecordFields(fieldRecord)
	fields = setRecordField(fields, recordField{number: fieldFieldTypeParameter})
	fields = setRecordField(fields, recordField{number: fieldFieldTypeArguments})
	setTypeReference := func(m MessageDescriptor) {
		fields = setRecordField(fields, uintField(fieldFieldTypeFile, fileReference(m.file)))
		fields = setRecordField(fields, uintField(fieldFieldTypeIndex, uint64(m.index)))
	}

	switch {
	case record.HasTypeParameter():
		// The type of the field is a type parameter.
		argument, err := bindTypeParameter(bindings, record.GetTypeParameter())
		if err != nil {
			return nil, err
		}
		setTypeReference(argument)
	case !record.GetTypeArguments().IsEmpty():
		// The type of the field is an instance of a template, or
		// a message nested in it.
		file, index := field.typeReference()
		resolved, err := resolveInstance(field.message.file, file.Message(index), record.GetTypeArguments(), bindings)
		if err != nil {
			return nil, err
		}
		setTypeReference(resolved)
	case record.GetKind() == MessageKind:
		// The type of the field doesn't depend on type
		// parameters, but needs to be referenced relative to the
		// file of the instance.
		file, index := field.typeReference()
		setTypeReference(file.Message(index))
	case record.GetKind() == EnumKind:
		file, index := field.typeReference()
		fields = setRecordField(fields, uintField(fieldFieldTypeFile, fileReference(file)))
		fields = setRecordField(fields, uintField(fieldFieldTypeIndex, uint64(index)))
	}

	// Options of the field.
	if optionsField, ok := getRecordField(fields, fieldFieldOptions); ok {
		options, err := instantiateOptions(optionsField, bindings)
		if err != nil {
			return nil, err
		}
		fields = setRecordField(fields, repeatedField(fieldFieldOptions, options))
	}
	return appendRecordFields(nil, fields), nil
}

// instantiateOptions replaces the type expressions contained in the
// values of options that refer to type parameters by concrete types.
func instantiateOptions(optionsField recordField, bindings []MessageDescriptor) ([][]byte, error) {
	var options [][]byte
	for _, optionRecord := range elementsOf(optionsField) {
		option := descriptor_pb.OptionRecordView{Message: protorecord.NewValidatedMessage(optionRecord)}
		locations := option.GetTypeExpressions()
		if locations.IsEmpty() {
			options = append(options, optionRecord)
			continue
		}
		value := option.GetValue()
		for location := range locations.Values() {
			var err error
			value, err = rewriteRecordAt(value, location.GetSteps().ToSlice(), func(b []byte) ([]byte, error) {
				return substituteTypeExpression(descriptor_pb.TypeExpressionView{Message: protorecord.NewValidatedMessage(b)}, bindings)
			})
			if err != nil {
				return nil, fmt.Errorf("option %s: %w", option.GetName(), err)
			}
		}
		optionFields := readRecordFields(optionRecord)
		optionFields = setRecordField(optionFields, recordField{number: optionFieldTypeExpressions})
		optionFields = setRecordField(optionFields, recordField{number: optionFieldValue, payload: value, present: len(value) > 0})
		options = append(options, appendRecordFields(nil, optionFields))
	}
	return options, nil
}
