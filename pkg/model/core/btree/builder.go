package btree

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
)

// Builder of B-trees whose nodes are instances of the
// bonanza.model.core.btree.Node template. Summaries of parent nodes are
// computed using a Summarizer.
type Builder[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
] struct {
	TreeBuilder[Node[TLeafView, TSummaryView, TSummary], TMetadata]
}

// NewBuilder creates a Builder that is in the initial state (i.e., does
// not contain any nodes). The provided context is used to capture the
// objects that are created, until the Builder is finalized or
// discarded.
func NewBuilder[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
](
	ctx context.Context,
	options Options[TMetadata],
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
) Builder[TLeafView, TSummaryView, TSummary, TMetadata] {
	return Builder[TLeafView, TSummaryView, TSummary, TMetadata]{
		TreeBuilder: NewHeightAwareBuilder(
			NewProllyChunkerFactory[Node[TLeafView, TSummaryView, TSummary], TMetadata](options.ChunkingParameters),
			newObjectCreatingNodeMerger(
				options.Encoder,
				options.ChunkingParameters.GetReferenceFormat(),
				newParentNodeComputer(ctx, options.Capturer, summarizer),
			),
		),
	}
}

// PushLeaf inserts a leaf at the very end of the B-tree.
func (b Builder[TLeafView, TSummaryView, TSummary, TMetadata]) PushLeaf(leaf model_core.PatchedMessage[protorecord.Built[TLeafView], TMetadata], summary TSummary) error {
	return b.PushChild(model_core.NewPatchedMessage(NewLeaf[TLeafView, TSummaryView](leaf.Message, summary), leaf.Patcher))
}
