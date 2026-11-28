package analysis

import (
	"context"
	"errors"
	"fmt"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"
)

// targetLabelNode is a node of a B-tree of TargetLabel messages that is
// under construction. As builders cannot be inspected, the range of
// labels contained in the node is stored separately, so that parent
// nodes can be computed.
type targetLabelNode struct {
	*model_analysis_pb.TargetLabelBuilder

	isParent    bool
	first, last string
}

// newTargetLabelLeaf creates a leaf node of a B-tree of TargetLabel
// messages that is under construction.
func newTargetLabelLeaf(l label.CanonicalLabel) targetLabelNode {
	labelStr := l.String()
	return targetLabelNode{
		TargetLabelBuilder: (&model_analysis_pb.TargetLabelBuilder{}).SetLeaf(labelStr),
		first:              labelStr,
		last:               labelStr,
	}
}

// newTargetLabelNodeFromProto converts an existing node of a B-tree of
// TargetLabel messages to a node that can be added to a B-tree that is
// under construction.
func newTargetLabelNodeFromProto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](capturer model_core.ExistingObjectCapturer[TReference, TMetadata], node model_core.Message[model_analysis_pb.TargetLabelView, TReference]) (model_core.PatchedMessage[targetLabelNode, TMetadata], error) {
	switch node.Message.WhichLevel() {
	case model_analysis_pb.TargetLabel_Leaf_case:
		leaf := node.Message.GetLeaf()
		return model_core.NewSimplePatchedMessage[TMetadata](targetLabelNode{
			TargetLabelBuilder: (&model_analysis_pb.TargetLabelBuilder{}).SetLeaf(leaf),
			first:              leaf,
			last:               leaf,
		}), nil
	case model_analysis_pb.TargetLabel_Parent_case:
		parent := node.Message.GetParent()
		patchedParent := model_core.Patch(capturer, model_core.Nested(node, parent))
		return model_core.NewPatchedMessage(
			targetLabelNode{
				TargetLabelBuilder: (&model_analysis_pb.TargetLabelBuilder{}).SetParent(patchedParent.Message),
				isParent:           true,
				first:              parent.GetFirstLabel(),
				last:               parent.GetLastLabel(),
			},
			patchedParent.Patcher,
		), nil
	default:
		return model_core.PatchedMessage[targetLabelNode, TMetadata]{}, errors.New("invalid target label level type")
	}
}

// addTargetLabelNodes adds the top-level nodes of a B-tree of
// TargetLabel messages to a message under construction.
func addTargetLabelNodes[TBuilder any](nodes []targetLabelNode, add func(protorecord.Built[model_analysis_pb.TargetLabelView]) TBuilder) {
	for _, node := range nodes {
		add(node.TargetLabelBuilder.Build())
	}
}

// newTargetLabelLeafViews creates a list of views of TargetLabel
// messages containing a sorted list of labels, so that they can be
// merged with B-trees that are stored.
func newTargetLabelLeafViews[TReference any](labels []label.CanonicalLabel) model_core.Message[protorecord.Repeated[model_analysis_pb.TargetLabelView], TReference] {
	leaves := make([]model_analysis_pb.TargetLabelView, 0, len(labels))
	for _, l := range labels {
		leaves = append(leaves, protorecord.ToView((&model_analysis_pb.TargetLabelBuilder{}).SetLeaf(l.String()).Build()))
	}
	return model_core.NewSimpleMessage[TReference](protorecord.NewRepeatedFromSlice(leaves))
}

// newTargetLabelTreeBuilder creates a B-tree builder for storing lists
// of TargetLabel messages, as used by the values of QueryExpansion and
// TargetDirectDependencies.
func (c *baseComputer[TReference, TMetadata]) newTargetLabelTreeBuilder(ctx context.Context, analysisEncoders *Encoders[TReference], capturer model_core.CreatedObjectCapturer[TMetadata]) btree.Builder[targetLabelNode, TMetadata] {
	return btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			c.chunkingParameters,
			/* isParent = */ func(node targetLabelNode) bool {
				return node.isParent
			},
		),
		btree.NewObjectCreatingNodeMerger(
			analysisEncoders.Encoder,
			c.referenceFormat,
			/* parentNodeComputer = */ btree.Capturing(ctx, capturer, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], childNodes model_core.Message[[]targetLabelNode, object.LocalReference]) model_core.PatchedMessage[targetLabelNode, TMetadata] {
				firstLabel := childNodes.Message[0].first
				lastLabel := childNodes.Message[len(childNodes.Message)-1].last
				patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
				return model_core.NewPatchedMessage(
					targetLabelNode{
						TargetLabelBuilder: (&model_analysis_pb.TargetLabelBuilder{}).SetParent(
							(&model_analysis_pb.TargetLabel_ParentBuilder{}).
								SetReference(patcher.AddDecodableReference(createdObject).Build()).
								SetFirstLabel(firstLabel).
								SetLastLabel(lastLabel).Build(),
						),
						isParent: true,
						first:    firstLabel,
						last:     lastLabel,
					},
					patcher,
				)
			}),
		),
	)
}

// pushTargetLabel adds a single label to a B-tree of TargetLabel
// messages.
func pushTargetLabel[TMetadata model_core.ReferenceMetadata](treeBuilder btree.Builder[targetLabelNode, TMetadata], l label.CanonicalLabel) error {
	return treeBuilder.PushChild(model_core.NewSimplePatchedMessage[TMetadata](newTargetLabelLeaf(l)))
}

// pushTargetLabelNodes adds existing nodes of a B-tree of TargetLabel
// messages to a B-tree that is under construction.
func pushTargetLabelNodes[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](treeBuilder btree.Builder[targetLabelNode, TMetadata], capturer model_core.ExistingObjectCapturer[TReference, TMetadata], nodes model_core.Message[protorecord.Repeated[model_analysis_pb.TargetLabelView], TReference]) error {
	for node := range nodes.Message.Values() {
		patchedNode, err := newTargetLabelNodeFromProto(capturer, model_core.Nested(nodes, node))
		if err != nil {
			return err
		}
		if err := treeBuilder.PushChild(patchedNode); err != nil {
			return err
		}
	}
	return nil
}

// buildTargetLabels creates a B-tree of TargetLabel messages containing
// a set of labels, in the order defined by label.CanonicalLabel.Compare().
func (c *baseComputer[TReference, TMetadata]) buildTargetLabels(ctx context.Context, analysisEncoders *Encoders[TReference], capturer model_core.CreatedObjectCapturer[TMetadata], labels labelSet) (model_core.PatchedMessage[[]targetLabelNode, TMetadata], error) {
	treeBuilder := c.newTargetLabelTreeBuilder(ctx, analysisEncoders, capturer)
	defer treeBuilder.Discard()
	for _, l := range labels.sorted() {
		if err := pushTargetLabel(treeBuilder, l); err != nil {
			return model_core.PatchedMessage[[]targetLabelNode, TMetadata]{}, err
		}
	}
	return treeBuilder.FinalizeList()
}

// allTargetLabels returns the labels contained in a B-tree of
// TargetLabel messages.
func (*baseComputer[TReference, TMetadata]) allTargetLabels(ctx context.Context, analysisReaders *Readers[TReference], targetLabels model_core.Message[protorecord.Repeated[model_analysis_pb.TargetLabelView], TReference], errOut *error) iter.Seq[label.CanonicalLabel] {
	return func(yield func(label.CanonicalLabel) bool) {
		for entry := range btree.AllLeaves(
			ctx,
			analysisReaders.TargetLabel,
			targetLabels,
			func(entry model_core.Message[model_analysis_pb.TargetLabelView, TReference]) (model_core_pb.DecodableReferenceView, error) {
				return entry.Message.GetParent().GetReference(), nil
			},
			errOut,
		) {
			if entry.Message.WhichLevel() != model_analysis_pb.TargetLabel_Leaf_case {
				*errOut = errors.New("not a valid leaf entry")
				return
			}
			leaf := entry.Message.GetLeaf()
			targetLabel, err := label.NewCanonicalLabel(leaf)
			if err != nil {
				*errOut = fmt.Errorf("invalid target label %#v: %w", leaf, err)
				return
			}
			if !yield(targetLabel) {
				return
			}
		}
	}
}
