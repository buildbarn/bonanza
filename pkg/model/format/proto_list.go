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
type ProtoList[T protorecord.RepeatedElement[T], TPtr ViewParser[T]] struct{}

// NewProtoList creates a ProtoList for payloads containing a list of
// messages, for which a view of type T is generated.
func NewProtoList[T protorecord.RepeatedElement[T], TPtr ViewParser[T]]() ProtoList[T, TPtr] {
	return ProtoList[T, TPtr]{}
}

// Format returns the format of the payloads.
func (ProtoList[T, TPtr]) Format() Format {
	return NewProtoListFormat(TypeName(TPtr(new(T)).Type()))
}

// Unmarshal returns views of a list of Protobuf messages. Each
// element is validated, but views of the elements are only created
// when they are accessed.
func (ProtoList[T, TPtr]) Unmarshal(data []byte, degree int) (protorecord.Repeated[T], error) {
	list, err := protorecord.NewRepeatedFromList[T](
		data,
		func(b []byte) error {
			var v T
			return TPtr(&v).Parse(b, 0, degree)
		},
	)
	if err != nil {
		return protorecord.Repeated[T]{}, status.Error(codes.InvalidArgument, err.Error())
	}
	return list, nil
}
