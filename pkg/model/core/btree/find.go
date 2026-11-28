package btree

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	model_core_pb "bonanza.build/pkg/proto/model/core"
)

// Find an entry contained in a B-tree.
func Find[TNode protorecord.RepeatedElement[TNode], TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[TNode]],
	list model_core.Message[protorecord.Repeated[TNode], TReference],
	cmp func(model_core.Message[TNode, TReference]) (int, model_core_pb.DecodableReferenceView),
) (model_core.Message[TNode, TReference], error) {
	return FindWithPredecessors(ctx, reader, list, cmp, func(model_core.Message[protorecord.Repeated[TNode], TReference], int) {})
}

// FindWithPredecessors finds an entry contained in a B-tree, similar to
// Find(). While descending into the B-tree, it also calls a function
// exactly once for every level, providing the list of entries at that
// level and the number of entries at the start of that list that
// precede the one that was selected. This can be used to compute
// properties of everything ordered before the entry that is found, such
// as its index.
func FindWithPredecessors[TNode protorecord.RepeatedElement[TNode], TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[TNode]],
	list model_core.Message[protorecord.Repeated[TNode], TReference],
	cmp func(model_core.Message[TNode, TReference]) (int, model_core_pb.DecodableReferenceView),
	predecessors func(list model_core.Message[protorecord.Repeated[TNode], TReference], count int),
) (model_core.Message[TNode, TReference], error) {
	for {
		low, high := 0, list.Message.Len()
		selected := 0
		var childReference model_core_pb.DecodableReferenceView
		for low < high {
			index := int(uint(low+high) >> 1)
			r, reference := cmp(model_core.Nested(list, list.Message.At(index)))
			if r < 0 {
				// Entry should be closer to the start
				// of the list.
				high = index
			} else if r > 0 {
				// Entry should be closer to the end of
				// the list. Do preserve the reference
				// to the child in case we don't find
				// any better matches.
				low = index + 1
				selected = index
				childReference = reference
			} else {
				// Exact match. We may stop searching.
				if !reference.IsSet() {
					predecessors(list, index)
					return model_core.Nested(list, list.Message.At(index)), nil
				}
				selected = index
				childReference = reference
				break
			}
		}
		if !childReference.IsSet() {
			// Found no exact match, and also did not find a
			// child that may include a matching entry.
			return model_core.Message[TNode, TReference]{}, nil
		}

		// Load the child from storage and continue searching.
		predecessors(list, selected)
		var err error
		list, err = model_parser.Dereference(ctx, reader, model_core.Nested(list, childReference))
		if err != nil {
			return model_core.Message[TNode, TReference]{}, err
		}
	}
}
