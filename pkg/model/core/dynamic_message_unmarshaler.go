package core

import (
	"bonanza.build/pkg/encoding/protorecord/reflection"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// DynamicMessageUnmarshaler is an Unmarshaler for payloads containing
// a single message, whose type is only known at runtime. Messages are
// accessed using reflection.DynamicMessage.
type DynamicMessageUnmarshaler struct {
	descriptor reflection.MessageDescriptor
}

var _ Unmarshaler[reflection.DynamicMessage] = DynamicMessageUnmarshaler{}

// NewDynamicMessageUnmarshaler creates a DynamicMessageUnmarshaler for
// a given message type.
func NewDynamicMessageUnmarshaler(descriptor reflection.MessageDescriptor) DynamicMessageUnmarshaler {
	return DynamicMessageUnmarshaler{descriptor: descriptor}
}

// NewDynamicMessageUnmarshalerFromName creates a
// DynamicMessageUnmarshaler for a message type, which is looked up by
// name in a registry.
func NewDynamicMessageUnmarshalerFromName(registry *reflection.Registry, typeName string) (DynamicMessageUnmarshaler, error) {
	descriptor, ok := registry.FindMessageByName(typeName)
	if !ok {
		return DynamicMessageUnmarshaler{}, status.Errorf(codes.InvalidArgument, "Unknown message type %#v", typeName)
	}
	return NewDynamicMessageUnmarshaler(descriptor), nil
}

// Unmarshal validates a message and provides access to its contents.
func (u DynamicMessageUnmarshaler) Unmarshal(data []byte, degree int) (reflection.DynamicMessage, error) {
	m, err := reflection.ParseDynamicMessage(u.descriptor, data, degree)
	if err != nil {
		return reflection.DynamicMessage{}, util.StatusWrapWithCode(err, codes.InvalidArgument, "Failed to parse message")
	}
	return m, nil
}
