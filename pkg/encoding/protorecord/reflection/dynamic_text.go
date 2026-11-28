package reflection

import (
	"strconv"
	"strings"
)

// String returns a single-line textual representation of the message,
// similar to the Protobuf text format. It can be used in log messages
// and error messages.
func (m DynamicMessage) String() string {
	var sb strings.Builder
	m.appendText(&sb)
	return sb.String()
}

func (m DynamicMessage) appendText(sb *strings.Builder) {
	first := true
	separate := func() {
		if !first {
			sb.WriteByte(' ')
		}
		first = false
	}
	// Messages that are links or sets of links don't have any
	// fields. Display their indices instead.
	switch getMessageEncoding(m.descriptor) {
	case messageEncodingLink:
		sb.WriteString("index: ")
		sb.WriteString(strconv.FormatUint(uint64(m.LinkIndex()), 10))
		return
	case messageEncodingLinkSet:
		for _, index := range m.LinkIndices() {
			separate()
			sb.WriteString("indices: ")
			sb.WriteString(strconv.FormatUint(uint64(index), 10))
		}
		return
	}
	for fd := range m.Fields() {
		values := m.GetList(fd)
		if !fd.IsList() && values.Len() > 1 {
			// A singular field that was written using a
			// schema in which the field is repeated.
			values = DynamicList{field: fd, single: values.At(values.Len() - 1).payload, count: 1}
		}
		for value := range values.All() {
			separate()
			sb.WriteString(fd.JSONName())
			if fd.Kind() == MessageKind {
				sb.WriteString(" {")
				nested := value.Message()
				if len(nested.Raw()) > 0 {
					sb.WriteByte(' ')
					nested.appendText(sb)
				}
				sb.WriteString(" }")
			} else {
				sb.WriteString(": ")
				value.appendText(sb)
			}
		}
	}
	for num := range m.UnknownFields() {
		separate()
		sb.WriteString(strconv.FormatInt(int64(num), 10))
		sb.WriteString(": [unknown]")
	}
}

func (v DynamicValue) appendText(sb *strings.Builder) {
	switch v.field.Kind() {
	case BoolKind:
		sb.WriteString(strconv.FormatBool(v.Bool()))
	case Int32Kind, Sint32Kind, Int64Kind, Sint64Kind, Sfixed32Kind, Sfixed64Kind:
		sb.WriteString(strconv.FormatInt(v.Int(), 10))
	case Uint32Kind, Uint64Kind, Fixed32Kind, Fixed64Kind:
		sb.WriteString(strconv.FormatUint(v.Uint(), 10))
	case FloatKind:
		sb.WriteString(strconv.FormatFloat(v.Float(), 'g', -1, 32))
	case DoubleKind:
		sb.WriteString(strconv.FormatFloat(v.Float(), 'g', -1, 64))
	case StringKind:
		sb.WriteString(strconv.Quote(v.String()))
	case BytesKind:
		sb.WriteString(strconv.Quote(string(v.Bytes())))
	case EnumKind:
		if value, ok := v.field.Enum().ValueByNumber(v.Enum()); ok {
			sb.WriteString(value.Name())
		} else {
			sb.WriteString(strconv.FormatInt(int64(v.Enum()), 10))
		}
	}
}
