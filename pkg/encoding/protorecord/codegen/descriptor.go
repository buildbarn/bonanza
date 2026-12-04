package codegen

import (
	"fmt"

	"bonanza.build/pkg/encoding/protorecord"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// Descriptors of .proto files are stored as records, using the schema
// declared in pkg/proto/encoding/protorecord/descriptor/descriptor.proto. They
// are read using the views generated for that schema, through package
// bonanza.build/pkg/encoding/protorecord/reflection. As protoc-gen-go-view
// itself depends on this package, descriptors are written without
// depending on generated code. The numbers of the fields are repeated
// below. TestDescriptorsValid in package reflection checks that the
// descriptors written are consistent with the schema.
const (
	fileFieldMessages protorecord.FieldNumber = 1
	fileFieldEnums    protorecord.FieldNumber = 2
	fileFieldPackage  protorecord.FieldNumber = 3

	messageFieldFullName           protorecord.FieldNumber = 1
	messageFieldFields             protorecord.FieldNumber = 2
	messageFieldOptions            protorecord.FieldNumber = 4
	messageFieldIsLink             protorecord.FieldNumber = 5
	messageFieldIsLinkSet          protorecord.FieldNumber = 6
	messageFieldTypeParameterCount protorecord.FieldNumber = 7

	fieldFieldName          protorecord.FieldNumber = 1
	fieldFieldNumber        protorecord.FieldNumber = 2
	fieldFieldKind          protorecord.FieldNumber = 3
	fieldFieldFlags         protorecord.FieldNumber = 4
	fieldFieldTypeFile      protorecord.FieldNumber = 5
	fieldFieldTypeIndex     protorecord.FieldNumber = 6
	fieldFieldOptions       protorecord.FieldNumber = 7
	fieldFieldTypeParameter protorecord.FieldNumber = 8
	fieldFieldTypeArguments protorecord.FieldNumber = 9

	enumFieldValues protorecord.FieldNumber = 1

	enumValueFieldName   protorecord.FieldNumber = 1
	enumValueFieldNumber protorecord.FieldNumber = 2

	optionFieldName            protorecord.FieldNumber = 1
	optionFieldValue           protorecord.FieldNumber = 2
	optionFieldTypeExpressions protorecord.FieldNumber = 3

	optionLocationFieldSteps protorecord.FieldNumber = 1

	optionLocationStepFieldNumber protorecord.FieldNumber = 1
	optionLocationStepFieldIndex  protorecord.FieldNumber = 2

	typeReferenceFieldFile      protorecord.FieldNumber = 1
	typeReferenceFieldIndex     protorecord.FieldNumber = 2
	typeReferenceFieldParameter protorecord.FieldNumber = 3
	typeReferenceFieldArguments protorecord.FieldNumber = 4
)

const (
	fieldFlagIsList      = 1 << 0
	fieldFlagDebugRedact = 1 << 1
)

// descriptorKinds contains the values of field kind of message
// FieldRecord for each of the kinds of fields that are supported. These
// correspond to the values of reflection.Kind.
var descriptorKinds = map[protoreflect.Kind]uint64{
	protoreflect.BoolKind:    1,
	protoreflect.Int32Kind:   2,
	protoreflect.Sint32Kind:  3,
	protoreflect.Int64Kind:   4,
	protoreflect.Sint64Kind:  5,
	protoreflect.Uint32Kind:  6,
	protoreflect.Uint64Kind:  7,
	protoreflect.FloatKind:   8,
	protoreflect.DoubleKind:  9,
	protoreflect.StringKind:  10,
	protoreflect.BytesKind:   11,
	protoreflect.EnumKind:    12,
	protoreflect.MessageKind: 13,
}

// variableWidthKinds maps kinds of fixed width integer fields to their
// variable width counterparts. As they are stored identically,
// descriptors don't distinguish between them.
var variableWidthKinds = map[protoreflect.Kind]protoreflect.Kind{
	protoreflect.Fixed32Kind:  protoreflect.Uint32Kind,
	protoreflect.Sfixed32Kind: protoreflect.Int32Kind,
	protoreflect.Fixed64Kind:  protoreflect.Uint64Kind,
	protoreflect.Sfixed64Kind: protoreflect.Int64Kind,
}

// FileDescriptorData contains the schema of a .proto file. It is used
// by protoc-gen-go-view to construct descriptors, which are embedded
// into generated code in marshaled form, and accessed through package
// bonanza.build/pkg/encoding/protorecord/reflection. See
// MarshalFileDescriptor().
type FileDescriptorData struct {
	// The name of the package declared by the file.
	Package string
	// All messages declared in the file, including nested ones.
	Messages []MessageDescriptorData
	// All enums declared in the file, including nested ones.
	Enums []EnumDescriptorData
}

// MessageDescriptorData contains the schema of a message.
type MessageDescriptorData struct {
	// Fully qualified name of the message.
	FullName string
	Fields   []FieldDescriptorData
	Options  []OptionData
	// Whether the message has option bonanza.encoding.protorecord.link or
	// link_set set.
	IsLink    bool
	IsLinkSet bool
	// If the message is a template, the number of its type
	// parameters.
	TypeParameterCount int
}

// FieldDescriptorData contains the schema of a field.
type FieldDescriptorData struct {
	// Name of the field, as it is used when the message is
	// converted to JSON.
	JSONName string
	Number   protorecord.FieldNumber
	Kind     protoreflect.Kind
	// Whether the field is repeated. This is also the case for maps.
	IsList      bool
	DebugRedact bool
	// If the kind of the field is MessageKind or EnumKind, the file
	// declaring the type (zero for the file itself, or one plus the
	// index of a dependency), and the index of the type in that
	// file.
	TypeFile  uint32
	TypeIndex uint32
	Options   []OptionData
	// If the type of the field is a type parameter, its index.
	IsTypeParameter bool
	TypeParameter   int
	// If the type of the field is a template or nested in one, the
	// arguments of the template.
	TypeArguments []TypeReferenceData
}

// TypeReferenceData refers to the type of a type argument: either a
// message (identified in the same way as the types of fields),
// together with its own type arguments, or a type parameter.
type TypeReferenceData struct {
	File        uint32
	Index       uint32
	IsParameter bool
	Parameter   int
	Arguments   []TypeReferenceData
}

// EnumDescriptorData contains the schema of an enum.
type EnumDescriptorData struct {
	Values []EnumValueDescriptorData
}

// EnumValueDescriptorData contains the schema of a value of an enum.
type EnumValueDescriptorData struct {
	Name   string
	Number int32
}

// OptionData contains the value of a custom option (i.e., an extension
// of google.protobuf.MessageOptions or google.protobuf.FieldOptions)
// that is set on a message or field. The value is a message stored in
// the record layout.
type OptionData struct {
	Name  string
	Value []byte
	// The locations of type expressions contained in the value that
	// refer to type parameters.
	TypeExpressions [][]OptionLocationStep
}

// OptionLocationStep is a step taken to locate a message contained in
// the value of an option: the number of a field, and the index of the
// element if the field is repeated.
type OptionLocationStep struct {
	Number int32
	Index  int
}

// descriptorChunk is a marshaled part of a descriptor, together with
// the offsets of the records nested in it.
type descriptorChunk struct {
	data   []byte
	breaks []int
}

// descriptorRecordWriter constructs a record, whose fields must be
// added in increasing field number order. Fields holding default values
// are omitted.
type descriptorRecordWriter struct {
	mask     uint64
	sizes    []int
	layouts  []protorecord.FieldLayout
	payloads []descriptorChunk
}

func (w *descriptorRecordWriter) add(num protorecord.FieldNumber, payload descriptorChunk, layout protorecord.FieldLayout) {
	w.mask |= protorecord.RecordFieldBit(num)
	w.sizes = append(w.sizes, len(payload.data))
	w.layouts = append(w.layouts, layout)
	w.payloads = append(w.payloads, payload)
}

func (w *descriptorRecordWriter) bytes(num protorecord.FieldNumber, v []byte) {
	if len(v) > 0 {
		w.add(num, descriptorChunk{data: v}, protorecord.FieldLayoutValueWithoutLinks)
	}
}

func (w *descriptorRecordWriter) string(num protorecord.FieldNumber, v string) {
	w.bytes(num, []byte(v))
}

func (w *descriptorRecordWriter) uint(num protorecord.FieldNumber, v uint64) {
	if v != 0 {
		w.bytes(num, protorecord.AppendUint(nil, v))
	}
}

func (w *descriptorRecordWriter) int(num protorecord.FieldNumber, v int64) {
	if v != 0 {
		w.bytes(num, protorecord.AppendInt(nil, v))
	}
}

func (w *descriptorRecordWriter) bool(num protorecord.FieldNumber, v bool) {
	if v {
		w.bytes(num, protorecord.AppendBool(nil, v))
	}
}

// records adds a repeated field whose values are records. The offsets
// at which the records start are retained.
func (w *descriptorRecordWriter) records(num protorecord.FieldNumber, elements []descriptorChunk) {
	switch len(elements) {
	case 0:
	case 1:
		w.add(num, descriptorChunk{
			data:   elements[0].data,
			breaks: append([]int{0}, elements[0].breaks...),
		}, protorecord.FieldLayoutValueWithoutLinks)
	default:
		sizes := make([]int, 0, len(elements))
		for _, element := range elements {
			sizes = append(sizes, len(element.data))
		}
		var breaks []int
		data := protorecord.AppendList(nil, sizes, protorecord.NoLinks, func(dst []byte, i int) []byte {
			breaks = append(breaks, len(dst))
			for _, b := range elements[i].breaks {
				breaks = append(breaks, len(dst)+b)
			}
			return append(dst, elements[i].data...)
		})
		w.add(num, descriptorChunk{data: data, breaks: breaks}, protorecord.FieldLayoutListOfFlaggedElements)
	}
}

func (w *descriptorRecordWriter) options(num protorecord.FieldNumber, options []OptionData) {
	elements := make([]descriptorChunk, 0, len(options))
	for _, option := range options {
		var ow descriptorRecordWriter
		ow.string(optionFieldName, option.Name)
		ow.bytes(optionFieldValue, option.Value)
		locations := make([]descriptorChunk, 0, len(option.TypeExpressions))
		for _, location := range option.TypeExpressions {
			steps := make([]descriptorChunk, 0, len(location))
			for _, step := range location {
				var sw descriptorRecordWriter
				sw.uint(optionLocationStepFieldNumber, uint64(step.Number))
				sw.uint(optionLocationStepFieldIndex, uint64(step.Index))
				steps = append(steps, sw.marshal())
			}
			var lw descriptorRecordWriter
			lw.records(optionLocationFieldSteps, steps)
			locations = append(locations, lw.marshal())
		}
		ow.records(optionFieldTypeExpressions, locations)
		elements = append(elements, ow.marshal())
	}
	w.records(num, elements)
}

// presentUint adds an unsigned integer field that has explicit
// presence, meaning it is also emitted if its value is zero.
func (w *descriptorRecordWriter) presentUint(num protorecord.FieldNumber, v uint64) {
	w.add(num, descriptorChunk{data: protorecord.AppendUint(nil, v)}, protorecord.FieldLayoutValueWithoutLinks)
}

// marshalTypeReference converts a reference to a type argument to a
// message of type bonanza.encoding.protorecord.descriptor.TypeReference.
func marshalTypeReference(reference TypeReferenceData) descriptorChunk {
	var w descriptorRecordWriter
	w.uint(typeReferenceFieldFile, uint64(reference.File))
	w.uint(typeReferenceFieldIndex, uint64(reference.Index))
	if reference.IsParameter {
		w.presentUint(typeReferenceFieldParameter, uint64(reference.Parameter))
	}
	arguments := make([]descriptorChunk, 0, len(reference.Arguments))
	for _, argument := range reference.Arguments {
		arguments = append(arguments, marshalTypeReference(argument))
	}
	w.records(typeReferenceFieldArguments, arguments)
	return w.marshal()
}

func (w *descriptorRecordWriter) marshal() descriptorChunk {
	var breaks []int
	data := protorecord.AppendRecord(nil, w.mask, w.sizes, w.layouts, func(dst []byte, i int) []byte {
		for _, b := range w.payloads[i].breaks {
			breaks = append(breaks, len(dst)+b)
		}
		return append(dst, w.payloads[i].data...)
	})
	return descriptorChunk{data: data, breaks: breaks}
}

// MarshalFileDescriptor converts the schema of a .proto file to the
// form in which it is embedded into generated code. The result can be
// provided to reflection.NewFileDescriptor().
//
// In addition to the marshaled descriptor, the offsets at which the
// records describing messages, fields, enums and their values start
// are returned. Code generators can emit line breaks at these offsets,
// so that changes to a schema only affect a small number of lines.
func MarshalFileDescriptor(data *FileDescriptorData) ([]byte, []int, error) {
	messages := make([]descriptorChunk, 0, len(data.Messages))
	for _, message := range data.Messages {
		var mw descriptorRecordWriter
		mw.string(messageFieldFullName, message.FullName)
		fields := make([]descriptorChunk, 0, len(message.Fields))
		for _, field := range message.Fields {
			var fw descriptorRecordWriter
			fw.string(fieldFieldName, field.JSONName)
			fw.uint(fieldFieldNumber, uint64(field.Number))
			fieldKind := field.Kind
			if k, ok := variableWidthKinds[fieldKind]; ok {
				fieldKind = k
			}
			kind, ok := descriptorKinds[fieldKind]
			if !ok {
				return nil, nil, fmt.Errorf("field %s of message %s has unsupported kind %s", field.JSONName, message.FullName, field.Kind)
			}
			fw.uint(fieldFieldKind, kind)
			var flags uint64
			if field.IsList {
				flags |= fieldFlagIsList
			}
			if field.DebugRedact {
				flags |= fieldFlagDebugRedact
			}
			fw.uint(fieldFieldFlags, flags)
			fw.uint(fieldFieldTypeFile, uint64(field.TypeFile))
			fw.uint(fieldFieldTypeIndex, uint64(field.TypeIndex))
			fw.options(fieldFieldOptions, field.Options)
			if field.IsTypeParameter {
				fw.presentUint(fieldFieldTypeParameter, uint64(field.TypeParameter))
			}
			arguments := make([]descriptorChunk, 0, len(field.TypeArguments))
			for _, argument := range field.TypeArguments {
				arguments = append(arguments, marshalTypeReference(argument))
			}
			fw.records(fieldFieldTypeArguments, arguments)
			fields = append(fields, fw.marshal())
		}
		mw.records(messageFieldFields, fields)
		mw.options(messageFieldOptions, message.Options)
		mw.bool(messageFieldIsLink, message.IsLink)
		mw.bool(messageFieldIsLinkSet, message.IsLinkSet)
		mw.uint(messageFieldTypeParameterCount, uint64(message.TypeParameterCount))
		messages = append(messages, mw.marshal())
	}

	enums := make([]descriptorChunk, 0, len(data.Enums))
	for _, enum := range data.Enums {
		values := make([]descriptorChunk, 0, len(enum.Values))
		for _, value := range enum.Values {
			var vw descriptorRecordWriter
			vw.string(enumValueFieldName, value.Name)
			vw.int(enumValueFieldNumber, int64(value.Number))
			values = append(values, vw.marshal())
		}
		var ew descriptorRecordWriter
		ew.records(enumFieldValues, values)
		enums = append(enums, ew.marshal())
	}

	var w descriptorRecordWriter
	w.records(fileFieldMessages, messages)
	w.records(fileFieldEnums, enums)
	w.string(fileFieldPackage, data.Package)
	file := w.marshal()
	return file.data, file.breaks, nil
}
