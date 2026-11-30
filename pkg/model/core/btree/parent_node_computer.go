package btree

import (
	"context"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
)

// ParentNodeComputer combines the nodes stored in an object into a
// single parent node that refers to the object, so that it can be
// stored in its parent.
type ParentNodeComputer[TNode builderNode, TMetadata model_core.ReferenceMetadata] func(
	createdObject model_core.Decodable[model_core.CreatedObject[TMetadata]],
	childNodes []TNode,
) (model_core.PatchedMessage[TNode, TMetadata], error)

// NewParentNodeComputer returns a ParentNodeComputer that captures the
// object containing the children, and creates a parent node whose
// summary is computed by combining the summaries of the children. It
// can be used in combination with MaybeMergeNodes().
func NewParentNodeComputer[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
](
	ctx context.Context,
	capturer model_core.CreatedObjectCapturer[TMetadata],
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
) ParentNodeComputer[Node[TLeafView, TSummaryView, TSummary], TMetadata] {
	return func(
		createdObject model_core.Decodable[model_core.CreatedObject[TMetadata]],
		childNodes []Node[TLeafView, TSummaryView, TSummary],
	) (model_core.PatchedMessage[Node[TLeafView, TSummaryView, TSummary], TMetadata], error) {
		summaries := make([]TSummary, 0, len(childNodes))
		for _, childNode := range childNodes {
			summaries = append(summaries, childNode.Summary)
		}
		summary, err := summarizer.Combine(summaries)
		if err != nil {
			return model_core.PatchedMessage[Node[TLeafView, TSummaryView, TSummary], TMetadata]{}, err
		}

		metadataEntry, err := createdObject.Value.Capture(ctx, capturer)
		if err != nil {
			return model_core.PatchedMessage[Node[TLeafView, TSummaryView, TSummary], TMetadata]{}, err
		}
		patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
		return model_core.NewPatchedMessage(
			Node[TLeafView, TSummaryView, TSummary]{
				Built: (&model_core_btree_pb.NodeBuilder[TLeafView, TSummaryView]{}).
					SetParent(
						(&model_core_btree_pb.Node_ParentBuilder[TLeafView, TSummaryView]{}).
							SetReference(patcher.AddDecodableReference(model_core.CopyDecodable(createdObject, metadataEntry)).Build()).
							SetSummary(summarizer.Build(summary)).
							Build(),
					).
					Build(),
				Summary:  summary,
				isParent: true,
			},
			patcher,
		), nil
	}
}

// MaybeMergeNodes either returns the top-level nodes of a B-tree in
// literal form, or emits a single parent node referring to the nodes
// stored in a separate object.
//
// This function is typically used in combination with
// inlinedtree.Build() to spill the top-level nodes of a B-tree into a
// separate object, if storing them inline would cause the parent
// object to become too large.
func MaybeMergeNodes[TNode builderNode, TMetadata model_core.ReferenceMetadata](
	nodes []TNode,
	externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
	patcher *model_core.ReferenceMessagePatcher[TMetadata],
	parentNodeComputer ParentNodeComputer[TNode, TMetadata],
) ([]TNode, error) {
	if externalObject == nil || len(nodes) < 1 {
		return nodes, nil
	}

	merged, err := parentNodeComputer(*externalObject, nodes)
	if err != nil {
		return nil, err
	}
	patcher.Merge(merged.Patcher)
	return []TNode{merged.Message}, nil
}
