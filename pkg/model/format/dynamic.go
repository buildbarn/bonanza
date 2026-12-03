package format

import (
	"fmt"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Dynamic is a Format for payloads containing a single message, whose
// type is only known at runtime. Messages are accessed using
// reflection.DynamicMessage.
type Dynamic struct {
	descriptor reflection.MessageDescriptor
}

var (
	_ Marshaler[reflection.DynamicMessage]   = Dynamic{}
	_ Unmarshaler[reflection.DynamicMessage] = Dynamic{}
)

// NewDynamic creates a Dynamic for a given message type.
func NewDynamic(descriptor reflection.MessageDescriptor) Dynamic {
	return Dynamic{descriptor: descriptor}
}

// descriptorType returns the type of the messages described by a
// descriptor. For instances of templates, the type contains the types
// of the type arguments.
func descriptorType(descriptor reflection.MessageDescriptor) protorecord.Built[messagetype_pb.TypeView] {
	t, err := protorecord.Parse[messagetype_pb.TypeView](descriptor.MarshaledType(), 0)
	if err != nil {
		panic(fmt.Sprintf("invalid type of message %s: %s", descriptor.FullName(), err))
	}
	return protorecord.NewEmbedded(t, func(uint32) *uint32 { panic("message types cannot contain links") })
}

// NewDynamicFromName creates a Dynamic for a message type, which is
// looked up by name in a registry.
func NewDynamicFromName(registry *reflection.Registry, typeName string) (Dynamic, error) {
	descriptor, ok := registry.FindMessageByName(typeName)
	if !ok {
		return Dynamic{}, status.Errorf(codes.InvalidArgument, "Unknown message type %#v", typeName)
	}
	return NewDynamic(descriptor), nil
}

// Format returns the format of the payloads.
func (f Dynamic) Format() Format {
	return NewProtoFormat(descriptorType(f.descriptor))
}

// Unmarshal validates a message and provides access to its contents.
func (f Dynamic) Unmarshal(data []byte, degree int) (reflection.DynamicMessage, error) {
	m, err := reflection.ParseDynamicMessage(f.descriptor, data, degree)
	if err != nil {
		return reflection.DynamicMessage{}, util.StatusWrapWithCode(err, codes.InvalidArgument, "Failed to parse message")
	}
	return m, nil
}

// NewMarshaler converts a message to a PayloadBuilder that yields the
// message in marshaled form.
func (Dynamic) NewMarshaler(value reflection.DynamicMessage) protorecord.PayloadBuilder {
	return protorecord.BuildBytes(value.Raw())
}

// DynamicList is an Unmarshaler for payloads containing a list of
// messages, whose type is only known at runtime. Messages are accessed
// using reflection.DynamicMessage.
type DynamicList struct {
	descriptor reflection.MessageDescriptor
}

var _ Unmarshaler[[]reflection.DynamicMessage] = DynamicList{}

// NewDynamicList creates a DynamicList for a given message type.
func NewDynamicList(descriptor reflection.MessageDescriptor) DynamicList {
	return DynamicList{descriptor: descriptor}
}

// Format returns the format of the payloads.
func (f DynamicList) Format() Format {
	return NewProtoListFormat(descriptorType(f.descriptor))
}

// Unmarshal validates a list of messages and provides access to their
// contents.
func (f DynamicList) Unmarshal(data []byte, degree int) ([]reflection.DynamicMessage, error) {
	r, err := protorecord.NewRegion(data)
	if err != nil {
		return nil, util.StatusWrapWithCode(err, codes.InvalidArgument, "Failed to parse list")
	}
	l, err := protorecord.ParseList(r)
	if err != nil {
		return nil, util.StatusWrapWithCode(err, codes.InvalidArgument, "Failed to parse list")
	}
	messages := make([]reflection.DynamicMessage, 0, l.Len())
	for i := range l.Len() {
		m, err := reflection.ParseDynamicMessageFromRegion(f.descriptor, l.At(i), degree)
		if err != nil {
			return nil, util.StatusWrapfWithCode(err, codes.InvalidArgument, "Failed to parse element %d", i)
		}
		messages = append(messages, m)
	}
	return messages, nil
}
