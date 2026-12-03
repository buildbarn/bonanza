package core

import (
	"bytes"

	"bonanza.build/pkg/encoding/protorecord"
	model_format "bonanza.build/pkg/model/format"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GetIndexFromReference extracts the zero-based index contained in
// a Reference message, so that it can, for example, be provided to
// OutgoingReferences.GetOutgoingReference(). An error is only returned
// if the Reference message is not set.
//
// The index is in bounds, as messages are checked against their
// outgoing references when they are unmarshaled (see
// model_format.Unmarshaler).
func GetIndexFromReference(reference model_core_pb.ReferenceView) (int, error) {
	if !reference.IsSet() {
		return -1, status.Error(codes.InvalidArgument, "No reference message provided")
	}
	return int(reference.GetIndex()), nil
}

// FlattenReference returns the actual reference that is associated
// with a given Reference message.
func FlattenReference[TReference any](m Message[model_core_pb.ReferenceView, TReference]) (TReference, error) {
	index, err := GetIndexFromReference(m.Message)
	if err != nil {
		var badReference TReference
		return badReference, err
	}
	return m.OutgoingReferences.GetOutgoingReference(index), nil
}

// FlattenDecodableReference returns the actual reference that is
// associated with a given DecodableReference message, and attaches
// decoding parameters to it.
func FlattenDecodableReference[TReference any](m Message[model_core_pb.DecodableReferenceView, TReference]) (Decodable[TReference], error) {
	var badReference Decodable[TReference]
	if !m.Message.IsSet() {
		return badReference, status.Error(codes.InvalidArgument, "No decodable reference message provided")
	}
	reference, err := FlattenReference(Nested(m, m.Message.GetReference()))
	if err != nil {
		return badReference, err
	}
	return NewDecodable[TReference](reference, m.Message.GetDecodingParameters())
}

// ViewsEqual returns true if two messages backed by views contain the
// same data. As the messages may belong to different objects, indices
// of references are not compared directly. Instead, the references to
// which they resolve are compared.
//
// This function compares the messages in marshaled form. Messages that
// are semantically equivalent, but marshaled differently are therefore
// considered to be different.
func ViewsEqual[
	TView ReferenceSlotsAppender,
	TReference1, TReference2 object.BasicReference,
](m1 Message[TView, TReference1], m2 Message[TView, TReference2]) bool {
	raw1, raw2 := m1.Message.Raw(), m2.Message.Raw()
	if len(raw1) != len(raw2) {
		return false
	}
	slots1 := m1.Message.AppendLinkSlots(nil, 0)
	slots2 := m2.Message.AppendLinkSlots(nil, 0)
	if len(slots1) != len(slots2) {
		return false
	}
	offset := 0
	for i, slot1 := range slots1 {
		slot2 := slots2[i]
		if slot1.Offset != slot2.Offset ||
			!bytes.Equal(raw1[offset:slot1.Offset], raw2[offset:slot2.Offset]) ||
			m1.OutgoingReferences.GetOutgoingReference(int(slot1.Index)).GetLocalReference() != m2.OutgoingReferences.GetOutgoingReference(int(slot2.Index)).GetLocalReference() {
			return false
		}
		offset = slot1.Offset + 4
	}
	return bytes.Equal(raw1[offset:], raw2[offset:])
}

// ViewsEqualList is identical to ViewsEqual(), except that it compares
// lists of messages.
func ViewsEqualList[
	TView protorecord.RepeatedMessageElement[TView],
	TReference1, TReference2 object.BasicReference,
](m1 Message[protorecord.RepeatedMessage[TView], TReference1], m2 Message[protorecord.RepeatedMessage[TView], TReference2]) bool {
	if m1.Message.Len() != m2.Message.Len() {
		return false
	}
	for i := range m1.Message.All() {
		if !ViewsEqual(Nested(m1, m1.Message.At(i)), Nested(m2, m2.Message.At(i))) {
			return false
		}
	}
	return true
}

// FlattenReferenceSet returns the outgoing references selected by a reference set view.
func FlattenReferenceSet[TReference any](m Message[model_core_pb.ReferenceSetView, TReference]) (object.OutgoingReferences[TReference], error) {
	if !m.Message.IsSet() {
		return nil, status.Error(codes.InvalidArgument, "No reference set message provided")
	}
	return flattenReferenceIndices(m.Message.GetIndices(), m.OutgoingReferences)
}

// FlattenAny extracts the payload of a model_core_pb.Any message,
// returning it as a model_core_pb.TopLevelAny whose outgoing references
// are the ones selected by the Any's reference set.
func FlattenAny[TReference any](m Message[model_core_pb.AnyView, TReference]) (TopLevelMessage[model_core_pb.TopLevelAnyView, TReference], error) {
	value := m.Message.GetValue()
	if !value.IsSet() {
		return TopLevelMessage[model_core_pb.TopLevelAnyView, TReference]{}, status.Error(codes.InvalidArgument, "Any does not have a value")
	}
	referenceSet := m.Message.GetReferences()
	if !referenceSet.IsSet() {
		return TopLevelMessage[model_core_pb.TopLevelAnyView, TReference]{}, status.Error(codes.InvalidArgument, "Any does not have references")
	}
	references, err := FlattenReferenceSet(Nested(m, referenceSet))
	if err != nil {
		return TopLevelMessage[model_core_pb.TopLevelAnyView, TReference]{}, err
	}
	return NewTopLevelMessage(value, references), nil
}

// FlattenOpaque returns the enclosed bytes and their own outgoing references.
func FlattenOpaque[TReference any](m Message[model_core_pb.OpaqueView, TReference]) (TopLevelMessage[[]byte, TReference], error) {
	references, err := FlattenReferenceSet(Nested(m, m.Message.GetReferences()))
	if err != nil {
		return TopLevelMessage[[]byte, TReference]{}, err
	}
	return NewTopLevelMessage(m.Message.GetValue(), references), nil
}

// UnmarshalOpaque decodes the payload of an opaque view with its own outgoing references.
func UnmarshalOpaque[TMessage, TReference any](m Message[model_core_pb.OpaqueView, TReference], unmarshaler model_format.Unmarshaler[TMessage]) (TopLevelMessage[TMessage, TReference], error) {
	flattened, err := FlattenOpaque(m)
	if err != nil {
		return TopLevelMessage[TMessage, TReference]{}, err
	}
	message, err := unmarshaler.Unmarshal(flattened.Message, flattened.OutgoingReferences.GetDegree())
	if err != nil {
		return TopLevelMessage[TMessage, TReference]{}, err
	}
	return NewTopLevelMessage(message, flattened.OutgoingReferences), nil
}
