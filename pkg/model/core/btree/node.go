package btree

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	"bonanza.build/pkg/storage/object"
)

// Node of a B-tree under construction, whose nodes are instances of the
// bonanza.model.core.btree.Node template. As messages that have been
// built can't be read back, the summary of the node is kept next to it,
// so that the summaries of parent nodes can be computed.
type Node[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
] struct {
	protorecord.Built[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]
	Summary TSummary

	isParent bool
}

// builderNode is the constraint of the nodes that are processed by the
// building blocks of Builder. It is only implemented by Node.
type builderNode interface {
	protorecord.PayloadBuilder
	IsParent() bool
}

// IsParent returns true if the node refers to an object containing
// additional nodes.
func (n Node[TLeafView, TSummaryView, TSummary]) IsParent() bool {
	return n.isParent
}

// NewLeaf creates a leaf node of a B-tree under construction, given the
// leaf and its summary.
func NewLeaf[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
](leaf protorecord.Built[TLeafView], summary TSummary) Node[TLeafView, TSummaryView, TSummary] {
	return Node[TLeafView, TSummaryView, TSummary]{
		Built:   (&model_core_btree_pb.NodeBuilder[TLeafView, TSummaryView]{}).SetLeaf(leaf).Build(),
		Summary: summary,
	}
}

// NewNodeFromView creates a node of a B-tree under construction from
// an existing node that is backed by storage, copying it as is. This
// can be used to construct B-trees that share subtrees with existing
// ones.
func NewNodeFromView[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
	TReference object.BasicReference,
	TMetadata model_core.ReferenceMetadata,
](
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
	node model_core.Message[model_core_btree_pb.NodeView[TLeafView, TSummaryView], TReference],
	objectCapturer model_core.ExistingObjectCapturer[TReference, TMetadata],
) (model_core.PatchedMessage[Node[TLeafView, TSummaryView, TSummary], TMetadata], error) {
	var summary TSummary
	isParent := false
	switch node.Message.WhichLevel() {
	case model_core_btree_pb.Node_Leaf_case:
		var err error
		if summary, err = summarizer.LeafFromView(node.Message.GetLeaf()); err != nil {
			return model_core.PatchedMessage[Node[TLeafView, TSummaryView, TSummary], TMetadata]{}, err
		}
	case model_core_btree_pb.Node_Parent_case:
		var err error
		if summary, err = summarizer.ParentFromView(node.Message.GetParent().GetSummary()); err != nil {
			return model_core.PatchedMessage[Node[TLeafView, TSummaryView, TSummary], TMetadata]{}, err
		}
		isParent = true
	default:
		return model_core.PatchedMessage[Node[TLeafView, TSummaryView, TSummary], TMetadata]{}, errInvalidNode
	}

	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	return model_core.NewPatchedMessage(
		Node[TLeafView, TSummaryView, TSummary]{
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

// BuildAll combines the messages of a list of nodes of a B-tree under
// construction into a list, so that they can be stored in a repeated
// field of a message under construction.
func BuildAll[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
](nodes []Node[TLeafView, TSummaryView, TSummary]) protorecord.Built[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]] {
	built := make([]protorecord.Built[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], 0, len(nodes))
	for _, node := range nodes {
		built = append(built, node.Built)
	}
	return protorecord.BuildRepeatedMessage(built...)
}
