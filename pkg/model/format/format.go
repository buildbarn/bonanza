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

	"github.com/buildbarn/bb-storage/pkg/util"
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

// Format describes the format of a payload, such as the contents of an
// object. It is the native counterpart of message
// bonanza.model.format.Format, which it holds in the form of a key.
// Values of this type can therefore be compared using ==. The zero
// value does not describe any format.
type Format struct {
	key protorecord.Key[model_format_pb.FormatView]
}

func newFormat(b *model_format_pb.FormatBuilder) Format {
	return Format{key: util.Must(protorecord.NewKey(b.Build()))}
}

// RawFormat is the Format of payloads containing arbitrary binary data.
var RawFormat = newFormat((&model_format_pb.FormatBuilder{}).SetRaw((&wellknown.EmptyBuilder{}).Build()))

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
	return newFormat((&model_format_pb.FormatBuilder{}).SetProto(NewType(messageName)))
}

// NewProtoListFormat returns a Format for payloads containing a list of
// messages of a given type.
func NewProtoListFormat(messageName string) Format {
	return newFormat((&model_format_pb.FormatBuilder{}).SetProtoList(NewType(messageName)))
}

// NewFormatFromView converts a bonanza.model.format.Format message to a
// Format. If the message does not describe a known format, or contains
// fields that are unknown to the schema, the zero value is returned.
func NewFormatFromView(m model_format_pb.FormatView) Format {
	switch m.WhichFormat() {
	case model_format_pb.Format_Raw_case, model_format_pb.Format_Proto_case, model_format_pb.Format_ProtoList_case:
		key, err := protorecord.NewKey(protorecord.EmbedVerbatim(m))
		if err != nil {
			return Format{}
		}
		return Format{key: key}
	default:
		return Format{}
	}
}

// IsSet returns whether the Format describes a format.
func (f Format) IsSet() bool { return f != Format{} }

// IsRaw returns whether the Format describes payloads containing
// arbitrary binary data.
func (f Format) IsRaw() bool { return f == RawFormat }

// ProtoTypeName returns the full name of the message type, if the Format
// describes payloads containing a single message. Otherwise, the empty
// string is returned.
func (f Format) ProtoTypeName() string {
	if v := f.key.View(); v.WhichFormat() == model_format_pb.Format_Proto_case {
		return v.GetProto().GetName()
	}
	return ""
}

// ProtoListTypeName returns the full name of the message type, if the
// Format describes payloads containing a list of messages. Otherwise, the
// empty string is returned.
func (f Format) ProtoListTypeName() string {
	if v := f.key.View(); v.WhichFormat() == model_format_pb.Format_ProtoList_case {
		return v.GetProtoList().GetName()
	}
	return ""
}

// ToBuilt converts the Format to a bonanza.model.format.Format message,
// so that it can be stored in fields of messages under construction. If
// the Format is not set, the message is unset as well.
func (f Format) ToBuilt() protorecord.Built[model_format_pb.FormatView] {
	if !f.IsSet() {
		return protorecord.Built[model_format_pb.FormatView]{}
	}
	return f.key.Built()
}

// ToPathSegment converts the Format to a pathname component, containing
// a marshaled and base64 encoded bonanza.model.format.Format message.
// This corresponds to the paths accepted by tools like bonanza_browser.
func (f Format) ToPathSegment() (string, bool) {
	if !f.IsSet() {
		return "", false
	}
	return base64.RawURLEncoding.EncodeToString(protorecord.Marshal(f.key.Built())), true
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
