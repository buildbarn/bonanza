package btree

import (
	"context"
	"errors"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	"bonanza.build/pkg/storage/object"
)

var errInvalidNode = errors.New("node is neither a leaf nor a parent")

// ParentReference is a Traverser for B-trees whose nodes are instances
// of the bonanza.model.core.btree.Node template.
func ParentReference[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TReference any,
](node model_core.Message[model_core_btree_pb.NodeView[TLeafView, TSummaryView], TReference]) (model_core_pb.DecodableReferenceView, error) {
	return node.Message.GetParent().GetReference(), nil
}

// mapNodesToLeaves converts an iterator of nodes of a B-tree to an
// iterator of the leaves contained in them.
func mapNodesToLeaves[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TReference any,
](
	nodes iter.Seq[model_core.Message[model_core_btree_pb.NodeView[TLeafView, TSummaryView], TReference]],
	errOut *error,
) iter.Seq[model_core.Message[TLeafView, TReference]] {
	return func(yield func(model_core.Message[TLeafView, TReference]) bool) {
		for node := range nodes {
			if node.Message.WhichLevel() != model_core_btree_pb.Node_Leaf_case {
				*errOut = errInvalidNode
				return
			}
			if !yield(model_core.Nested(node, node.Message.GetLeaf())) {
				return
			}
		}
	}
}

// Leaves can be used to iterate all leaves contained in a B-tree whose
// nodes are instances of the bonanza.model.core.btree.Node template.
//
// Errors are reported in the same way as AllLeaves().
func Leaves[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.Repeated[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	errOut *error,
) iter.Seq[model_core.Message[TLeafView, TReference]] {
	return mapNodesToLeaves(
		AllLeaves(ctx, reader, root, ParentReference, errOut),
		errOut,
	)
}

// LeavesSkippingDuplicateParents is identical to Leaves(), except that
// it only traverses the first occurrence of a parent object. See
// AllLeavesSkippingDuplicateParents() for details.
func LeavesSkippingDuplicateParents[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TReference object.BasicReference,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.Repeated[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	parentsSeen map[model_core.Decodable[object.LocalReference]]struct{},
	errOut *error,
) iter.Seq[model_core.Message[TLeafView, TReference]] {
	return mapNodesToLeaves(
		AllLeavesSkippingDuplicateParents(ctx, reader, root, ParentReference, parentsSeen, errOut),
		errOut,
	)
}
