package format

import (
	"encoding"
	"encoding/base64"
	"errors"
	"fmt"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_format_pb "bonanza.build/pkg/proto/model/format"
)

// Marshaler converts values of a given type to a payload, such as the
// contents of an object or the value of a bonanza.model.core.Opaque.
type Marshaler[T any] interface {
	// NewMarshaler converts a native value to a BinaryMarshaler.
	// This prevents further access to the value's contents, but
	// does allow it to be passed along in contexts where the data
	// is only expected to be marshaled and stored.
	NewMarshaler(value T) encoding.BinaryMarshaler
}

// Unmarshaler converts payloads back to values of a given type.
type Unmarshaler[T any] interface {
	// Unmarshal a payload to its native representation. The
	// degree is the number of outgoing references that are
	// associated with the payload (e.g., the degree of the object
	// containing it). Payloads containing links whose indices
	// don't refer to any of the outgoing references are rejected,
	// so that resolving references contained in the resulting
	// value can't fail.
	Unmarshal(data []byte, degree int) (T, error)
}

type formatKind uint8

const (
	formatKindNone formatKind = iota
	formatKindRaw
	formatKindProto
	formatKindProtoList
)

// Format describes the format of a payload, such as the contents of an
// object. It is the native counterpart of message
// bonanza.model.format.Format. Values of this type can be compared
// using ==. The zero value does not describe any format.
type Format struct {
	kind        formatKind
	messageName string
}

// RawFormat is the Format of payloads containing arbitrary binary data.
var RawFormat = Format{kind: formatKindRaw}

// TypeName returns the full name of the message type described by a
// bonanza.encoding.protorecord.messagetype.Type message, such as the one
// returned by the Type() method of views.
func TypeName(t protorecord.Built[messagetype_pb.TypeView]) string {
	return protorecord.ToView(t).GetName()
}

// NewType creates a bonanza.encoding.protorecord.messagetype.Type
// message describing a message type with a given full name.
func NewType(name string) protorecord.Built[messagetype_pb.TypeView] {
	return (&messagetype_pb.TypeBuilder{}).SetName(name).Build()
}

// NewProtoFormat returns a Format for payloads containing a single message
// of a given type.
func NewProtoFormat(messageName string) Format {
	return Format{kind: formatKindProto, messageName: messageName}
}

// NewProtoListFormat returns a Format for payloads containing a list of
// messages of a given type.
func NewProtoListFormat(messageName string) Format {
	return Format{kind: formatKindProtoList, messageName: messageName}
}

// NewFormatFromView converts a bonanza.model.format.Format message to a
// Format. If the message does not describe a known format, the zero
// value is returned.
func NewFormatFromView(m model_format_pb.FormatView) Format {
	switch m.WhichFormat() {
	case model_format_pb.Format_Raw_case:
		return RawFormat
	case model_format_pb.Format_Proto_case:
		return NewProtoFormat(m.GetProto().GetName())
	case model_format_pb.Format_ProtoList_case:
		return NewProtoListFormat(m.GetProtoList().GetName())
	default:
		return Format{}
	}
}

// IsSet returns whether the Format describes a format.
func (f Format) IsSet() bool { return f.kind != formatKindNone }

// IsRaw returns whether the Format describes payloads containing
// arbitrary binary data.
func (f Format) IsRaw() bool { return f.kind == formatKindRaw }

// ProtoTypeName returns the full name of the message type, if the Format
// describes payloads containing a single message. Otherwise, the empty
// string is returned.
func (f Format) ProtoTypeName() string {
	if f.kind == formatKindProto {
		return f.messageName
	}
	return ""
}

// ProtoListTypeName returns the full name of the message type, if the
// Format describes payloads containing a list of messages. Otherwise, the
// empty string is returned.
func (f Format) ProtoListTypeName() string {
	if f.kind == formatKindProtoList {
		return f.messageName
	}
	return ""
}

// ToBuilder converts the Format to a bonanza.model.format.Format message
// under construction.
func (f Format) ToBuilder() *model_format_pb.FormatBuilder {
	b := &model_format_pb.FormatBuilder{}
	switch f.kind {
	case formatKindRaw:
		b.SetRaw((&wellknown.EmptyBuilder{}).Build())
	case formatKindProto:
		b.SetProto(NewType(f.messageName))
	case formatKindProtoList:
		b.SetProtoList(NewType(f.messageName))
	}
	return b
}

// ToPathSegment converts the Format to a pathname component, containing
// a marshaled and base64 encoded bonanza.model.format.Format message.
// This corresponds to the paths accepted by tools like bonanza_browser.
func (f Format) ToPathSegment() (string, bool) {
	if !f.IsSet() {
		return "", false
	}
	return base64.RawURLEncoding.EncodeToString(protorecord.Marshal(f.ToBuilder())), true
}

// NewFormatFromPathSegment converts a pathname component created by
// Format.ToPathSegment() back to a Format.
func NewFormatFromPathSegment(segment string) (Format, error) {
	data, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return Format{}, fmt.Errorf("failed to decode format: %w", err)
	}
	m, err := protorecord.Parse[model_format_pb.FormatView](data, 0)
	if err != nil {
		return Format{}, fmt.Errorf("failed to parse format: %w", err)
	}
	f := NewFormatFromView(m)
	if !f.IsSet() {
		return Format{}, errors.New("unknown format")
	}
	return f, nil
}
