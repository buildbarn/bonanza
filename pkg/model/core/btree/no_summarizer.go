package btree

import (
	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
)

// NoSummarizer is the Summarizer of B-trees whose parent nodes don't
// hold a summary, which use google.protobuf.Empty as the type of the
// summary. As the summary is left unset, it does not take up any space.
type NoSummarizer[TLeafView any] struct{}

var _ Summarizer[struct{}, wellknown.EmptyView, struct{}] = NoSummarizer[struct{}]{}

// Combine the summaries of the children of a parent node, which is a
// no-op.
func (NoSummarizer[TLeafView]) Combine([]struct{}) (struct{}, error) {
	return struct{}{}, nil
}

// Build the summary of a parent node, which is left unset.
func (NoSummarizer[TLeafView]) Build(struct{}) protorecord.Built[wellknown.EmptyView] {
	return protorecord.Built[wellknown.EmptyView]{}
}

// LeafFromView returns the summary of a leaf, which is empty.
func (NoSummarizer[TLeafView]) LeafFromView(TLeafView) (struct{}, error) {
	return struct{}{}, nil
}

// ParentFromView returns the summary of a parent node, which is empty.
func (NoSummarizer[TLeafView]) ParentFromView(wellknown.EmptyView) (struct{}, error) {
	return struct{}{}, nil
}
