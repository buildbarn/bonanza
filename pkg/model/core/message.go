package core

import (
	"fmt"

	"bonanza.build/pkg/storage/object"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Message is a piece of data, typically a view of a message or a
// message under construction, that has zero or more outgoing references
// associated with it.
type Message[TMessage any, TReference any] struct {
	Message            TMessage
	OutgoingReferences object.OutgoingReferences[TReference]
}

// NewMessage is a helper function for creating instances of Message.
func NewMessage[TMessage, TReference any](
	m TMessage,
	outgoingReferences object.OutgoingReferences[TReference],
) Message[TMessage, TReference] {
	return Message[TMessage, TReference]{
		Message:            m,
		OutgoingReferences: outgoingReferences,
	}
}

// NewRawMessage creates a Message whose contents correspond to the
// payload of an object in storage. Typically additional processing
// needs to be performed to consume this data, such as decoding and
// parsing.
func NewRawMessage(contents *object.Contents) Message[[]byte, object.LocalReference] {
	return Message[[]byte, object.LocalReference]{
		Message:            contents.GetPayload(),
		OutgoingReferences: contents,
	}
}

// NewSimpleMessage is a helper function for creating instances of
// Message for messages that don't contain any references.
func NewSimpleMessage[TReference, TMessage any](m TMessage) Message[TMessage, TReference] {
	return Message[TMessage, TReference]{
		Message:            m,
		OutgoingReferences: object.OutgoingReferences[TReference](object.OutgoingReferencesList[TReference]{}),
	}
}

// Nested is a helper function for creating instances of Message that
// refer to a message that was embedded into another one.
func Nested[TMessage1, TMessage2, TReference any](parent Message[TMessage1, TReference], child TMessage2) Message[TMessage2, TReference] {
	return Message[TMessage2, TReference]{
		Message:            child,
		OutgoingReferences: parent.OutgoingReferences,
	}
}

// IsSet returns true if the instance of Message is initialized.
func (m Message[TMessage, TReference]) IsSet() bool {
	return m.OutgoingReferences != nil
}

// Clear the Message, releasing the data and outgoing references that
// are associated with it.
func (m *Message[TMessage, TReference]) Clear() {
	*m = Message[TMessage, TReference]{}
}

func flattenReferenceIndices[TReference any](indices []int, outer object.OutgoingReferences[TReference]) (object.OutgoingReferences[TReference], error) {
	// Messages without outgoing references can be fully detached
	// from their parent.
	if len(indices) == 0 {
		return object.OutgoingReferencesList[TReference]{}, nil
	}

	// Require that indices are provided in sorted order, so that
	// each set of references has exactly one encoding. As the
	// indices are links, protorecord.Parse() has already checked
	// that they are in bounds.
	for i := 1; i < len(indices); i++ {
		if indices[i-1] >= indices[i] {
			return object.OutgoingReferencesList[TReference]{}, status.Errorf(codes.InvalidArgument, "References at indices %d and %d are not properly sorted", i-1, i)
		}
	}
	if degree := outer.GetDegree(); indices[len(indices)-1] >= degree {
		panic(fmt.Sprintf("reference set contains index %d, while the message only has %d outgoing references", indices[len(indices)-1], degree))
	}

	// Instead of eagerly remapping all references, return a
	// decorator that only remaps references when requested.
	return &remappingOutgoingReferences[TReference]{
		indices: indices,
		outer:   outer,
	}, nil
}

// remappingOutgoingReferences is a wrapper for OutgoingReferences that
// limits access to references contained in a list of references.
type remappingOutgoingReferences[TReference any] struct {
	indices []int
	outer   object.OutgoingReferences[TReference]
}

func (or *remappingOutgoingReferences[TReference]) GetDegree() int {
	return len(or.indices)
}

func (or *remappingOutgoingReferences[TReference]) GetOutgoingReference(index int) TReference {
	return or.outer.GetOutgoingReference(or.indices[index])
}

func (or *remappingOutgoingReferences[TReference]) DetachOutgoingReferences() object.OutgoingReferences[TReference] {
	list := make(object.OutgoingReferencesList[TReference], 0, len(or.indices))
	for _, index := range or.indices {
		list = append(list, or.outer.GetOutgoingReference(int(index)))
	}
	return list
}
