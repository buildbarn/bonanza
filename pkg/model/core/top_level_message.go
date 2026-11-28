package core

import (
	"encoding"
	"math/bits"
	"sync/atomic"

	"bonanza.build/pkg/encoding/protorecord/reflection"
	"bonanza.build/pkg/encoding/varint"
	model_format "bonanza.build/pkg/model/format"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_format_pb "bonanza.build/pkg/proto/model/format"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TopLevelMessage is identical to Message, except that it may only
// refer to a message for which all embedded references are
// consecutively numbered, and the outgoing references list contains no
// references in addition to the ones embedded in the message.
//
// As top-level messages are considered being canonical, this type
// provides some additional methods for generating keys and performing
// comparisons.
type TopLevelMessage[TMessage any, TReference any] struct {
	Message            TMessage
	OutgoingReferences object.OutgoingReferences[TReference]
}

// NewTopLevelMessage creates a TopLevelMessage that corresponds to an
// already existing Protobuf message.
func NewTopLevelMessage[TMessage, TReference any](
	m TMessage,
	outgoingReferences object.OutgoingReferences[TReference],
) TopLevelMessage[TMessage, TReference] {
	return TopLevelMessage[TMessage, TReference]{
		Message:            m,
		OutgoingReferences: outgoingReferences,
	}
}

// NewSimpleTopLevelMessage creates a TopLevelMessage that has no
// outgoing references.
func NewSimpleTopLevelMessage[TReference, TMessage any](m TMessage) TopLevelMessage[TMessage, TReference] {
	return TopLevelMessage[TMessage, TReference]{
		Message:            m,
		OutgoingReferences: object.OutgoingReferences[TReference](object.OutgoingReferencesList[TReference]{}),
	}
}

// ToMarshaler converts a TopLevelMessage to one that is marshalable,
// using a given marshaler.
func (m TopLevelMessage[TMessage, TReference]) ToMarshaler(marshaler model_format.Marshaler[TMessage]) TopLevelMessage[encoding.BinaryMarshaler, TReference] {
	return NewTopLevelMessage(marshaler.NewMarshaler(m.Message), m.OutgoingReferences)
}

// MarshalTopLevelBinary marshals the contents of a TopLevelMessage,
// while leaving its outgoing references intact. The resulting payload
// can be stored in a model_core_pb.Opaque by calling
// WrapTopLevelOpaque().
func MarshalTopLevelBinary[TMessage encoding.BinaryMarshaler, TReference any](m TopLevelMessage[TMessage, TReference]) (TopLevelMessage[[]byte, TReference], error) {
	data, err := m.Message.MarshalBinary()
	if err != nil {
		return TopLevelMessage[[]byte, TReference]{}, err
	}
	return NewTopLevelMessage(data, m.OutgoingReferences), nil
}

// IsSet returns true if the instance of TopLevelMessage is
// initialized.
func (m TopLevelMessage[TMessage, TReference]) IsSet() bool {
	return m.OutgoingReferences != nil
}

// Decay a top-level message to a plain message.
func (m TopLevelMessage[TMessage, TReference]) Decay() Message[TMessage, TReference] {
	return NewMessage(m.Message, m.OutgoingReferences)
}

// MarshalTopLevelMessage converts the contents of a top-level message
// to a byte sequence. This byte sequence can be used to sort messages
// along a total order, or to act as a map key.
func MarshalTopLevelMessage[TMessage interface{ Raw() []byte }, TReference object.BasicReference](m TopLevelMessage[TMessage, TReference]) []byte {
	degree := m.OutgoingReferences.GetDegree()
	key := varint.AppendForward(nil, degree)
	for i := 0; i < degree; i++ {
		key = append(key, m.OutgoingReferences.GetOutgoingReference(i).GetRawReference()...)
	}
	return append(key, m.Message.Raw()...)
}

// UnmarshalTopLevelMessage performs the inverse of
// MarshalTopLevelMessage. It can be used to convert a byte sequence to
// a view of a top-level message.
func UnmarshalTopLevelMessage[TMessage any](referenceFormat object.ReferenceFormat, data []byte, unmarshaler model_format.Unmarshaler[TMessage]) (TopLevelMessage[TMessage, object.LocalReference], error) {
	// Extract the leading number of outgoing references.
	degree, n := varint.ConsumeForward[uint](data)
	if n < 0 {
		return TopLevelMessage[TMessage, object.LocalReference]{}, status.Error(codes.InvalidArgument, "Failed to extract degree")
	}
	data = data[n:]

	referenceSizeBytes := referenceFormat.GetReferenceSizeBytes()
	if maximumDegree := uint(len(data) / referenceSizeBytes); degree > maximumDegree {
		return TopLevelMessage[TMessage, object.LocalReference]{}, status.Errorf(codes.InvalidArgument, "Message has degree %d, while %d bytes is sufficient to only fit %d outgoing references", degree, len(data), maximumDegree)
	}

	// Convert the outgoing references to their native representation.
	outgoingReferences := make(object.OutgoingReferencesList[object.LocalReference], 0, degree)
	for i := 0; i < int(degree); i++ {
		localReference, err := referenceFormat.NewLocalReference(data[i*referenceSizeBytes:][:referenceSizeBytes])
		if err != nil {
			return TopLevelMessage[TMessage, object.LocalReference]{}, util.StatusWrapf(err, "Invalid outgoing reference at index %d", i)
		}
		outgoingReferences = append(outgoingReferences, localReference)
	}

	m, err := unmarshaler.Unmarshal(data[int(degree)*referenceSizeBytes:], int(degree))
	if err != nil {
		return TopLevelMessage[TMessage, object.LocalReference]{}, err
	}
	return NewTopLevelMessage(m, outgoingReferences), nil
}

// UnmarshalTopLevelAny extracts the message contained in a
// model_core_pb.TopLevelAny, and ensures that any references contained
// within are accessible. The payload must consist of a single message,
// whose type is contained in the provided registry.
func UnmarshalTopLevelAny[TReference any](registry *reflection.Registry, m TopLevelMessage[model_core_pb.TopLevelAnyView, TReference]) (TopLevelMessage[reflection.DynamicMessage, TReference], error) {
	format := m.Message.GetFormat()
	if format.WhichFormat() != model_format_pb.Format_ProtoTypeName_case {
		return TopLevelMessage[reflection.DynamicMessage, TReference]{}, status.Error(codes.InvalidArgument, "Format does not describe a single message")
	}
	unmarshaler, err := model_format.NewDynamicFromName(registry, format.GetProtoTypeName())
	if err != nil {
		return TopLevelMessage[reflection.DynamicMessage, TReference]{}, err
	}
	message, err := unmarshaler.Unmarshal(m.Message.GetValue(), m.OutgoingReferences.GetDegree())
	if err != nil {
		return TopLevelMessage[reflection.DynamicMessage, TReference]{}, err
	}
	return NewTopLevelMessage(message, m.OutgoingReferences), nil
}

var identityReferenceSetIndices atomic.Pointer[[]uint32]

func init() {
	var emptyIndices []uint32
	identityReferenceSetIndices.Store(&emptyIndices)
}

// getIdentityReferenceSetIndices returns a list of zero-based indices
// [0, 1, ..., degree-1] that can be used to construct a ReferenceSet
// that contains all outgoing references of a top-level message.
func getIdentityReferenceSetIndices(degree int) []uint32 {
	indices := *identityReferenceSetIndices.Load()
	if len(indices) < degree {
		newLength := uint32(1 << bits.Len(uint(degree)))
		indices = make([]uint32, 0, newLength)
		for i := uint32(0); i < newLength; i++ {
			indices = append(indices, i)
		}
		identityReferenceSetIndices.Store(&indices)
	}
	return indices[:degree]
}

// ComputeTopLevelMessageReference computes the local reference of an
// object whose contents are equal to that of a provided top-level
// message after it has been referenced, without any encoding applied.
//
// This function should typically only be used to compute tag key
// hashes, as it only produces references of fictive objects. In
// practice you almost always want to encode objects prior to storing
// them in an object.
func ComputeTopLevelMessageReference[TMessage interface{ Raw() []byte }, TReference object.BasicReference](
	m TopLevelMessage[TMessage, TReference],
	referenceFormat object.ReferenceFormat,
) (object.LocalReference, error) {
	return object.NewLocalReferenceFromData(referenceFormat, m.OutgoingReferences, m.Message.Raw())
}
