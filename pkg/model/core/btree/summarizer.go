package btree

import (
	"bonanza.build/pkg/encoding/protorecord"
)

// Summarizer computes the summaries of a B-tree. TSummary is a native
// representation of the summary, chosen by the implementation.
type Summarizer[TLeafView, TSummaryView, TSummary any] interface {
	// Combine the summaries of the children of a parent node.
	// Combining must be associative, as the shape of a B-tree
	// depends on where the chunker places cuts. An error may be
	// returned if the summary cannot be represented (e.g., due to
	// overflows).
	Combine(children []TSummary) (TSummary, error)
	// Build converts a summary to the message stored in a parent
	// node.
	Build(TSummary) protorecord.Built[TSummaryView]

	// LeafFromView reads the summary of a leaf.
	LeafFromView(TLeafView) (TSummary, error)
	// ParentFromView reads the summary of a parent node from the
	// message stored in it.
	ParentFromView(TSummaryView) (TSummary, error)
}
