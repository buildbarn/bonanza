package parser

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Dereference a reference message, returning the value that's
// associated with it.
func Dereference[
	TValue any,
	TReference any,
](
	ctx context.Context,
	reader DecodingObjectReader[TReference, TValue],
	m model_core.Message[model_core_pb.DecodableReferenceView, TReference],
) (TValue, error) {
	reference, err := model_core.FlattenDecodableReference(m)
	if err != nil {
		var bad TValue
		return bad, err
	}
	return reader.ReadObject(ctx, reference)
}

// MaybeDereference is identical to Dereference, except that it returns
// a default instance in case the reference message is not set.
func MaybeDereference[
	TValue any,
	TReference any,
](
	ctx context.Context,
	reader DecodingObjectReader[TReference, TValue],
	m model_core.Message[model_core_pb.DecodableReferenceView, TReference],
) (TValue, error) {
	if !m.Message.IsSet() {
		var zero TValue
		return zero, nil
	}
	return Dereference(ctx, reader, m)
}

// DereferenceList dereferences a reference message pointing to an
// object containing a bonanza.encoding.protorecord.list.List<T>
// message, returning the elements of the list.
//
// Empty lists are not stored in objects. Instead, they are represented
// by leaving the reference message unset. Objects containing an empty
// list are therefore rejected. If requireNonEmpty is false, an empty
// list is returned if the reference message is unset. If
// requireNonEmpty is true, an error is returned instead. This is useful
// for references that should always point to an object containing one
// or more elements, such as the references of parent nodes of B-trees.
func DereferenceList[
	TElement messagetype_pb.TemplateArgument[TElement],
	TReference any,
](
	ctx context.Context,
	reader MessageObjectReader[TReference, list_pb.ListView[TElement]],
	m model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	requireNonEmpty bool,
) (model_core.Message[protorecord.RepeatedMessage[TElement], TReference], error) {
	if !requireNonEmpty && !m.Message.IsSet() {
		return model_core.Message[protorecord.RepeatedMessage[TElement], TReference]{}, nil
	}
	list, err := Dereference(ctx, reader, m)
	if err != nil {
		return model_core.Message[protorecord.RepeatedMessage[TElement], TReference]{}, err
	}
	elements := list.Message.GetElements()
	if elements.IsEmpty() {
		return model_core.Message[protorecord.RepeatedMessage[TElement], TReference]{}, status.Error(codes.InvalidArgument, "List is empty")
	}
	return model_core.Nested(list, elements), nil
}
