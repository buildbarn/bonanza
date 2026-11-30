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
// object. It holds a bonanza.model.format.Format message in the form of
// a key, meaning that formats can be compared using ==, and be used as
// keys of maps. The zero value corresponds to a message in which no
// format is set.
type Format = protorecord.Key[model_format_pb.FormatView]

func newFormat(b *model_format_pb.FormatBuilder) Format {
	return util.Must(protorecord.NewKey(b.Build()))
}

// RawFormat is the Format of payloads containing arbitrary binary data.
var RawFormat = newFormat((&model_format_pb.FormatBuilder{}).SetRaw((&wellknown.EmptyBuilder{}).Build()))

// TypeName returns the canonical string form of the message type
// described by a bonanza.encoding.protorecord.messagetype.Type message,
// such as the one returned by the Type() method of views. For messages
// that aren't instances of templates, this is the full name of the
// message.
func TypeName(t protorecord.Built[messagetype_pb.TypeView]) string {
	return protorecord.ToView(t).String()
}

// NewType creates a bonanza.encoding.protorecord.messagetype.Type
// message describing a message type with a given full name.
func NewType(name string) protorecord.Built[messagetype_pb.TypeView] {
	return (&messagetype_pb.TypeBuilder{}).SetName(name).Build()
}

// NewProtoFormat returns a Format for payloads containing a single message
// having a given full name.
func NewProtoFormat(messageName string) Format {
	return NewProtoFormatOfType(NewType(messageName))
}

// NewProtoFormatOfType returns a Format for payloads containing a single
// message of a given type, which may be an instance of a template.
func NewProtoFormatOfType(messageType protorecord.Built[messagetype_pb.TypeView]) Format {
	return newFormat((&model_format_pb.FormatBuilder{}).SetProto(messageType))
}

// NewProtoListFormat returns a Format for payloads containing a list of
// messages having a given full name.
func NewProtoListFormat(messageName string) Format {
	return NewProtoListFormatOfType(NewType(messageName))
}

// NewProtoListFormatOfType returns a Format for payloads containing a
// list of messages of a given type, which may be an instance of a
// template.
func NewProtoListFormatOfType(messageType protorecord.Built[messagetype_pb.TypeView]) Format {
	return newFormat((&model_format_pb.FormatBuilder{}).SetProtoList(messageType))
}

// NewFormatFromView converts a bonanza.model.format.Format message to a
// Format. If the message contains fields that are unknown to the schema
// (e.g., because it describes a format that is not known), the zero
// value is returned.
func NewFormatFromView(m model_format_pb.FormatView) Format {
	if !m.IsSet() {
		return Format{}
	}
	f, err := protorecord.NewKey(protorecord.EmbedVerbatim(m))
	if err != nil {
		return Format{}
	}
	return f
}

// ToPathSegment converts a Format to a pathname component, containing a
// marshaled and base64 encoded bonanza.model.format.Format message. This
// corresponds to the paths accepted by tools like bonanza_browser. If no
// format is set, false is returned.
func ToPathSegment(f Format) (string, bool) {
	if f == (Format{}) {
		return "", false
	}
	return base64.RawURLEncoding.EncodeToString(protorecord.Marshal(f.Built())), true
}

// NewFormatFromPathSegment converts a pathname component created by
// ToPathSegment() back to a Format.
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
	if f == (Format{}) {
		return Format{}, errors.New("unknown format")
	}
	return f, nil
}
