package btree

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
)

// SchemaBuilder is a Builder of B-trees whose nodes are instances of
// the bonanza.model.core.btree.Node template. Summaries of parent nodes
// are computed using a Summarizer.
type SchemaBuilder[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
] struct {
	Builder[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata]
}

// NewSchemaBuilder creates a SchemaBuilder that is in the initial state
// (i.e., does not contain any nodes).
func NewSchemaBuilder[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
](
	btreeContext Context[TMetadata],
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
) SchemaBuilder[TLeafView, TSummaryView, TSummary, TMetadata] {
	return SchemaBuilder[TLeafView, TSummaryView, TSummary, TMetadata]{
		Builder: NewHeightAwareBuilder(
			NewProllyChunkerFactory[TMetadata](
				btreeContext.ChunkingParameters,
				SchemaNode[TLeafView, TSummaryView, TSummary].IsParent,
			),
			NewObjectCreatingNodeMerger(
				btreeContext.Encoder,
				btreeContext.ReferenceFormat,
				NewSummarizingParentNodeComputer(btreeContext.Context, btreeContext.Capturer, summarizer),
			),
		),
	}
}

// PushLeaf inserts a leaf at the very end of the B-tree.
func (b SchemaBuilder[TLeafView, TSummaryView, TSummary, TMetadata]) PushLeaf(leaf model_core.PatchedMessage[protorecord.Built[TLeafView], TMetadata], summary TSummary) error {
	return b.PushChild(model_core.NewPatchedMessage(NewLeaf[TLeafView, TSummaryView](leaf.Message, summary), leaf.Patcher))
}

// NewSummarizingParentNodeComputer returns a ParentNodeComputer for
// B-trees whose nodes are instances of the bonanza.model.core.btree.Node
// template. It captures the object containing the children, and
// creates a parent node whose summary is computed by combining the
// summaries of the children. It can be used in combination with
// MaybeMergeNodes().
func NewSummarizingParentNodeComputer[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
](
	ctx context.Context,
	capturer model_core.CreatedObjectCapturer[TMetadata],
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
) ParentNodeComputer[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata] {
	return func(
		createdObject model_core.Decodable[model_core.CreatedObject[TMetadata]],
		childNodes []SchemaNode[TLeafView, TSummaryView, TSummary],
	) (model_core.PatchedMessage[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata], error) {
		summaries := make([]TSummary, 0, len(childNodes))
		for _, childNode := range childNodes {
			summaries = append(summaries, childNode.Summary)
		}
		summary, err := summarizer.Combine(summaries)
		if err != nil {
			return model_core.PatchedMessage[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata]{}, err
		}

		metadataEntry, err := createdObject.Value.Capture(ctx, capturer)
		if err != nil {
			return model_core.PatchedMessage[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata]{}, err
		}
		patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
		return model_core.NewPatchedMessage(
			SchemaNode[TLeafView, TSummaryView, TSummary]{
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
