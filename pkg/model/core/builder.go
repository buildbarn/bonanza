package core

import (
	"bonanza.build/pkg/encoding/protorecord"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

// EmbedView prepares a message that is backed by a view for being
// copied into a message under construction, without unmarshaling it.
// References contained in the message are registered with the provided
// ReferencePatcher, so that the indices stored in the copied
// message are rewritten to refer to the outgoing references of the
// message under construction. For each distinct reference, a callback
// is invoked to create metadata to associate with it.
func EmbedView[
	TView protorecord.Embeddable,
	TMetadata ReferenceMetadata,
	TReference object.BasicReference,
](
	patcher *ReferencePatcher[TMetadata],
	view Message[TView, TReference],
	createMetadata ReferenceMetadataCreator[TMetadata],
) protorecord.Built[TView] {
	var newReferences map[int]*patchedReference
	return protorecord.NewEmbedded(view.Message, func(oldIndex int) *int {
		if newReferences == nil {
			newReferences = map[int]*patchedReference{}
		} else if newReference, ok := newReferences[oldIndex]; ok {
			return &newReference.link
		}
		newReference := newPatchedReference()
		patcher.addPatchedReference(newReference, MetadataEntry[TMetadata]{
			LocalReference: view.OutgoingReferences.GetOutgoingReference(oldIndex).GetLocalReference(),
			Metadata:       createMetadata(oldIndex),
		})
		newReferences[oldIndex] = newReference
		return &newReference.link
	})
}

// Patch prepares a message that is backed by a view for being
// copied into a message under construction. References contained in
// the message are captured using the provided ExistingObjectCapturer.
func Patch[
	TView protorecord.Embeddable,
	TMetadata ReferenceMetadata,
	TReference object.BasicReference,
](
	capturer ExistingObjectCapturer[TReference, TMetadata],
	m Message[TView, TReference],
) PatchedMessage[protorecord.Built[TView], TMetadata] {
	patcher := NewReferencePatcher[TMetadata]()
	return NewPatchedMessage(
		EmbedView(patcher, m, NewExistingObjectMetadataCreator(m.OutgoingReferences, capturer)),
		patcher,
	)
}

// addTopLevelReferences maps a payload's reference table into the surrounding
// object's table. The payload can keep its original reference indices.
func addTopLevelReferences[TReference object.BasicReference, TMetadata ReferenceMetadata](
	patcher *ReferencePatcher[TMetadata],
	capturer ExistingObjectCapturer[TReference, TMetadata],
	references object.OutgoingReferences[TReference],
) protorecord.Built[protorecord.RepeatedLink[model_core_pb.Reference]] {
	degree := references.GetDegree()
	elements := make([]*model_core_pb.Reference, 0, degree)
	for index := range degree {
		elements = append(elements, patcher.AddReference(CaptureExistingObject(capturer, references.GetOutgoingReference(index))))
	}
	return protorecord.BuildRepeatedLink(elements...)
}

// EmbedTopLevelAny embeds a key or other typed payload without decoding it.
func EmbedTopLevelAny[TReference object.BasicReference, TMetadata ReferenceMetadata](
	patcher *ReferencePatcher[TMetadata],
	capturer ExistingObjectCapturer[TReference, TMetadata],
	message TopLevelMessage[model_core_pb.TopLevelAnyView, TReference],
) *model_core_pb.AnyBuilder {
	return (&model_core_pb.AnyBuilder{}).
		SetValue(protorecord.NewEmbedded(message.Message, func(oldIndex int) *int { return &oldIndex })).
		SetReferences(addTopLevelReferences(patcher, capturer, message.OutgoingReferences))
}

// EmbedTopLevelOpaque embeds an already-encoded payload and remaps its
// reference table. If the payload is not set, nil is returned, causing
// the field it is assigned to to be left unset. This permits
// distinguishing it from a payload that is empty.
func EmbedTopLevelOpaque[TReference object.BasicReference, TMetadata ReferenceMetadata](
	patcher *ReferencePatcher[TMetadata],
	capturer ExistingObjectCapturer[TReference, TMetadata],
	message TopLevelMessage[[]byte, TReference],
) *model_core_pb.OpaqueBuilder {
	if !message.IsSet() {
		return nil
	}
	return (&model_core_pb.OpaqueBuilder{}).
		SetValue(message.Message).
		SetReferences(addTopLevelReferences(patcher, capturer, message.OutgoingReferences))
}

// WrapTopLevelOpaque wraps an encoded payload with its original
// reference table. If the payload is not set, the resulting message
// is not set either.
func WrapTopLevelOpaque[TReference any](message TopLevelMessage[[]byte, TReference]) TopLevelMessage[*model_core_pb.OpaqueBuilder, TReference] {
	if !message.IsSet() {
		return TopLevelMessage[*model_core_pb.OpaqueBuilder, TReference]{}
	}
	return NewTopLevelMessage(
		(&model_core_pb.OpaqueBuilder{}).
			SetValue(message.Message).
			SetReferences(buildIdentityReferences(message.OutgoingReferences.GetDegree())),
		message.OutgoingReferences,
	)
}

// MarshalOpaque encodes a payload and creates a builder for its envelope.
func MarshalOpaque[TMetadata ReferenceMetadata](message PatchedMessage[protorecord.Built[protorecord.Message], TMetadata]) PatchedMessage[*model_core_pb.OpaqueBuilder, TMetadata] {
	topLevel, metadata := SortAndSetPayloadReferences(message)
	references, patcher := newReferencesPatcher(topLevel.OutgoingReferences, metadata, message.Patcher.height)
	return NewPatchedMessage(
		(&model_core_pb.OpaqueBuilder{}).SetValue(topLevel.Message).SetReferences(references),
		patcher,
	)
}

// PackAny marshals a message under construction and wraps it in a
// model_core_pb.TopLevelAny, given the full name of its message type.
// This must only be called after the indices of references contained
// in the message have been set.
func PackAny(messageType protorecord.Built[messagetype_pb.TypeView], builder protorecord.PayloadBuilder) model_core_pb.TopLevelAnyView {
	return protorecord.ToView(NewTopLevelAny(messageType, builder))
}

// NewTopLevelAny wraps a message under construction in a TopLevelAny,
// given the full name of its message type. The message is only
// marshaled when the TopLevelAny is marshaled, meaning that indices of
// references contained in the message may still be set afterwards
// (e.g., by Unpatch()).
func NewTopLevelAny(messageType protorecord.Built[messagetype_pb.TypeView], builder protorecord.PayloadBuilder) protorecord.Built[model_core_pb.TopLevelAnyView] {
	return (&model_core_pb.TopLevelAnyBuilder{}).
		SetType(messageType).
		SetValue(protorecord.BuildPayload[[]byte](builder)).
		Build()
}

// MustBuildView marshals a message that is constructed using a builder,
// and returns a view of it. As the message is constructed by this
// process, parsing it is not expected to fail. This function is
// intended to be used by tests. Messages may contain arbitrary
// indices, as the outgoing references are provided separately.
func MustBuildView[TView protorecord.ParsableView[TView]](b protorecord.PayloadBuilder) TView {
	v, err := protorecord.Parse[TView](util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](b))), protorecord.UnknownLinkTableSize)
	if err != nil {
		panic(err)
	}
	return v
}

// MustBuildRepeatedMessage marshals a list of messages that are
// constructed using builders, and returns a list of views of them. Each
// message is validated. This function is typically used by tests.
func MustBuildRepeatedMessage[TView messagetype_pb.TemplateArgument[TView], TBuilder protorecord.PayloadBuilder](builders ...TBuilder) protorecord.RepeatedMessage[TView] {
	elements := make([]protorecord.Built[TView], 0, len(builders))
	for _, b := range builders {
		elements = append(elements, protorecord.BuildPayload[TView](b))
	}
	list := protorecord.ToView((&list_pb.ListBuilder[TView]{}).SetElements(protorecord.BuildRepeatedMessage(elements...)).Build()).GetElements()
	for element := range list.Values() {
		if _, err := protorecord.Parse[TView](element.Raw(), protorecord.UnknownLinkTableSize); err != nil {
			panic(err)
		}
	}
	return list
}
