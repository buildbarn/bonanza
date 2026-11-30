package btree

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	"bonanza.build/pkg/storage/object"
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
				Capturing(
					btreeContext.Context,
					btreeContext.Capturer,
					NewSummarizingParentNodeComputer[TLeafView, TSummaryView, TSummary, TMetadata](summarizer),
				),
			),
		),
	}
}

// PushLeaf inserts a leaf at the very end of the B-tree.
func (b SchemaBuilder[TLeafView, TSummaryView, TSummary, TMetadata]) PushLeaf(leaf model_core.PatchedMessage[protorecord.Built[TLeafView], TMetadata], summary TSummary) error {
	return b.PushChild(model_core.NewPatchedMessage(NewLeaf[TLeafView, TSummaryView](leaf.Message, summary), leaf.Patcher))
}

// NewSummarizingParentNodeComputer returns a CapturedParentNodeComputer
// for B-trees whose nodes are instances of the
// bonanza.model.core.btree.Node template. It creates parent nodes whose
// summary is computed by combining the summaries of their children. It
// can be used in combination with MaybeMergeNodes().
func NewSummarizingParentNodeComputer[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
](
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
) CapturedParentNodeComputer[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata] {
	return func(
		createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]],
		childNodes model_core.Message[[]SchemaNode[TLeafView, TSummaryView, TSummary], object.LocalReference],
	) model_core.PatchedMessage[SchemaNode[TLeafView, TSummaryView, TSummary], TMetadata] {
		summaries := make([]TSummary, 0, len(childNodes.Message))
		for _, childNode := range childNodes.Message {
			summaries = append(summaries, childNode.Summary)
		}
		summary := summarizer.Combine(summaries)

		patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
		return model_core.NewPatchedMessage(
			SchemaNode[TLeafView, TSummaryView, TSummary]{
				Built: (&model_core_btree_pb.NodeBuilder[TLeafView, TSummaryView]{}).
					SetParent(
						(&model_core_btree_pb.Node_ParentBuilder[TLeafView, TSummaryView]{}).
							SetReference(patcher.AddDecodableReference(createdObject).Build()).
							SetSummary(summarizer.Build(summary)).
							Build(),
					).
					Build(),
				Summary:  summary,
				isParent: true,
			},
			patcher,
		)
	}
}
