package btree

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
)

// find an entry contained in a B-tree.
func find[TNode protorecord.RepeatedElement[TNode], TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[TNode]],
	list model_core.Message[protorecord.Repeated[TNode], TReference],
	cmp func(model_core.Message[TNode, TReference]) (int, model_core_pb.DecodableReferenceView),
) (model_core.Message[TNode, TReference], error) {
	return findWithPredecessors(ctx, reader, list, cmp, func(model_core.Message[protorecord.Repeated[TNode], TReference], int) {})
}

// findWithPredecessors finds an entry contained in a B-tree, similar to
// find(). While descending into the B-tree, it also calls a function
// exactly once for every level, providing the list of entries at that
// level and the number of entries at the start of that list that
// precede the one that was selected. This can be used to compute
// properties of everything ordered before the entry that is found, such
// as its index.
func findWithPredecessors[TNode protorecord.RepeatedElement[TNode], TReference any](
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

// FindBySummary finds a leaf contained in a B-tree whose nodes are
// instances of the bonanza.model.core.btree.Node template.
//
// The comparison functions are called with leaves and with the
// summaries of parent nodes. They return how the leaf that is searched
// for compares to the leaf or to the first leaf contained in the
// parent node, respectively. If no leaf matches, a message that is not
// set is returned.
func FindBySummary[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.Repeated[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
	compareLeaf func(TLeafView) int,
	compareSummary func(TSummary) int,
) (model_core.Message[TLeafView, TReference], error) {
	return FindBySummaryWithPredecessors(ctx, reader, root, summarizer, compareLeaf, compareSummary, func(TSummary) {})
}

// FindBySummaryWithPredecessors finds a leaf contained in a B-tree,
// similar to FindBySummary(). In addition, it calls a function for each
// node that precedes the leaf, providing its summary. This can be used
// to compute properties of everything ordered before the leaf, such as
// its index.
func FindBySummaryWithPredecessors[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.Repeated[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
	compareLeaf func(TLeafView) int,
	compareSummary func(TSummary) int,
	predecessor func(TSummary),
) (model_core.Message[TLeafView, TReference], error) {
	var errSummary error
	getSummary := func(node model_core_btree_pb.NodeView[TLeafView, TSummaryView]) (TSummary, bool) {
		var summary TSummary
		var err error
		switch node.WhichLevel() {
		case model_core_btree_pb.Node_Leaf_case:
			summary, err = summarizer.LeafFromView(node.GetLeaf())
		case model_core_btree_pb.Node_Parent_case:
			summary, err = summarizer.ParentFromView(node.GetParent().GetSummary())
		default:
			err = errInvalidNode
		}
		if err != nil {
			if errSummary == nil {
				errSummary = err
			}
			return summary, false
		}
		return summary, true
	}
	node, err := findWithPredecessors(
		ctx,
		reader,
		root,
		func(node model_core.Message[model_core_btree_pb.NodeView[TLeafView, TSummaryView], TReference]) (int, model_core_pb.DecodableReferenceView) {
			switch node.Message.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				return compareLeaf(node.Message.GetLeaf()), model_core_pb.DecodableReferenceView{}
			case model_core_btree_pb.Node_Parent_case:
				parent := node.Message.GetParent()
				summary, ok := getSummary(node.Message)
				if !ok {
					return -1, model_core_pb.DecodableReferenceView{}
				}
				return compareSummary(summary), parent.GetReference()
			default:
				if errSummary == nil {
					errSummary = errInvalidNode
				}
				return -1, model_core_pb.DecodableReferenceView{}
			}
		},
		func(list model_core.Message[protorecord.Repeated[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference], count int) {
			for i := range count {
				if summary, ok := getSummary(list.Message.At(i)); ok {
					predecessor(summary)
				}
			}
		},
	)
	if err != nil {
		return model_core.Message[TLeafView, TReference]{}, err
	}
	if errSummary != nil {
		return model_core.Message[TLeafView, TReference]{}, errSummary
	}
	if !node.IsSet() {
		return model_core.Message[TLeafView, TReference]{}, nil
	}
	return model_core.Nested(node, node.Message.GetLeaf()), nil
}
