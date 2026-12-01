package btree

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
)

// treeBuilder is the interface of the algorithm that is used by Builder
// to construct B-trees.
type treeBuilder[TNode builderNode, TMetadata model_core.ReferenceMetadata] interface {
	PushChild(node model_core.PatchedMessage[TNode, TMetadata]) error

	// FinalizeList returns the nodes of the root of the B-tree.
	// The root is either smaller than the minimum object size, or
	// only contains a single node.
	//
	// This makes the root suitable for being embedded into the
	// nodes of another B-tree, without causing the objects of that
	// B-tree to exceed the maximum object size. As the root is
	// computed deterministically, embedded and non-embedded
	// instances of the same B-tree have identical roots.
	FinalizeList() (model_core.PatchedMessage[[]TNode, TMetadata], error)

	// FinalizeSingle returns the root of the B-tree as a single
	// node.
	FinalizeSingle() (model_core.PatchedMessage[TNode, TMetadata], error)

	Discard()
}

// Builder of B-trees whose nodes are instances of the
// bonanza.model.core.btree.Node template. Summaries of parent nodes are
// computed using a Summarizer.
type Builder[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
] struct {
	treeBuilder[Node[TLeafView, TSummaryView, TSummary], TMetadata]
}

// NewBuilder creates a Builder that is in the initial state (i.e., does
// not contain any nodes). The provided context is used to capture the
// objects that are created, until the Builder is finalized or
// discarded.
func NewBuilder[
	TLeafView messagetype.MessageView[TLeafView],
	TSummaryView messagetype.MessageView[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
](
	ctx context.Context,
	options Options[TMetadata],
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
) Builder[TLeafView, TSummaryView, TSummary, TMetadata] {
	return Builder[TLeafView, TSummaryView, TSummary, TMetadata]{
		treeBuilder: NewHeightAwareBuilder(
			NewProllyChunkerFactory[Node[TLeafView, TSummaryView, TSummary], TMetadata](options.ChunkingParameters),
			newObjectCreatingNodeMerger(
				options.Encoder,
				options.ReferenceFormat,
				NewParentNodeComputer(ctx, options.Capturer, summarizer),
			),
		),
	}
}

// PushLeaf inserts a leaf at the very end of the B-tree.
func (b Builder[TLeafView, TSummaryView, TSummary, TMetadata]) PushLeaf(leaf model_core.PatchedMessage[protorecord.Built[TLeafView], TMetadata], summary TSummary) error {
	return b.PushChild(model_core.NewPatchedMessage(NewLeaf[TLeafView, TSummaryView](leaf.Message, summary), leaf.Patcher))
}
