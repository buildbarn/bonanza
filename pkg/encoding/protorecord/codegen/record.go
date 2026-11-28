package codegen

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"fmt"
	"math"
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
	kind     protorecord.LinkKind
	hasLinks bool
}

func marshalRecordMessage(m protoreflect.Message) ([]byte, bool, error) {
	md := m.Descriptor()
	// Regular messages cannot hold the indices of links, as
	// messages that are links or sets of links don't declare any
	// fields. Marshal these as a link having index zero and an
	// empty set of links, respectively.
	switch {
	case IsLink(md):
		return binary.LittleEndian.AppendUint32(nil, 0), true, nil
	case IsLinkSet(md):
		return nil, false, nil
	}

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
			mapValue := m.Get(fd).Map()
			if mapValue.Len() == 0 {
				continue
			}
			var keys []protoreflect.MapKey
			mapValue.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
				keys = append(keys, key)
				return true
			})
			slices.SortFunc(keys, func(a, b protoreflect.MapKey) int {
				return compareMapKeys(fd.MapKey().Kind(), a, b)
			})
			elements := make([]recordField, 0, len(keys))
			for _, key := range keys {
				entry, entryHasLinks, err := marshalRecordMapEntry(fd, key.Value(), mapValue.Get(key))
				if err != nil {
					return nil, false, err
				}
				elements = append(elements, newRecordElement(entry, entryHasLinks))
			}
			field = joinRecordElements(elements, protorecord.LinkKindList)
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
			field = joinRecordElements(elements, protorecord.LinkKindList)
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
			if IsLinkSet(fd.Message()) {
				field.kind = protorecord.LinkSetKind(len(payload))
			} else if hasLinks {
				field.kind = protorecord.LinkKindSingle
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
		mask |= protorecord.RecordFieldBit(protorecord.Number(fd.Number()))
		fields = append(fields, field)
	}
	return appendRecordFields(nil, mask, fields), containsLinks, nil
}

// marshalRecordMapEntry marshals an entry of a map field in the same
// way as the builders do: the key and value are always set.
func marshalRecordMapEntry(fd protoreflect.FieldDescriptor, key, value protoreflect.Value) ([]byte, bool, error) {
	keyField, valueField := fd.MapKey(), fd.MapValue()
	var mask uint64
	var fields []recordField
	if keyField.HasPresence() || !isZeroScalar(keyField.Kind(), key) {
		payload, err := appendRecordScalar(nil, keyField.Kind(), key)
		if err != nil {
			return nil, false, err
		}
		mask |= protorecord.RecordFieldBit(1)
		fields = append(fields, recordField{payload: payload})
	}
	containsLinks := false
	if valueField.Kind() == protoreflect.MessageKind {
		payload, hasLinks, err := marshalRecordMessage(value.Message())
		if err != nil {
			return nil, false, err
		}
		field := newRecordElement(payload, hasLinks)
		containsLinks = hasLinks
		mask |= protorecord.RecordFieldBit(2)
		fields = append(fields, field)
	} else if valueField.HasPresence() || !isZeroScalar(valueField.Kind(), value) {
		payload, err := appendRecordScalar(nil, valueField.Kind(), value)
		if err != nil {
			return nil, false, err
		}
		mask |= protorecord.RecordFieldBit(2)
		fields = append(fields, recordField{payload: payload})
	}
	return appendRecordFields(nil, mask, fields), containsLinks, nil
}

func newRecordElement(payload []byte, hasLinks bool) recordField {
	if hasLinks {
		return recordField{payload: payload, kind: protorecord.LinkKindSingle, hasLinks: true}
	}
	return recordField{payload: payload}
}

// joinRecordElements creates the payload of a repeated field. A single
// element is stored as if the field were singular. Multiple elements
// are stored in the list layout.
func joinRecordElements(elements []recordField, kind protorecord.LinkKind) recordField {
	if len(elements) == 1 {
		return elements[0]
	}
	sizes := make([]int, 0, len(elements))
	hasLinks := false
	for _, element := range elements {
		sizes = append(sizes, len(element.payload))
		hasLinks = hasLinks || element.hasLinks
	}
	return recordField{
		hasLinks: hasLinks,
		payload: protorecord.AppendList(
			nil,
			sizes,
			func(i int) bool { return elements[i].hasLinks },
			func(dst []byte, i int) []byte { return append(dst, elements[i].payload...) },
		),
		kind: kind,
	}
}

func appendRecordFields(dst []byte, mask uint64, fields []recordField) []byte {
	sizes := make([]int, 0, len(fields))
	kinds := make([]protorecord.LinkKind, 0, len(fields))
	for _, field := range fields {
		sizes = append(sizes, len(field.payload))
		kinds = append(kinds, field.kind)
	}
	return protorecord.AppendRecord(dst, mask, sizes, kinds, func(dst []byte, i int) []byte {
		return append(dst, fields[i].payload...)
	})
}

// marshalRecordRepeatedScalar creates the payload of a repeated scalar
// field. Strings and bytes are stored in the list layout, while other
// types are stored in the packed layout.
func marshalRecordRepeatedScalar(fd protoreflect.FieldDescriptor, values []protoreflect.Value) (recordField, error) {
	kind := fd.Kind()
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
		return joinRecordElements(elements, protorecord.LinkKindList), nil
	}

	// Determine the width of the values in the packed layout.
	width, fixed := fixedScalarSizeBytes(kind)
	if !fixed {
		for _, value := range values {
			width = max(width, packedScalarSizeBytes(kind, value))
		}
	}
	payload := protorecord.AppendPackedHeader(nil, len(values), width, false)
	for _, value := range values {
		switch kind {
		case protoreflect.BoolKind:
			payload = protorecord.AppendPaddedUint(payload, uint64(protorecord.SizeBool(value.Bool())), width)
		case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Int64Kind, protoreflect.Sint64Kind:
			payload = protorecord.AppendPaddedInt(payload, value.Int(), width)
		case protoreflect.EnumKind:
			payload = protorecord.AppendPaddedInt(payload, int64(value.Enum()), width)
		case protoreflect.Uint32Kind, protoreflect.Uint64Kind:
			payload = protorecord.AppendPaddedUint(payload, value.Uint(), width)
		case protoreflect.FloatKind, protoreflect.DoubleKind:
			payload = protorecord.AppendPaddedFloat(payload, recordFloatValue(kind, value), width)
		default:
			payload = protorecord.AppendPaddedUint(payload, fixedScalarBits(kind, value), width)
		}
	}
	return recordField{payload: payload, kind: protorecord.LinkKindPacked}, nil
}

func fixedScalarSizeBytes(kind protoreflect.Kind) (int, bool) {
	switch kind {
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind:
		return 4, true
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind:
		return 8, true
	default:
		return 0, false
	}
}

func fixedScalarBits(kind protoreflect.Kind, value protoreflect.Value) uint64 {
	switch kind {
	case protoreflect.Fixed32Kind:
		return value.Uint()
	case protoreflect.Sfixed32Kind:
		return uint64(uint32(value.Int()))
	case protoreflect.Fixed64Kind:
		return value.Uint()
	case protoreflect.Sfixed64Kind:
		return uint64(value.Int())
	default:
		panic("not a fixed size kind")
	}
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
	case protoreflect.BoolKind:
		return protorecord.SizeBool(value.Bool())
	case protoreflect.EnumKind:
		return protorecord.SizeInt(int64(value.Enum()))
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind:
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
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Int64Kind, protoreflect.Sint64Kind:
		return protorecord.AppendInt(dst, value.Int()), nil
	case protoreflect.EnumKind:
		return protorecord.AppendInt(dst, int64(value.Enum())), nil
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind:
		return protorecord.AppendUint(dst, value.Uint()), nil
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return protorecord.AppendFloat(dst, recordFloatValue(kind, value)), nil
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind:
		sizeBytes, _ := fixedScalarSizeBytes(kind)
		return protorecord.AppendFixed(dst, fixedScalarBits(kind, value), sizeBytes), nil
	case protoreflect.StringKind:
		return append(dst, value.String()...), nil
	case protoreflect.BytesKind:
		return append(dst, value.Bytes()...), nil
	default:
		return nil, fmt.Errorf("unsupported kind %s", kind)
	}
}

func isZeroScalar(kind protoreflect.Kind, value protoreflect.Value) bool {
	switch kind {
	case protoreflect.BoolKind:
		return !value.Bool()
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Int64Kind, protoreflect.Sint64Kind,
		protoreflect.Sfixed32Kind, protoreflect.Sfixed64Kind:
		return value.Int() == 0
	case protoreflect.EnumKind:
		return value.Enum() == 0
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind, protoreflect.Fixed32Kind, protoreflect.Fixed64Kind:
		return value.Uint() == 0
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return math.Float64bits(value.Float()) == 0
	case protoreflect.StringKind:
		return value.String() == ""
	case protoreflect.BytesKind:
		return len(value.Bytes()) == 0
	default:
		return false
	}
}

// compareMapKeys orders the keys of a map in the same way as
// slices.Sorted() does for the Go types used by builders.
func compareMapKeys(kind protoreflect.Kind, a, b protoreflect.MapKey) int {
	switch kind {
	case protoreflect.BoolKind:
		return cmp.Compare(boolToInt(a.Bool()), boolToInt(b.Bool()))
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind, protoreflect.Fixed32Kind, protoreflect.Fixed64Kind:
		return cmp.Compare(a.Uint(), b.Uint())
	case protoreflect.StringKind:
		return cmp.Compare(a.String(), b.String())
	case protoreflect.BytesKind:
		return bytes.Compare(a.Value().Bytes(), b.Value().Bytes())
	default:
		return cmp.Compare(a.Int(), b.Int())
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
