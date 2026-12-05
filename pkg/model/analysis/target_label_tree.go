package analysis

import (
	"context"
	"fmt"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	"bonanza.build/pkg/storage/object"
)

// targetLabelListSummary is the native representation of the summary
// of a B-tree of type TargetLabelList: the range of labels contained
// in it.
type targetLabelListSummary struct {
	first, last string
}

// targetLabelListSummarizer is the summarizer of B-trees of type
// TargetLabelList.
type targetLabelListSummarizer struct{}

var _ btree.Summarizer[wellknown.StringValueView, model_analysis_pb.TargetLabelListSummaryView, targetLabelListSummary] = targetLabelListSummarizer{}

func (targetLabelListSummarizer) Combine(children []targetLabelListSummary) (targetLabelListSummary, error) {
	return targetLabelListSummary{
		first: children[0].first,
		last:  children[len(children)-1].last,
	}, nil
}

func (targetLabelListSummarizer) Build(summary targetLabelListSummary) protorecord.Built[model_analysis_pb.TargetLabelListSummaryView] {
	return (&model_analysis_pb.TargetLabelListSummaryBuilder{}).
		SetFirstLabel(summary.first).
		SetLastLabel(summary.last).
		Build()
}

func (targetLabelListSummarizer) LeafFromView(leaf wellknown.StringValueView) (targetLabelListSummary, error) {
	l := leaf.GetValue()
	return targetLabelListSummary{first: l, last: l}, nil
}

func (targetLabelListSummarizer) ParentFromView(summary model_analysis_pb.TargetLabelListSummaryView) (targetLabelListSummary, error) {
	return targetLabelListSummary{
		first: summary.GetFirstLabel(),
		last:  summary.GetLastLabel(),
	}, nil
}

// targetLabelNode is a node of a B-tree of type TargetLabelList that
// is under construction.
type targetLabelNode = btree.Node[wellknown.StringValueView, model_analysis_pb.TargetLabelListSummaryView, targetLabelListSummary]

// newTargetLabelValue creates the leaf of a B-tree of type
// TargetLabelList containing a label.
func newTargetLabelValue(l label.CanonicalLabel) protorecord.Built[wellknown.StringValueView] {
	return wellknown.NewStringValue(l.String())
}

// newTargetLabelNodeFromProto converts an existing node of a B-tree of
// type TargetLabelList to a node that can be added to a B-tree that is
// under construction.
func newTargetLabelNodeFromProto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](capturer model_core.ExistingObjectCapturer[TReference, TMetadata], node model_core.Message[model_analysis_pb.TargetLabelListView, TReference]) (model_core.PatchedMessage[targetLabelNode, TMetadata], error) {
	return btree.NewNodeFromView(targetLabelListSummarizer{}, node, capturer)
}

// newTargetLabelLeafViews creates a list of views of nodes of type
// TargetLabelList containing a sorted list of labels, so that they can
// be merged with B-trees that are stored.
func newTargetLabelLeafViews[TReference any](labels []label.CanonicalLabel) model_core.Message[protorecord.RepeatedMessage[model_analysis_pb.TargetLabelListView], TReference] {
	leaves := make([]protorecord.Built[model_analysis_pb.TargetLabelListView], 0, len(labels))
	for _, l := range labels {
		leaves = append(leaves, (&model_analysis_pb.TargetLabelListBuilder{}).SetLeaf(newTargetLabelValue(l)).Build())
	}
	return model_core.NewSimpleMessage[TReference](protorecord.ToView((&list_pb.ListBuilder[model_analysis_pb.TargetLabelListView]{}).SetElements(protorecord.BuildRepeatedMessage(leaves...)).Build()).GetElements())
}

// newTargetLabelTreeBuilder creates a B-tree builder for storing lists
// of labels, as used by the values of QueryExpansion and
// TargetDirectDependencies.
func (c *baseComputer[TReference, TMetadata]) newTargetLabelTreeBuilder(ctx context.Context, analysisEncoders *Encoders[TReference], capturer model_core.CreatedObjectCapturer[TMetadata]) btree.Builder[wellknown.StringValueView, model_analysis_pb.TargetLabelListSummaryView, targetLabelListSummary, TMetadata] {
	return btree.NewBuilder(
		ctx,
		c.btreeOptions(capturer, analysisEncoders),
		btree.Summarizer[wellknown.StringValueView, model_analysis_pb.TargetLabelListSummaryView, targetLabelListSummary](targetLabelListSummarizer{}),
	)
}

// pushTargetLabel adds a single label to a B-tree of type
// TargetLabelList.
func pushTargetLabel[TMetadata model_core.ReferenceMetadata](treeBuilder btree.Builder[wellknown.StringValueView, model_analysis_pb.TargetLabelListSummaryView, targetLabelListSummary, TMetadata], l label.CanonicalLabel) error {
	labelStr := l.String()
	return treeBuilder.PushChild(model_core.NewSimplePatchedMessage[TMetadata](
		btree.NewLeaf[wellknown.StringValueView, model_analysis_pb.TargetLabelListSummaryView](
			newTargetLabelValue(l),
			targetLabelListSummary{first: labelStr, last: labelStr},
		),
	))
}

// pushTargetLabelNodes adds existing nodes of a B-tree of TargetLabel
// messages to a B-tree that is under construction.
func pushTargetLabelNodes[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](treeBuilder btree.Builder[wellknown.StringValueView, model_analysis_pb.TargetLabelListSummaryView, targetLabelListSummary, TMetadata], capturer model_core.ExistingObjectCapturer[TReference, TMetadata], nodes model_core.Message[protorecord.RepeatedMessage[model_analysis_pb.TargetLabelListView], TReference]) error {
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
func (*baseComputer[TReference, TMetadata]) allTargetLabels(ctx context.Context, analysisReaders *Readers[TReference], targetLabels model_core.Message[protorecord.RepeatedMessage[model_analysis_pb.TargetLabelListView], TReference], errOut *error) iter.Seq[label.CanonicalLabel] {
	return func(yield func(label.CanonicalLabel) bool) {
		for leaf := range btree.AllLeaves(ctx, analysisReaders.TargetLabel, targetLabels, errOut) {
			labelStr := leaf.Message.GetValue()
			targetLabel, err := label.NewCanonicalLabel(labelStr)
			if err != nil {
				*errOut = fmt.Errorf("invalid target label %#v: %w", labelStr, err)
				return
			}
			if !yield(targetLabel) {
				return
			}
		}
	}
}
