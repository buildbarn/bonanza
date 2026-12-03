package format

import (
	"bonanza.build/pkg/encoding/protorecord"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ProtoList is an Unmarshaler for payloads containing a list of
// Protobuf messages, stored in the list layout (see
// protorecord.AppendList). It returns read-only views of the messages
// instead of unmarshaling them. Such payloads can be created using
// MessageListMarshaler. Instances can be created using NewProtoList().
type ProtoList[T ListViewParser[T]] struct{}

// ListViewParser is the constraint for the views of elements of lists
// that can be unmarshaled by ProtoList.
type ListViewParser[T any] interface {
	protorecord.RepeatedMessageElement[T]
	ViewParser[T]
}

// NewProtoList creates a ProtoList for payloads containing a list of
// messages, for which a view of type T is generated.
func NewProtoList[T ListViewParser[T]]() ProtoList[T] {
	return ProtoList[T]{}
}

// Format returns the format of the payloads.
func (ProtoList[T]) Format() Format {
	var zero T
	return NewProtoListFormat(zero.Type())
}

// Unmarshal returns views of a list of Protobuf messages. Each
// element is validated, but views of the elements are only created
// when they are accessed.
func (ProtoList[T]) Unmarshal(data []byte, degree int) (protorecord.RepeatedMessage[T], error) {
	list, err := protorecord.ParseRepeatedMessage[T](
		data,
		func(r protorecord.Region) error {
			var zero T
			_, err := zero.Parse(r, protorecord.DefaultMaximumDepth, degree)
			return err
		},
	)
	if err != nil {
		return protorecord.RepeatedMessage[T]{}, status.Error(codes.InvalidArgument, err.Error())
	}
	return list, nil
}
