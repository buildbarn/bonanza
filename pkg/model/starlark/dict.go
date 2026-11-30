package starlark

import (
	"context"
	"errors"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_parser "bonanza.build/pkg/model/parser"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

// AllDictLeafEntries iterates over a dict that is backed by storage,
// returning both the key and value of every entry contained within.
func AllDictLeafEntries[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[model_starlark_pb.DictEntryListView]],
	rootDict model_core.Message[model_starlark_pb.DictView, TReference],
	errOut *error,
) iter.Seq2[model_core.Message[model_starlark_pb.ValueView, TReference], model_core.Message[model_starlark_pb.ValueView, TReference]] {
	allLeaves := btree.AllLeaves(
		ctx,
		reader,
		model_core.Nested(rootDict, rootDict.Message.GetEntries()),
		func(entry model_core.Message[model_starlark_pb.DictEntryListView, TReference]) (model_core_pb.DecodableReferenceView, error) {
			return entry.Message.GetParent().GetReference(), nil
		},
		errOut,
	)
	return func(yield func(model_core.Message[model_starlark_pb.ValueView, TReference], model_core.Message[model_starlark_pb.ValueView, TReference]) bool) {
		allLeaves(func(entry model_core.Message[model_starlark_pb.DictEntryListView, TReference]) bool {
			if entry.Message.WhichLevel() != model_core_btree_pb.Node_Leaf_case {
				*errOut = errors.New("not a valid leaf entry")
				return false
			}
			leaf := entry.Message.GetLeaf()
			return yield(
				model_core.Nested(entry, leaf.GetKey()),
				model_core.Nested(entry, leaf.GetValue()),
			)
		})
	}
}
