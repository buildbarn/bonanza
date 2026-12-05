package btree

import (
	"context"
	"errors"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	"bonanza.build/pkg/storage/object"
)

var errInvalidNode = errors.New("node is neither a leaf nor a parent")

// allLeaves walks over a B-tree and yields all leaves contained in it.
// If parentsSeen is not nil, it is used to only traverse the first
// occurrence of every parent object.
func allLeaves[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	isParentSeen func(model_core.Message[model_core_btree_pb.Node_ParentView[TLeafView, TSummaryView], TReference]) (bool, error),
	errOut *error,
) iter.Seq[model_core.Message[TLeafView, TReference]] {
	type position struct {
		nodes model_core.Message[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference]
		index int
	}
	return func(yield func(model_core.Message[TLeafView, TReference]) bool) {
		stack := []position{{nodes: root}}
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			if top.index >= top.nodes.Message.Len() {
				stack = stack[:len(stack)-1]
				continue
			}
			node := top.nodes.Message.At(top.index)
			nodes := top.nodes
			top.index++

			switch node.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				if !yield(model_core.Nested(nodes, node.GetLeaf())) {
					return
				}
			case model_core_btree_pb.Node_Parent_case:
				parent := model_core.Nested(nodes, node.GetParent())
				seen, err := isParentSeen(parent)
				if err != nil {
					*errOut = err
					return
				}
				if seen {
					continue
				}
				children, err := model_parser.DereferenceList(
					ctx,
					reader,
					model_core.Nested(parent, parent.Message.GetReference()),
					/* requireNonEmpty = */ true,
				)
				if err != nil {
					*errOut = err
					return
				}
				stack = append(stack, position{nodes: children})
			default:
				*errOut = errInvalidNode
				return
			}
		}
	}
}

// AllLeaves can be used to iterate all leaves contained in a B-tree.
//
// If an error occurs during iteration, it is stored in errOut. errOut is
// not modified otherwise, not even when iteration is stopped early. This
// allows callers to wrap the resulting iterator, and store errors in
// errOut that are raised while processing leaves. Callers should
// therefore initialize errOut to nil prior to iteration.
func AllLeaves[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	errOut *error,
) iter.Seq[model_core.Message[TLeafView, TReference]] {
	return allLeaves(
		ctx,
		reader,
		root,
		func(model_core.Message[model_core_btree_pb.Node_ParentView[TLeafView, TSummaryView], TReference]) (bool, error) {
			return false, nil
		},
		errOut,
	)
}

// AllLeavesSkippingDuplicateParents is identical to AllLeaves(), except
// that it only traverses the first occurrence of a parent object. This
// can be used to traverse structures that contain a large amount of
// redundancy, such as depsets.
//
// Note that this function does not perform deduplication of leaves.
// Only parents are deduplicated.
func AllLeavesSkippingDuplicateParents[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TReference object.BasicReference,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	parentsSeen map[model_core.Decodable[object.LocalReference]]struct{},
	errOut *error,
) iter.Seq[model_core.Message[TLeafView, TReference]] {
	return allLeaves(
		ctx,
		reader,
		root,
		func(parent model_core.Message[model_core_btree_pb.Node_ParentView[TLeafView, TSummaryView], TReference]) (bool, error) {
			parentReference, err := model_core.FlattenDecodableReference(model_core.Nested(parent, parent.Message.GetReference()))
			if err != nil {
				return false, err
			}
			key := model_core.CopyDecodable(parentReference, parentReference.Value.GetLocalReference())
			if _, ok := parentsSeen[key]; ok {
				return true, nil
			}
			parentsSeen[key] = struct{}{}
			return false, nil
		},
		errOut,
	)
}
