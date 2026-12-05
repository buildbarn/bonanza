package render

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"
)

// Renderer of messages. Messages are rendered as JSON. If pretty
// printing is enabled, some types of messages are rendered using a
// syntax that is specific to them.
type Renderer struct {
	// If set, render messages for which a more human-friendly
	// representation exists in that form, as opposed to JSON. For
	// example, Starlark values are rendered using Starlark syntax,
	// and directories are rendered as a table.
	Pretty bool
	// The reference format of the objects in which the messages are
	// stored. This is needed to render weak references.
	ReferenceFormat *object.ReferenceFormat
	// Name of the type of the objects referenced by reference
	// fields that lack an object_type option.
	FallbackObjectType string
	// Registry that is used to look up the types of payloads of
	// messages of type bonanza.model.core.Any and TopLevelAny.
	Registry *reflection.Registry
	// If set, called for every message that is rendered as JSON.
	// This can be used to inspect field values while rendering.
	OnMessage func(m reflection.DynamicMessage)
}

// staticRegistry contains the message types that are referenced by
// this package, so that the options of their fields can be obtained.
var staticRegistry = sync.OnceValue(func() *reflection.Registry {
	registry, err := reflection.NewRegistry(
		model_filesystem_pb.FilesystemFileDescriptor,
		model_starlark_pb.StarlarkFileDescriptor,
	)
	if err != nil {
		panic(err)
	}
	return registry
})

// getStaticFieldDescriptor returns the descriptor of a field of a
// message type that is known at compile time. The field is identified
// by its JSON name.
func getStaticFieldDescriptor(messageName, fieldName string) reflection.FieldDescriptor {
	message, ok := staticRegistry().FindMessageByName(messageName)
	if !ok {
		panic(fmt.Sprintf("unknown message %s", messageName))
	}
	field, ok := message.FieldByJSONName(fieldName)
	if !ok {
		panic(fmt.Sprintf("message %s has no field named %s", messageName, fieldName))
	}
	return field
}

func errorf(format string, args ...any) Doc {
	return Styled(RoleError, "[ "+fmt.Sprintf(format, args...)+" ]")
}

func jsonValue(v any) Doc {
	marshaled, err := json.Marshal(v)
	if err != nil {
		return errorf("%s", err)
	}
	return Styled(RoleLiteral, string(marshaled))
}

// referenceText renders a reference to an object as a quoted string.
func referenceText(reference model_core.Decodable[object.LocalReference]) Doc {
	return Styled(RoleReference, fmt.Sprintf("%#v", model_core.DecodableLocalReferenceToString(reference)))
}

// Reference renders a reference to an object as a quoted string. If
// the type of the message contained in the object is known, the
// reference links to the object.
func Reference(reference model_core.Decodable[object.LocalReference], objectType string) Doc {
	return referenceLink(reference, objectType, referenceText(reference))
}

func referenceLink(reference model_core.Decodable[object.LocalReference], objectType string, text Doc) Doc {
	if objectType == "" {
		// Valid reference, but there is no type information.
		// Display the reference without turning it into a link.
		return text
	}
	return Link(LinkTarget{Reference: reference, ObjectType: objectType}, text)
}

// getFieldObjectType returns the name of the type of the objects
// referenced by a field, as declared using the object_type option. If
// the option is not set, the empty string is returned.
func getFieldObjectType(fieldDescriptor reflection.FieldDescriptor) string {
	objectType, ok := model_core_pb.ObjectTypeOption.GetFromField(fieldDescriptor)
	if !ok {
		return ""
	}
	return objectType.String()
}

// fieldReferenceLink renders text that links to the object referenced
// by a field of a message whose type is known at compile time, using
// the object type declared in the field's options. If the reference
// is invalid, the text is displayed without a link.
func fieldReferenceLink(reference model_core.Message[model_core_pb.DecodableReferenceView, object.LocalReference], messageName, fieldName string, text Doc) Doc {
	flattenedReference, err := model_core.FlattenDecodableReference(reference)
	if err != nil {
		return text
	}
	return referenceLink(flattenedReference, getFieldObjectType(getStaticFieldDescriptor(messageName, fieldName)), text)
}

func (r *Renderer) renderReferenceField(fieldDescriptor reflection.FieldDescriptor, reference model_core.Decodable[object.LocalReference]) Doc {
	objectType := getFieldObjectType(fieldDescriptor)
	if objectType == "" {
		objectType = r.FallbackObjectType
	}
	return Reference(reference, objectType)
}

var (
	decodableReferenceFullName     = messagetype_pb.Name((model_core_pb.DecodableReferenceView{}).Type())
	weakDecodableReferenceFullName = messagetype_pb.Name((model_core_pb.WeakDecodableReferenceView{}).Type())
	anyFullName                    = messagetype_pb.Name((model_core_pb.AnyView{}).Type())
	topLevelAnyFullName            = messagetype_pb.Name((model_core_pb.TopLevelAnyView{}).Type())
	opaqueFullName                 = messagetype_pb.Name((model_core_pb.OpaqueView{}).Type())
	durationFullName               = messagetype_pb.Name((wellknown.DurationView{}).Type())
	directoryEntryFullName         = messagetype_pb.Name((model_filesystem_pb.DirectoryEntryView{}).Type())
	functionEntryLeafFullName      = messagetype_pb.Name((model_starlark_pb.CompiledProgram_FunctionEntryView{}).Type())

	// Names of templates whose instances are rendered specially
	// when pretty printing is enabled. These are derived from
	// arbitrary instances of these templates.
	spillableTemplateName = mustGetTemplateName(messagetype_pb.Name((model_core_spill_pb.SpillableView[wellknown.EmptyView, wellknown.EmptyView]{}).Type()))
	listTemplateName      = mustGetTemplateName(messagetype_pb.Name((list_pb.ListView[wellknown.EmptyView]{}).Type()))

	// Names of the messages declared in
	// google/protobuf/wrappers.proto. When pretty printing is
	// enabled, these are rendered as the value they contain.
	wrapperFullNames = map[string]struct{}{
		messagetype_pb.Name((wellknown.BoolValueView{}).Type()):   {},
		messagetype_pb.Name((wellknown.BytesValueView{}).Type()):  {},
		messagetype_pb.Name((wellknown.DoubleValueView{}).Type()): {},
		messagetype_pb.Name((wellknown.FloatValueView{}).Type()):  {},
		messagetype_pb.Name((wellknown.Int32ValueView{}).Type()):  {},
		messagetype_pb.Name((wellknown.Int64ValueView{}).Type()):  {},
		messagetype_pb.Name((wellknown.StringValueView{}).Type()): {},
		messagetype_pb.Name((wellknown.UInt32ValueView{}).Type()): {},
		messagetype_pb.Name((wellknown.UInt64ValueView{}).Type()): {},
	}
)

// getTemplateName returns the full name of the template of which a
// message is an instance, given the full name of the message (e.g.,
// "a.Node" for "a.Node<a.Value,a.Summary>"). If the message is not an
// instance of a template, false is returned.
func getTemplateName(fullName string) (string, bool) {
	if !strings.HasSuffix(fullName, ">") {
		return "", false
	}
	depth := 0
	for i := len(fullName) - 1; i >= 0; i-- {
		switch fullName[i] {
		case '>':
			depth++
		case '<':
			depth--
			if depth == 0 {
				return fullName[:i], true
			}
		}
	}
	return "", false
}

func mustGetTemplateName(fullName string) string {
	name, ok := getTemplateName(fullName)
	if !ok {
		panic(fmt.Sprintf("message %s is not an instance of a template", fullName))
	}
	return name
}

func (r *Renderer) renderField(fieldDescriptor reflection.FieldDescriptor, value model_core.Message[reflection.DynamicValue, object.LocalReference]) Doc {
	v := value.Message
	switch fieldDescriptor.Kind() {
	// Simple scalar types for which we can just call json.Marshal().
	case reflection.BoolKind:
		return jsonValue(v.Bool())
	case reflection.Int32Kind, reflection.Int64Kind,
		reflection.Sint32Kind, reflection.Sint64Kind:
		return jsonValue(v.Int())
	case reflection.Uint32Kind, reflection.Uint64Kind:
		return jsonValue(v.Uint())
	case reflection.FloatKind, reflection.DoubleKind:
		return jsonValue(v.Float())
	case reflection.StringKind:
		return jsonValue(v.String())
	case reflection.BytesKind:
		if r.Pretty {
			return renderBytes(v.Bytes())
		}
		return jsonValue(v.Bytes())

	case reflection.MessageKind:
		message := v.Message()
		switch message.Descriptor().FullName() {
		case decodableReferenceFullName:
			if view, err := (model_core_pb.DecodableReferenceView{}).Parse(message.Region(), protorecord.DefaultMaximumDepth, value.OutgoingReferences.GetDegree()); err == nil {
				if reference, err := model_core.FlattenDecodableReference(model_core.Nested(value, view)); err == nil {
					return r.renderReferenceField(fieldDescriptor, reference)
				}
			}
		case weakDecodableReferenceFullName:
			if r.ReferenceFormat != nil {
				if view, err := (model_core_pb.WeakDecodableReferenceView{}).Parse(message.Region(), protorecord.DefaultMaximumDepth, value.OutgoingReferences.GetDegree()); err == nil {
					if reference, err := model_core.NewDecodableLocalReferenceFromWeak(*r.ReferenceFormat, view); err == nil {
						return r.renderReferenceField(fieldDescriptor, reference)
					}
				}
			}
		}

		// Recurse into message.
		return r.Message(model_core.Nested(value, message))

	case reflection.EnumKind:
		// Render an enum value as a string or integer,
		// depending on whether it corresponds to a known value.
		number := v.Enum()
		if enumValue, ok := fieldDescriptor.Enum().ValueByNumber(number); ok {
			return jsonValue(enumValue.Name())
		}
		return jsonValue(number)

	default:
		return errorf("Unknown field kind")
	}
}

// TopLevelMessage renders a message that is stored in an object of
// its own. If the message is a model_core_pb.TopLevelAny, its payload
// is rendered with an added "@type" field, similar to how protojson
// renders an anypb.Any.
func (r *Renderer) TopLevelMessage(m model_core.TopLevelMessage[reflection.DynamicMessage, object.LocalReference]) Doc {
	if m.Message.Descriptor().FullName() == topLevelAnyFullName {
		topLevelAny, err := (model_core_pb.TopLevelAnyView{}).Parse(m.Message.Region(), protorecord.DefaultMaximumDepth, m.OutgoingReferences.GetDegree())
		if err != nil {
			return errorf("%s", err)
		}
		return r.renderTopLevelAny(topLevelAny.GetType().String(), model_core.NewTopLevelMessage(topLevelAny.GetValue(), m.OutgoingReferences))
	}
	return r.Message(m.Decay())
}

// Message renders a message that is embedded in another message, or
// stored in an object of its own. If the message is a
// model_core_pb.Any, its payload is rendered with an added "@type"
// field, similar to how protojson renders an anypb.Any.
func (r *Renderer) Message(m model_core.Message[reflection.DynamicMessage, object.LocalReference]) Doc {
	switch m.Message.Descriptor().FullName() {
	case anyFullName:
		anyView, err := (model_core_pb.AnyView{}).Parse(m.Message.Region(), protorecord.DefaultMaximumDepth, m.OutgoingReferences.GetDegree())
		if err != nil {
			return errorf("%s", err)
		}
		flattened, err := model_core.FlattenAny(model_core.Nested(m, anyView))
		if err != nil {
			return errorf("%s", err)
		}
		return r.renderTopLevelAny(flattened.Message.GetType().String(), model_core.NewTopLevelMessage(flattened.Message.GetValue(), flattened.OutgoingReferences))
	case opaqueFullName:
		opaque, err := (model_core_pb.OpaqueView{}).Parse(m.Message.Region(), protorecord.DefaultMaximumDepth, m.OutgoingReferences.GetDegree())
		if err != nil {
			return errorf("%s", err)
		}
		return r.renderOpaque(model_core.Nested(m, opaque))
	}
	return r.renderMessageCommon(m, map[string]Doc{})
}

// renderTopLevelAny renders the payload of a model_core_pb.TopLevelAny
// with an added "@type" field.
func (r *Renderer) renderTopLevelAny(typeName string, value model_core.TopLevelMessage[[]byte, object.LocalReference]) Doc {
	if r.Registry == nil {
		return errorf("Cannot render message of type %s, as no registry is available", typeName)
	}
	unmarshaler, err := model_core.NewDynamicMessageUnmarshalerFromName(r.Registry, typeName)
	if err != nil {
		return errorf("%s", err)
	}
	message, err := unmarshaler.Unmarshal(value.Message, value.OutgoingReferences.GetDegree())
	if err != nil {
		return errorf("%s", err)
	}
	return r.renderMessageCommon(
		model_core.NewMessage(message, value.OutgoingReferences),
		map[string]Doc{"@type": jsonValue(typeName)},
	)
}

// renderOpaque renders a model_core_pb.Opaque. As the format of its
// payload is not known, the payload is rendered as a byte string.
// Instead of rendering the indices of the outgoing references of the
// outer message contained in the reference set, the references
// themselves are rendered, so that they can be inspected.
//
// As decoding parameters of these references are stored in the
// payload and the type of the referenced objects is unknown, the
// references are not rendered as links.
func (*Renderer) renderOpaque(m model_core.Message[model_core_pb.OpaqueView, object.LocalReference]) Doc {
	flattened, err := model_core.FlattenOpaque(m)
	if err != nil {
		return errorf("%s", err)
	}
	degree := flattened.OutgoingReferences.GetDegree()
	references := make([]Doc, 0, degree)
	for i := range degree {
		references = append(
			references,
			referenceText(model_core.Decodable[object.LocalReference]{
				Value: flattened.OutgoingReferences.GetOutgoingReference(i),
			}),
		)
	}
	return renderFields(map[string]Doc{
		"references": Sequence(Text("["), Text("]"), references, false, false),
		"value":      jsonValue(flattened.Message),
	})
}

// MessageList renders a list of messages, such as the contents of an
// object containing a list of messages.
func (r *Renderer) MessageList(list model_core.Message[[]reflection.DynamicMessage, object.LocalReference]) Doc {
	if r.Pretty {
		if d := renderPrettyList(list); d != nil {
			return d
		}
	}
	elements := make([]Doc, 0, len(list.Message))
	for _, element := range list.Message {
		elements = append(elements, r.Message(model_core.Nested(list, element)))
	}
	return Sequence(Text("["), Text("]"), elements, false, false)
}

// formatDurationJSON converts a google.protobuf.Duration to the form
// in which protojson renders it (e.g., "1.500s").
func formatDurationJSON(duration wellknown.DurationView) string {
	seconds, nanos := duration.GetSeconds(), duration.GetNanos()
	var sb strings.Builder
	sb.WriteByte('"')
	if seconds < 0 || nanos < 0 {
		sb.WriteByte('-')
		seconds, nanos = -seconds, -nanos
	}
	sb.WriteString(strconv.FormatInt(seconds, 10))
	if nanos != 0 {
		fraction := fmt.Sprintf("%09d", nanos)
		switch {
		case strings.HasSuffix(fraction, "000000"):
			fraction = fraction[:3]
		case strings.HasSuffix(fraction, "000"):
			fraction = fraction[:6]
		}
		sb.WriteByte('.')
		sb.WriteString(fraction)
	}
	sb.WriteString("s\"")
	return sb.String()
}

func (r *Renderer) renderMessageCommon(m model_core.Message[reflection.DynamicMessage, object.LocalReference], fields map[string]Doc) Doc {
	if r.Pretty {
		if d := r.renderPretty(m); d != nil {
			return d
		}
	}

	if m.Message.Descriptor().FullName() == durationFullName {
		if duration, err := (wellknown.DurationView{}).Parse(m.Message.Region(), protorecord.DefaultMaximumDepth, m.OutgoingReferences.GetDegree()); err == nil {
			return Styled(RoleLiteral, formatDurationJSON(duration))
		}
	}

	if r.OnMessage != nil {
		r.OnMessage(m.Message)
	}

	// Messages that are links don't have any fields. Render their
	// index instead.
	if m.Message.Descriptor().IsLink() {
		fields["index"] = jsonValue(m.Message.LinkIndex())
		return renderFields(fields)
	}

	// Iterate over all message fields and render their values.
	for fieldDescriptor := range m.Message.Fields() {
		var valueDoc Doc
		if fieldDescriptor.IsList() {
			valueDoc = r.renderListField(m, fieldDescriptor)
		} else {
			valueDoc = r.renderField(fieldDescriptor, model_core.Nested(m, m.Message.Get(fieldDescriptor)))
		}
		if fieldDescriptor.DebugRedact() {
			valueDoc = Secret(valueDoc)
		}
		fields[fieldDescriptor.JSONName()] = valueDoc
	}

	return renderFields(fields)
}

// renderListField renders the values of a repeated field of a message.
func (r *Renderer) renderListField(m model_core.Message[reflection.DynamicMessage, object.LocalReference], fieldDescriptor reflection.FieldDescriptor) Doc {
	values := m.Message.GetList(fieldDescriptor)
	if r.Pretty && isDirectoryEntryField(fieldDescriptor) {
		// Lists of directory entries correspond to the top
		// level of a directory's B-tree. Render them as a
		// directory.
		entries := make([]reflection.DynamicMessage, 0, values.Len())
		for value := range values.All() {
			entries = append(entries, value.Message())
		}
		if directory, ok := parseDirectoryEntries(entries, m.OutgoingReferences.GetDegree()); ok {
			return renderDirectory(model_core.Nested(m, directory) /* partial = */, false)
		}
		return errorf("Invalid directory entries")
	}

	// Repeated fields should be rendered as JSON lists.
	elements := make([]Doc, 0, values.Len())
	for value := range values.All() {
		elements = append(elements, r.renderField(fieldDescriptor, model_core.Nested(m, value)))
	}
	return Sequence(Text("["), Text("]"), elements, false, false)
}

// renderFields joins the rendered values of fields of a message
// together in a single JSON object, sorted by field name.
func renderFields(fields map[string]Doc) Doc {
	entries := make([]Doc, 0, len(fields))
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		marshaledName, err := json.Marshal(name)
		if err != nil {
			panic(err)
		}
		entries = append(
			entries,
			Concat(
				Styled(RoleFieldName, string(marshaledName)),
				Text(": "),
				fields[name],
			),
		)
	}
	return Sequence(Text("{"), Text("}"), entries, false, false)
}

// isDirectoryEntryField returns true if a field is of type
// bonanza.model.filesystem.DirectoryEntry.
func isDirectoryEntryField(fieldDescriptor reflection.FieldDescriptor) bool {
	return fieldDescriptor.Message().FullName() == directoryEntryFullName
}

// parseDirectoryEntries converts a list of messages of type
// bonanza.model.filesystem.DirectoryEntry to views.
func parseDirectoryEntries(messages []reflection.DynamicMessage, degree int) ([]model_filesystem_pb.DirectoryEntryView, bool) {
	entries := make([]model_filesystem_pb.DirectoryEntryView, 0, len(messages))
	for _, message := range messages {
		if message.Descriptor().FullName() != directoryEntryFullName {
			return nil, false
		}
		entry, err := (model_filesystem_pb.DirectoryEntryView{}).Parse(message.Region(), protorecord.DefaultMaximumDepth, degree)
		if err != nil {
			return nil, false
		}
		entries = append(entries, entry)
	}
	return entries, true
}

// renderPrettyList renders a list of messages using a representation
// that is specific to its type. It returns nil if no such
// representation exists.
func renderPrettyList(list model_core.Message[[]reflection.DynamicMessage, object.LocalReference]) Doc {
	if len(list.Message) == 0 {
		return nil
	}
	switch list.Message[0].Descriptor().FullName() {
	case directoryEntryFullName:
		// Part of a directory's B-tree. Render it as a
		// directory, keeping in mind that it may not contain
		// all of the directory's entries.
		entries, ok := parseDirectoryEntries(list.Message, list.OutgoingReferences.GetDegree())
		if !ok {
			return nil
		}
		return renderDirectory(
			model_core.Nested(list, entries),
			/* partial = */ true,
		)
	}
	return nil
}

// renderPretty renders a message using a representation that is
// specific to its type. It returns nil if no such representation
// exists, meaning the message should be rendered as JSON.
func (r *Renderer) renderPretty(m model_core.Message[reflection.DynamicMessage, object.LocalReference]) Doc {
	fullName := m.Message.Descriptor().FullName()
	if fullName == functionEntryLeafFullName {
		leaf, err := (model_starlark_pb.CompiledProgram_FunctionEntryView{}).Parse(m.Message.Region(), protorecord.DefaultMaximumDepth, m.OutgoingReferences.GetDegree())
		if err != nil {
			return nil
		}
		return renderFunctionEntryLeaf(leaf)
	}
	if _, ok := wrapperFullNames[fullName]; ok {
		return r.renderWrapper(m)
	}
	if templateName, ok := getTemplateName(fullName); ok {
		switch templateName {
		case spillableTemplateName:
			return r.renderSpillable(m)
		case listTemplateName:
			return r.renderList(m)
		}
	}
	return renderStarlark(m)
}

// renderWrapper renders an instance of one of the messages declared in
// google/protobuf/wrappers.proto as the value it contains.
func (r *Renderer) renderWrapper(m model_core.Message[reflection.DynamicMessage, object.LocalReference]) Doc {
	valueField, ok := m.Message.Descriptor().FieldByJSONName("value")
	if !ok {
		return nil
	}
	return r.renderField(valueField, model_core.Nested(m, m.Message.Get(valueField)))
}

// renderSpillable renders an instance of
// bonanza.model.core.spill.Spillable<TOuter, TInner>. Values that are
// stored inline are rendered as if the field had type TInner. Values
// that are spilled are rendered as a link to the spill object. It
// returns nil if neither is set.
func (r *Renderer) renderSpillable(m model_core.Message[reflection.DynamicMessage, object.LocalReference]) Doc {
	descriptor := m.Message.Descriptor()
	if inlineField, ok := descriptor.FieldByJSONName("inline"); ok && m.Message.Has(inlineField) {
		return r.renderField(inlineField, model_core.Nested(m, m.Message.Get(inlineField)))
	}
	if spilledField, ok := descriptor.FieldByJSONName("spilled"); ok && m.Message.Has(spilledField) {
		return Concat(
			Styled(RoleDim, "spilled into "),
			r.renderField(spilledField, model_core.Nested(m, m.Message.Get(spilledField))),
		)
	}
	return nil
}

// renderList renders an instance of
// bonanza.encoding.protorecord.list.List<T> as a list of its elements,
// omitting the message wrapping them.
func (r *Renderer) renderList(m model_core.Message[reflection.DynamicMessage, object.LocalReference]) Doc {
	elementsField, ok := m.Message.Descriptor().FieldByJSONName("elements")
	if !ok {
		return nil
	}
	return r.renderListField(m, elementsField)
}
