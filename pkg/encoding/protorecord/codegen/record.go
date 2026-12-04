package codegen

import (
	"cmp"
	"fmt"
	"slices"

	"bonanza.build/pkg/encoding/protorecord"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// MarshalRecord marshals a message in the record layout, using
// reflection. The output is identical to that of the builders generated
// by protoc-gen-go-builder. It is used by protoc-gen-go-view to embed the
// values of custom options in descriptors.
func MarshalRecord(m protoreflect.Message) ([]byte, error) {
	data, _, err := marshalRecordMessage(m)
	return data, err
}

type recordField struct {
	payload  []byte
	layout   protorecord.FieldLayout
	hasLinks bool
}

func marshalRecordMessage(m protoreflect.Message) ([]byte, bool, error) {
	md := m.Descriptor()
	fieldDescriptors := md.Fields()
	sortedFields := make([]protoreflect.FieldDescriptor, 0, fieldDescriptors.Len())
	for i := range fieldDescriptors.Len() {
		sortedFields = append(sortedFields, fieldDescriptors.Get(i))
	}
	slices.SortFunc(sortedFields, func(a, b protoreflect.FieldDescriptor) int {
		return cmp.Compare(a.Number(), b.Number())
	})

	var mask uint64
	var fields []recordField
	containsLinks := false
	for _, fd := range sortedFields {
		var field recordField
		switch {
		case fd.IsMap():
			return nil, false, fmt.Errorf("field %s is a map, which cannot be stored in the record layout", fd.FullName())
		case fd.IsList() && fd.Kind() == protoreflect.MessageKind:
			list := m.Get(fd).List()
			if list.Len() == 0 {
				continue
			}
			elements := make([]recordField, 0, list.Len())
			for i := range list.Len() {
				element, elementHasLinks, err := marshalRecordMessage(list.Get(i).Message())
				if err != nil {
					return nil, false, err
				}
				elements = append(elements, newRecordElement(element, elementHasLinks))
			}
			field = joinRecordElements(elements, protorecord.FieldLayoutListOfFlaggedElements)
		case fd.Kind() == protoreflect.MessageKind:
			if !m.Has(fd) {
				continue
			}
			payload, hasLinks, err := marshalRecordMessage(m.Get(fd).Message())
			if err != nil {
				return nil, false, err
			}
			field.payload = payload
			field.hasLinks = hasLinks
			if hasLinks {
				field.layout = protorecord.FieldLayoutLinkOrMessageWithLinks
			}
		case fd.IsList():
			list := m.Get(fd).List()
			if list.Len() == 0 {
				continue
			}
			values := make([]protoreflect.Value, 0, list.Len())
			for i := range list.Len() {
				values = append(values, list.Get(i))
			}
			var err error
			field, err = marshalRecordRepeatedScalar(fd, values)
			if err != nil {
				return nil, false, err
			}
		default:
			if !m.Has(fd) {
				continue
			}
			payload, err := appendRecordScalar(nil, fd.Kind(), m.Get(fd))
			if err != nil {
				return nil, false, err
			}
			field.payload = payload
		}
		if field.hasLinks {
			containsLinks = true
		}
		mask |= protorecord.RecordFieldBit(protorecord.FieldNumber(fd.Number()))
		fields = append(fields, field)
	}
	return appendRecordFields(nil, mask, fields), containsLinks, nil
}

func newRecordElement(payload []byte, hasLinks bool) recordField {
	if hasLinks {
		return recordField{payload: payload, layout: protorecord.FieldLayoutLinkOrMessageWithLinks, hasLinks: true}
	}
	return recordField{payload: payload}
}

// joinRecordElements creates the payload of a repeated field. A single
// element is stored as if the field were singular. Multiple links are
// stored in the packed layout, while other elements are stored in the
// list layout.
func joinRecordElements(elements []recordField, layout protorecord.FieldLayout) recordField {
	if len(elements) == 1 {
		return elements[0]
	}
	sizes := make([]int, 0, len(elements))
	hasLinks := false
	allLinks := true
	for _, element := range elements {
		sizes = append(sizes, len(element.payload))
		hasLinks = hasLinks || element.hasLinks
		allLinks = allLinks && element.hasLinks && len(element.payload) == protorecord.LinkSizeBytes
	}
	if allLinks {
		payload := protorecord.AppendPackedHeader(nil, len(elements), protorecord.LinkSizeBytes, true)
		for _, element := range elements {
			payload = append(payload, element.payload...)
		}
		return recordField{
			hasLinks: true,
			payload:  payload,
			layout:   protorecord.FieldLayoutPackedScalarsOrLinks,
		}
	}
	return recordField{
		hasLinks: hasLinks,
		payload: protorecord.AppendList(
			nil,
			sizes,
			func(i int) bool { return elements[i].hasLinks },
			func(dst []byte, i int) []byte { return append(dst, elements[i].payload...) },
		),
		layout: layout,
	}
}

func appendRecordFields(dst []byte, mask uint64, fields []recordField) []byte {
	sizes := make([]int, 0, len(fields))
	layouts := make([]protorecord.FieldLayout, 0, len(fields))
	for _, field := range fields {
		sizes = append(sizes, len(field.payload))
		layouts = append(layouts, field.layout)
	}
	return protorecord.AppendRecord(dst, mask, sizes, layouts, func(dst []byte, i int) []byte {
		return append(dst, fields[i].payload...)
	})
}

// marshalRecordRepeatedScalar creates the payload of a repeated scalar
// field. Strings and bytes are stored in the list layout, booleans are
// stored as a bitmask, while other types are stored in the packed
// layout.
func marshalRecordRepeatedScalar(fd protoreflect.FieldDescriptor, values []protoreflect.Value) (recordField, error) {
	kind := fd.Kind()
	if kind == protoreflect.BoolKind {
		bools := make([]bool, 0, len(values))
		for _, value := range values {
			bools = append(bools, value.Bool())
		}
		return recordField{payload: protorecord.AppendBitmask(nil, bools)}, nil
	}
	if len(values) == 1 {
		payload, err := appendRecordScalar(nil, kind, values[0])
		return recordField{payload: payload}, err
	}
	if kind == protoreflect.StringKind || kind == protoreflect.BytesKind {
		elements := make([]recordField, 0, len(values))
		for _, value := range values {
			payload, err := appendRecordScalar(nil, kind, value)
			if err != nil {
				return recordField{}, err
			}
			elements = append(elements, recordField{payload: payload})
		}
		return joinRecordElements(elements, protorecord.FieldLayoutListOfFlaggedElements), nil
	}

	// Determine the width of the values in the packed layout.
	// Values take at least one byte.
	width := 1
	for _, value := range values {
		width = max(width, packedScalarSizeBytes(kind, value))
	}
	payload := protorecord.AppendPackedHeader(nil, len(values), width, false)
	for _, value := range values {
		switch kind {
		case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
			protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
			payload = protorecord.AppendPaddedInt(payload, value.Int(), width)
		case protoreflect.EnumKind:
			payload = protorecord.AppendPaddedInt(payload, int64(value.Enum()), width)
		case protoreflect.Uint32Kind, protoreflect.Fixed32Kind, protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
			payload = protorecord.AppendPaddedUint(payload, value.Uint(), width)
		case protoreflect.FloatKind, protoreflect.DoubleKind:
			payload = protorecord.AppendPaddedFloat(payload, recordFloatValue(kind, value), width)
		}
	}
	return recordField{payload: payload, layout: protorecord.FieldLayoutPackedScalarsOrLinks}, nil
}

// recordFloatValue returns the value of a floating point field in the
// form in which it is stored. Values of fields of type float are
// widened to double precision.
func recordFloatValue(kind protoreflect.Kind, value protoreflect.Value) float64 {
	if kind == protoreflect.FloatKind {
		return protorecord.WidenFloat32(float32(value.Float()))
	}
	return value.Float()
}

func packedScalarSizeBytes(kind protoreflect.Kind, value protoreflect.Value) int {
	switch kind {
	case protoreflect.EnumKind:
		return protorecord.SizeInt(int64(value.Enum()))
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind, protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return protorecord.SizeUint(value.Uint())
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return protorecord.SizeFloat(recordFloatValue(kind, value))
	default:
		return protorecord.SizeInt(value.Int())
	}
}

func appendRecordScalar(dst []byte, kind protoreflect.Kind, value protoreflect.Value) ([]byte, error) {
	switch kind {
	case protoreflect.BoolKind:
		return protorecord.AppendBool(dst, value.Bool()), nil
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return protorecord.AppendInt(dst, value.Int()), nil
	case protoreflect.EnumKind:
		return protorecord.AppendInt(dst, int64(value.Enum())), nil
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind, protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return protorecord.AppendUint(dst, value.Uint()), nil
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return protorecord.AppendFloat(dst, recordFloatValue(kind, value)), nil
	case protoreflect.StringKind:
		return append(dst, value.String()...), nil
	case protoreflect.BytesKind:
		return append(dst, value.Bytes()...), nil
	default:
		return nil, fmt.Errorf("unsupported kind %s", kind)
	}
}
