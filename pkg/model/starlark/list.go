package starlark

import (
	"context"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"
)

// AllListLeafElements walks over a list and returns all leaf elements
// contained within.
func AllListLeafElements[TReference object.BasicReference](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.ValueListView]],
	rootList model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.ValueListView], TReference],
	errOut *error,
) iter.Seq[model_core.Message[model_starlark_pb.ValueView, TReference]] {
	return btree.AllLeaves(ctx, reader, rootList, errOut)
}

// AllListLeafElementsSkippingDuplicateParents walks over a list and
// returns all leaf elements contained within. In the process, it
// records which parent elements are encountered and skips duplicates.
//
// This function can be used to efficiently iterate lists that should be
// interpreted as sets. As depsets are backed by lists internally, this
// function can be used in part to implement depset.to_list().
//
// Note that this function does not perform deduplication of leaf
// elements. Only parents are deduplicated.
func AllListLeafElementsSkippingDuplicateParents[TReference object.BasicReference](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.ValueListView]],
	rootList model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.ValueListView], TReference],
	listsSeen map[model_core.Decodable[object.LocalReference]]struct{},
	errOut *error,
) iter.Seq[model_core.Message[model_starlark_pb.ValueView, TReference]] {
	return btree.AllLeavesSkippingDuplicateParents(ctx, reader, rootList, listsSeen, errOut)
}
