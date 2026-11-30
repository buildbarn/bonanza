package btree

import (
	"bonanza.build/pkg/encoding/protorecord"
)

// FirstKeySummarizer is a Summarizer of B-trees whose leaves are sorted
// by key, and whose parent nodes hold the key of the first leaf
// contained in them. This allows leaves to be looked up by key using
// FindBySummary().
type FirstKeySummarizer[TLeafView, TSummaryView, TKey any] struct {
	// LeafKey returns the key of a leaf.
	LeafKey func(TLeafView) TKey
	// ParentKey returns the key stored in a parent node.
	ParentKey func(TSummaryView) TKey
	// BuildKey converts a key to the message stored in parent nodes.
	BuildKey func(TKey) protorecord.Built[TSummaryView]
}

// Combine the summaries of the children of a parent node, by returning
// the key of the first child.
func (FirstKeySummarizer[TLeafView, TSummaryView, TKey]) Combine(children []TKey) (TKey, error) {
	return children[0], nil
}

// Build the summary of a parent node.
func (s FirstKeySummarizer[TLeafView, TSummaryView, TKey]) Build(key TKey) protorecord.Built[TSummaryView] {
	return s.BuildKey(key)
}

// LeafFromView returns the key of a leaf.
func (s FirstKeySummarizer[TLeafView, TSummaryView, TKey]) LeafFromView(leaf TLeafView) (TKey, error) {
	return s.LeafKey(leaf), nil
}

// ParentFromView returns the key of the first leaf contained in a
// parent node.
func (s FirstKeySummarizer[TLeafView, TSummaryView, TKey]) ParentFromView(summary TSummaryView) (TKey, error) {
	return s.ParentKey(summary), nil
}
