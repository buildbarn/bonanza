package protorecordtest

import (
	"bonanza.build/pkg/encoding/protorecord"
)

// EmbedWithSameLinks embeds a message backed by a view into a message
// under construction, leaving the indices of its links unaltered. This
// is only correct if the resulting message shares the table of
// outgoing references with the original message.
func EmbedWithSameLinks[TView protorecord.Embeddable](view TView) protorecord.Built[TView] {
	return protorecord.NewEmbedded(view, func(oldIndex uint32) *uint32 { return &oldIndex })
}
