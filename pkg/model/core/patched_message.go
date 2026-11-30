package core

import (
	"bytes"
	"encoding"
	"math"
	"slices"

	"bonanza.build/pkg/encoding/protorecord"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_format "bonanza.build/pkg/model/format"
	"bonanza.build/pkg/storage/object"
)

// PatchedMessage is a tuple for storing a Protobuf message that
// contains model_core_pb.Reference messages, and the associated
// ReferenceMessagePatcher that can be used to assign indices to these
// references.
type PatchedMessage[TMessage any, TMetadata ReferenceMetadata] struct {
	Message TMessage
	Patcher *ReferenceMessagePatcher[TMetadata]
}

// NewPatchedMessage creates a PatchedMessage, given an existing Protobuf
// message and reference message patcher.
func NewPatchedMessage[TMessage any, TMetadata ReferenceMetadata](
	message TMessage,
	patcher *ReferenceMessagePatcher[TMetadata],
) PatchedMessage[TMessage, TMetadata] {
	return PatchedMessage[TMessage, TMetadata]{
		Message: message,
		Patcher: patcher,
	}
}

// NewSimplePatchedMessage is a helper function for creating instances
// of PatchedMessage for messages that don't contain any references.
func NewSimplePatchedMessage[TMetadata ReferenceMetadata, TMessage any](v TMessage) PatchedMessage[TMessage, TMetadata] {
	return NewPatchedMessage(v, NewReferenceMessagePatcher[TMetadata]())
}

// BuildPatched calls Build() on the message builder contained in a
// PatchedMessage. This freezes the builder, so that it can no longer be
// modified after it has been provided to functions like Unpatch().
func BuildPatched[
	TView any,
	TBuilder interface {
		Build() protorecord.Built[TView]
	},
	TMetadata ReferenceMetadata,
](m PatchedMessage[TBuilder, TMetadata]) PatchedMessage[protorecord.Built[TView], TMetadata] {
	return NewPatchedMessage(m.Message.Build(), m.Patcher)
}

// BuildPatchedMessage is a convenience function for constructing
// PatchedMessage that has a newly created ReferenceMessagePatcher
// attached to it. A callback is invoked for creating a message that is
// managed by the ReferenceMessagePatcher. If the callback returns an
// error, any intermediate metadata is discarded.
func BuildPatchedMessage[TMessage any, TMetadata ReferenceMetadata](
	builder func(*ReferenceMessagePatcher[TMetadata]) (TMessage, error),
) (PatchedMessage[TMessage, TMetadata], error) {
	patcher := NewReferenceMessagePatcher[TMetadata]()
	m, err := builder(patcher)
	if err != nil {
		patcher.Discard()
		return PatchedMessage[TMessage, TMetadata]{}, err
	}
	return NewPatchedMessage(m, patcher), nil
}

// MustBuildPatchedMessage is equivalent to BuildPatchedMessage, except
// that the callback that is invoked may not fail.
func MustBuildPatchedMessage[TMessage any, TMetadata ReferenceMetadata](
	builder func(*ReferenceMessagePatcher[TMetadata]) TMessage,
) PatchedMessage[TMessage, TMetadata] {
	patcher := NewReferenceMessagePatcher[TMetadata]()
	return NewPatchedMessage(builder(patcher), patcher)
}

// IsSet returns true if the PatchedMessage is assigned to a message
// and its associated reference message patcher.
func (m PatchedMessage[T, TMetadata]) IsSet() bool {
	return m.Patcher != nil
}

// Clear the instance of PatchedMessage, disassociating it from its
// message and reference message patcher. The reference message patcher
// is not discarded, meaning that any resources owned by reference
// metadata is not released.
func (m *PatchedMessage[T, TMetadata]) Clear() {
	*m = PatchedMessage[T, TMetadata]{}
}

// Discard the reference message patcher, releasing any resources owned
// by reference metadata.
func (m *PatchedMessage[T, TMetadata]) Discard() {
	if m.Patcher != nil {
		m.Patcher.Discard()
	}
	m.Clear()
}

// Move the message out of the PatchedMessage by copying it and clearing
// the original instance.
func (m *PatchedMessage[T, TMetadata]) Move() PatchedMessage[T, TMetadata] {
	defer m.Clear()
	return *m
}

// Merge the references contained in the patched message into a provided
// patcher, and return the message that is now owned by the provided
// patcher.
func (m PatchedMessage[T, TMetadata]) Merge(patcher *ReferenceMessagePatcher[TMetadata]) T {
	patcher.Merge(m.Patcher)
	return m.Message
}

// SortAndSetReferences assigns indices to the outgoing references
// contained in a message, and returns a view of the message, together
// with the metadata of the outgoing references. It is similar to
// Unpatch(), except that the outgoing references are returned in the
// form of local references.
func SortAndSetReferences[TView protorecord.ViewConstructor[TView], TMetadata ReferenceMetadata](m PatchedMessage[protorecord.Built[TView], TMetadata]) (TopLevelMessage[TView, object.LocalReference], []TMetadata) {
	references, metadata := m.Patcher.SortAndSetReferences()
	return NewTopLevelMessage(protorecord.ToView(m.Message), references), metadata
}

// SortAndSetPayloadReferences is identical to SortAndSetReferences(),
// except that it can be applied to payloads whose type is not known
// statically. The payload is returned in marshaled form.
func SortAndSetPayloadReferences[TMetadata ReferenceMetadata](m PatchedMessage[protorecord.BuiltPayload, TMetadata]) (TopLevelMessage[[]byte, object.LocalReference], []TMetadata) {
	references, metadata := m.Patcher.SortAndSetReferences()
	return NewTopLevelMessage(protorecord.Marshal(m.Message), references), metadata
}

// PatchedMessagesEqual returns true if two patched messages contain the
// same data.
//
// The indices of references contained in both messages are assigned
// before comparing the messages in marshaled form.
func PatchedMessagesEqual[
	TMessage protorecord.MessageBuilder,
	TMetadata1, TMetadata2 ReferenceMetadata,
](m1 PatchedMessage[TMessage, TMetadata1], m2 PatchedMessage[TMessage, TMetadata2]) bool {
	references1, _ := m1.Patcher.SortAndSetReferences()
	references2, _ := m2.Patcher.SortAndSetReferences()
	return slices.Equal(references1, references2) &&
		bytes.Equal(protorecord.Marshal(m1.Message), protorecord.Marshal(m2.Message))
}

// marshalIntoObjectBuffer marshals a message into a newly allocated
// buffer, preceded by space for the outgoing references of the object.
// The buffer has enough capacity to encode the message in place,
// meaning that a single buffer is used for the entire object.
//
// Messages that are built using protorecord are appended to the buffer
// directly. Other messages are marshaled into a separate buffer first.
func marshalIntoObjectBuffer(m encoding.BinaryMarshaler, referencesSizeBytes int, encoder model_encoding.BinaryEncoder) ([]byte, error) {
	newBuffer := func(sizeBytes int) []byte {
		return make([]byte, referencesSizeBytes, referencesSizeBytes+max(sizeBytes, encoder.GetEncodingCapacityBytes(sizeBytes)))
	}
	if builder, ok := m.(protorecord.MessageBuilder); ok {
		built := protorecord.BuildPayload(builder)
		return built.AppendTo(newBuffer(built.SizeBytes())), nil
	}
	data, err := m.MarshalBinary()
	if err != nil {
		return nil, err
	}
	return append(newBuffer(len(data)), data...), nil
}

// MarshalAndEncodeDeterministic marshals a patched message, encodes it
// deterministically, and converts it to an object that can be written
// to storage.
func MarshalAndEncodeDeterministic[TMetadata ReferenceMetadata](
	m PatchedMessage[encoding.BinaryMarshaler, TMetadata],
	referenceFormat object.ReferenceFormat,
	encoder model_encoding.DeterministicBinaryEncoder,
) (Decodable[CreatedObject[TMetadata]], error) {
	references, metadata := m.Patcher.SortAndSetReferences()
	referencesSizeBytes := len(references) * referenceFormat.GetReferenceSizeBytes()
	buf, err := marshalIntoObjectBuffer(m.Message, referencesSizeBytes, encoder)
	if err != nil {
		m.Discard()
		return Decodable[CreatedObject[TMetadata]]{}, err
	}
	encodedData, decodingParameters, err := encoder.EncodeBinary(buf, referencesSizeBytes)
	if err != nil {
		m.Discard()
		return Decodable[CreatedObject[TMetadata]]{}, err
	}
	contents, err := referenceFormat.NewContents(references, encodedData)
	if err != nil {
		m.Discard()
		return Decodable[CreatedObject[TMetadata]]{}, err
	}
	return NewDecodable(
		CreatedObject[TMetadata]{
			Contents: contents,
			Metadata: metadata,
		},
		decodingParameters,
	)
}

// MarshalAndEncodeKeyed marshals a patched message, encodes it with
// explicitly provided decoding parameters, and converts it to an object
// that can be written to storage.
func MarshalAndEncodeKeyed[TMetadata ReferenceMetadata](
	m PatchedMessage[encoding.BinaryMarshaler, TMetadata],
	referenceFormat object.ReferenceFormat,
	encoder model_encoding.KeyedBinaryEncoder,
	decodingParameters []byte,
) (CreatedObject[TMetadata], error) {
	references, metadata := m.Patcher.SortAndSetReferences()
	referencesSizeBytes := len(references) * referenceFormat.GetReferenceSizeBytes()
	buf, err := marshalIntoObjectBuffer(m.Message, referencesSizeBytes, encoder)
	if err != nil {
		m.Discard()
		return CreatedObject[TMetadata]{}, err
	}
	encodedData, err := encoder.EncodeBinary(buf, referencesSizeBytes, decodingParameters)
	if err != nil {
		m.Discard()
		return CreatedObject[TMetadata]{}, err
	}
	contents, err := referenceFormat.NewContents(references, encodedData)
	if err != nil {
		m.Discard()
		return CreatedObject[TMetadata]{}, err
	}
	return CreatedObject[TMetadata]{
		Contents: contents,
		Metadata: metadata,
	}, nil
}

func newReferenceSetIndicesPatcher[TMetadata ReferenceMetadata](
	outgoingReferences object.OutgoingReferences[object.LocalReference],
	metadata []TMetadata,
	height int,
) ([]uint32, *ReferenceMessagePatcher[TMetadata]) {
	// Construct a table for remapping references contained in the
	// message to indices on the other message.
	degree := outgoingReferences.GetDegree()
	indices := make([]uint32, 0, degree)
	for i := 0; i < degree; i++ {
		indices = append(indices, math.MaxUint32)
	}

	// Create a new reference message patcher that contains the same
	// references and metadata as the original message, but instead
	// managing the table used for remapping.
	patcher := &ReferenceMessagePatcher[TMetadata]{
		messagesByReference: make(map[object.LocalReference]referenceMessages[TMetadata], degree),
		height:              height,
	}
	for i := 0; i < degree; i++ {
		patcher.messagesByReference[outgoingReferences.GetOutgoingReference(i)] = referenceMessages[TMetadata]{
			metadata: metadata[i],
			indices:  []*uint32{&indices[i]},
		}
	}
	return indices, patcher
}

// ToMarshaler converts a PatchedMessage to one that is marshalable,
// using a given marshaler.
func (m PatchedMessage[TMessage, TMetadata]) ToMarshaler(marshaler model_format.Marshaler[TMessage]) PatchedMessage[encoding.BinaryMarshaler, TMetadata] {
	return NewPatchedMessage(marshaler.NewMarshaler(m.Message), m.Patcher)
}

// FlattenPatchedSingletonList converts a PatchedMessage containing a
// single element list to a PatchedMessage containing just that single
// element.
//
// A dedicated function for this is provided, as this is one of the few
// cases in which obtaining a PatchedMessage for a nested message value
// is safe. In the general case it is not, as it would cause the
// resulting PatchedMessage to contain unused reference metadata.
func FlattenPatchedSingletonList[TMessage any, TMetadata ReferenceMetadata](m PatchedMessage[[]TMessage, TMetadata]) PatchedMessage[TMessage, TMetadata] {
	if len(m.Message) != 1 {
		panic("list does not consist of a single element")
	}
	return NewPatchedMessage(m.Message[0], m.Patcher)
}
