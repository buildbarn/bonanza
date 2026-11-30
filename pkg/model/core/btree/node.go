package btree

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	"bonanza.build/pkg/storage/object"
)

// Node of a B-tree under construction. As messages that have been built
// can't be read back, the summary of the node is kept next to it, so
// that the summaries of parent nodes can be computed.
type Node[TView, TSummary any] struct {
	protorecord.Built[TView]
	Summary TSummary

	isParent bool
}

// SchemaNode is a node of a B-tree under construction whose nodes are
// instances of the bonanza.model.core.btree.Node template.
type SchemaNode[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
] = Node[model_core_btree_pb.NodeView[TLeafView, TSummaryView], TSummary]

// IsParent returns true if the node refers to an object containing
// additional nodes.
func (n Node[TView, TSummary]) IsParent() bool {
	return n.isParent
}

// NewLeaf creates a leaf node of a B-tree under construction, given the
// leaf and its summary.
func NewLeaf[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
](leaf protorecord.Built[TLeafView], summary TSummary) SchemaNode[TLeafView, TSummaryView, TSummary] {
	return SchemaNode[TLeafView, TSummaryView, TSummary]{
		Built:   (&model_core_btree_pb.NodeBuilder[TLeafView, TSummaryView]{}).SetLeaf(leaf).Build(),
		Summary: summary,
	}
}

// NewNodeFromView creates a node of a B-tree under construction from
// an existing node that is backed by storage, copying it as is. This
// can be used to construct B-trees that share subtrees with existing
// ones.
func NewNodeFromView[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TReference object.BasicReference,
	TMetadata model_core.ReferenceMetadata,
](
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
	node model_core.Message[model_core_btree_pb.NodeView[TLeafView, TSummaryView], TReference],
	objectCapturer model_core.ExistingObjectCapturer[TReference, TMetadata],
) (model_core.PatchedMessage[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata], error) {
	var summary TSummary
	isParent := false
	switch node.Message.WhichLevel() {
	case model_core_btree_pb.Node_Leaf_case:
		var err error
		if summary, err = summarizer.LeafFromView(node.Message.GetLeaf()); err != nil {
			return model_core.PatchedMessage[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata]{}, err
		}
	case model_core_btree_pb.Node_Parent_case:
		var err error
		if summary, err = summarizer.ParentFromView(node.Message.GetParent().GetSummary()); err != nil {
			return model_core.PatchedMessage[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata]{}, err
		}
		isParent = true
	default:
		return model_core.PatchedMessage[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata]{}, errInvalidNode
	}

	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	return model_core.NewPatchedMessage(
		SchemaNode[TLeafView, TSummaryView, TSummary]{
			Built: model_core.EmbedView(
				patcher,
				node,
				model_core.NewExistingObjectMetadataCreator(node.OutgoingReferences, objectCapturer),
			),
			Summary:  summary,
			isParent: isParent,
		},
		patcher,
	), nil
}

// BuildAll returns the messages of a list of nodes of a B-tree under
// construction, so that they can be stored in a repeated field of a
// message under construction.
func BuildAll[TView, TSummary any](nodes []Node[TView, TSummary]) []protorecord.Built[TView] {
	built := make([]protorecord.Built[TView], 0, len(nodes))
	for _, node := range nodes {
		built = append(built, node.Built)
	}
	return built
}
