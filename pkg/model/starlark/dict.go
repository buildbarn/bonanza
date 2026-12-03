package starlark

import (
	"context"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

// AllDictLeafEntries iterates over a dict that is backed by storage,
// returning both the key and value of every entry contained within.
func AllDictLeafEntries[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.RepeatedMessage[model_starlark_pb.Dict_EntryNodeView]],
	rootDict model_core.Message[model_starlark_pb.DictView, TReference],
	errOut *error,
) iter.Seq2[model_core.Message[model_starlark_pb.ValueView, TReference], model_core.Message[model_starlark_pb.ValueView, TReference]] {
	leaves := btree.AllLeaves(ctx, reader, model_core.Nested(rootDict, rootDict.Message.GetEntries()), errOut)
	return func(yield func(model_core.Message[model_starlark_pb.ValueView, TReference], model_core.Message[model_starlark_pb.ValueView, TReference]) bool) {
		leaves(func(entry model_core.Message[model_starlark_pb.Dict_EntryView, TReference]) bool {
			return yield(
				model_core.Nested(entry, entry.Message.GetKey()),
				model_core.Nested(entry, entry.Message.GetValue()),
			)
		})
	}
}
