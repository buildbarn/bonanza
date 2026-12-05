package btree

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
)

// Find a leaf contained in a B-tree.
//
// The comparison functions are called with leaves and with the
// summaries of parent nodes. They return how the leaf that is searched
// for compares to the leaf or to the first leaf contained in the
// parent node, respectively. If no leaf matches, a message that is not
// set is returned.
func Find[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
	compareLeaf func(TLeafView) int,
	compareSummary func(TSummary) int,
) (model_core.Message[TLeafView, TReference], error) {
	return FindWithPredecessors(ctx, reader, root, summarizer, compareLeaf, compareSummary, func(TSummary) {})
}

// FindWithPredecessors finds a leaf contained in a B-tree, similar to
// Find(). In addition, it calls a function for each node that precedes
// the leaf, providing its summary. This can be used to compute
// properties of everything ordered before the leaf, such as its index.
// Predecessors are only reported if a matching leaf is found.
func FindWithPredecessors[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
	compareLeaf func(TLeafView) int,
	compareSummary func(TSummary) int,
	predecessor func(TSummary),
) (model_core.Message[TLeafView, TReference], error) {
	// Summaries of the nodes preceding the selected node at each
	// level. These are only reported once a match is found.
	var predecessors []TSummary
	addPredecessors := func(nodes protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], count int) error {
		for i := range count {
			var summary TSummary
			var err error
			switch node := nodes.At(i); node.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				summary, err = summarizer.LeafFromView(node.GetLeaf())
			case model_core_btree_pb.Node_Parent_case:
				summary, err = summarizer.ParentFromView(node.GetParent().GetSummary())
			default:
				err = errInvalidNode
			}
			if err != nil {
				return err
			}
			predecessors = append(predecessors, summary)
		}
		return nil
	}

	nodes := root
	for {
		// Binary search for the last node whose first leaf
		// precedes or is equal to the leaf that is searched
		// for. If this node is a parent, descend into it.
		low, high := 0, nodes.Message.Len()
		selectedParent := -1
	Search:
		for low < high {
			index := int(uint(low+high) >> 1)
			switch node := nodes.Message.At(index); node.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				leaf := node.GetLeaf()
				r := compareLeaf(leaf)
				if r == 0 {
					// Exact match.
					if err := addPredecessors(nodes.Message, index); err != nil {
						return model_core.Message[TLeafView, TReference]{}, err
					}
					for _, summary := range predecessors {
						predecessor(summary)
					}
					return model_core.Nested(nodes, leaf), nil
				}
				if r < 0 {
					high = index
				} else {
					// The leaf precedes the one that is
					// searched for, meaning that none of
					// the parents preceding it can
					// contain it.
					low = index + 1
					selectedParent = -1
				}
			case model_core_btree_pb.Node_Parent_case:
				summary, err := summarizer.ParentFromView(node.GetParent().GetSummary())
				if err != nil {
					return model_core.Message[TLeafView, TReference]{}, err
				}
				r := compareSummary(summary)
				if r < 0 {
					high = index
				} else {
					selectedParent = index
					if r == 0 {
						break Search
					}
					low = index + 1
				}
			default:
				return model_core.Message[TLeafView, TReference]{}, errInvalidNode
			}
		}
		if selectedParent < 0 {
			// Found no exact match, and also did not find a
			// parent that may contain a matching leaf.
			return model_core.Message[TLeafView, TReference]{}, nil
		}

		// Load the children of the parent and continue searching.
		if err := addPredecessors(nodes.Message, selectedParent); err != nil {
			return model_core.Message[TLeafView, TReference]{}, err
		}
		var err error
		nodes, err = model_parser.DereferenceList(
			ctx,
			reader,
			model_core.Nested(nodes, nodes.Message.At(selectedParent).GetParent().GetReference()),
			/* requireNonEmpty = */ true,
		)
		if err != nil {
			return model_core.Message[TLeafView, TReference]{}, err
		}
	}
}
