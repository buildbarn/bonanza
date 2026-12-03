package protorecordtest

import (
	"bonanza.build/pkg/encoding/protorecord"
)

// NewRepeatedMessage creates a RepeatedMessage containing copies of a
// list of views. This allows tests to construct lists of messages
// that are passed to functions that accept a RepeatedMessage.
//
// Non-test code should not need this, as copying messages into a new
// list is expensive. Lists should either be obtained from messages that
// are stored, be built using protorecord.BuildRepeatedMessage(), or be
// passed around as slices or iterators instead.
func NewRepeatedMessage[T interface {
	protorecord.RepeatedMessageElement[T]
	protorecord.Embeddable
}](elements ...T) protorecord.RepeatedMessage[T] {
	built := make([]protorecord.Built[T], 0, len(elements))
	for _, element := range elements {
		built = append(built, EmbedWithSameLinks(element))
	}
	return protorecord.ToView(protorecord.BuildRepeatedMessage(built...))
}
