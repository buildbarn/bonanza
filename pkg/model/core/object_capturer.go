package core

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	"bonanza.build/pkg/storage/dag"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

// CreatedObjectCapturer can be used as a factory type for reference
// metadata. Given the contents of an object and the metadata of all of
// its children, it may yield new metadata.
//
// Ownership of the metadata of the children is transferred to the
// capturer, even if capturing fails. Implementations that don't retain
// the metadata, or that fail, should discard it (e.g., by calling
// CreatedObject.Discard()). Implementations that forward the object to
// another capturer transfer ownership to that capturer.
type CreatedObjectCapturer[TMetadata ReferenceMetadata] interface {
	CaptureCreatedObject(ctx context.Context, createdObject CreatedObject[TMetadata]) (TMetadata, error)
}

// CreatedObjectCapturerFunc has the same signature as
// CreatedObjectCapturer.CaptureCreatedObject(). It is provided to allow
// a single type to provide multiple capturing functions, and to pass
// each of these methods to a function taking a CreatedObjectCapturer.
type CreatedObjectCapturerFunc[TMetadata ReferenceMetadata] func(ctx context.Context, createdObject CreatedObject[TMetadata]) (TMetadata, error)

// CaptureCreatedObject forwards the call to create reference metadata
// to the underlying CreatedObjectCapturerFunc.
func (f CreatedObjectCapturerFunc[TMetadata]) CaptureCreatedObject(ctx context.Context, createdObject CreatedObject[TMetadata]) (TMetadata, error) {
	return f(ctx, createdObject)
}

type walkableCreatedObjectCapturer struct{}

// WalkableCreatedObjectCapturer is an implementation of ObjectCapturer
// that creates a dag.ObjectContentsWalker for each created object. This
// ends up keeping objects in memory and only allows them to be
// traversed as part of the upload process.
//
// This implementation is sufficient when given existing Merkle trees in
// the form of a dag.ObjectContentsWalkers that need to be combined into
// single Merkle tree.
var WalkableCreatedObjectCapturer CreatedObjectCapturer[dag.ObjectContentsWalker] = walkableCreatedObjectCapturer{}

func (walkableCreatedObjectCapturer) CaptureCreatedObject(ctx context.Context, createdObject CreatedObject[dag.ObjectContentsWalker]) (dag.ObjectContentsWalker, error) {
	return dag.NewSimpleObjectContentsWalker(createdObject.Contents, createdObject.Metadata), nil
}

// ExistingObjectCapturer can be used as a factory type for reference
// metadata. Given a reference of an object that already exists in
// storage, it may yield metadata.
type ExistingObjectCapturer[TReference, TMetadata any] interface {
	CaptureExistingObject(TReference) TMetadata
}

// ExistingObjectCapturerFunc is a function that implements
// ExistingObjectCapturer.
type ExistingObjectCapturerFunc[TReference, TMetadata any] func(TReference) TMetadata

// CaptureExistingObject creates metadata for an object that already
// exists by calling into the function.
func (f ExistingObjectCapturerFunc[TReference, TMetadata]) CaptureExistingObject(reference TReference) TMetadata {
	return f(reference)
}

// CaptureExistingObject creates reference metadata for an object that
// already exists, and returns it in the form of a MetadataEntry that
// can be passed to ReferencePatcher.AddReference().
func CaptureExistingObject[TReference object.BasicReference, TMetadata any](
	capturer ExistingObjectCapturer[TReference, TMetadata],
	reference TReference,
) MetadataEntry[TMetadata] {
	return MetadataEntry[TMetadata]{
		LocalReference: reference.GetLocalReference(),
		Metadata:       capturer.CaptureExistingObject(reference),
	}
}

// ObjectCapturer is a combination of CreatedObjectCapturer and
// ExistingObjectCapturer, allowing the construction of metadata both
// for newly created objects and ones that exist in storage.
type ObjectCapturer[TReference any, TMetadata ReferenceMetadata] interface {
	CreatedObjectCapturer[TMetadata]
	ExistingObjectCapturer[TReference, TMetadata]
}

// ObjectReferencer is the inverse of ObjectCapturer, allowing metadata
// to be converted back to references. This can be of use in
// environments where objects also need to be accessible for reading
// right after they have been constructed, without explicitly waiting
// for them to be written to storage.
type ObjectReferencer[TReference, TMetadata any] interface {
	ReferenceObject(MetadataEntry[TMetadata]) TReference
}

// unpatchReferences assigns indices to all references tracked by a
// ReferencePatcher, and converts their metadata to references by
// calling into an ObjectReferencer.
func unpatchReferences[TReference any, TMetadata ReferenceMetadata](
	referencer ObjectReferencer[TReference, TMetadata],
	patcher *ReferencePatcher[TMetadata],
) object.OutgoingReferences[TReference] {
	references, metadata := patcher.SortAndSetReferences()
	outgoingReferences := make(object.OutgoingReferencesList[TReference], 0, len(metadata))
	for i, m := range metadata {
		outgoingReferences = append(
			outgoingReferences,
			referencer.ReferenceObject(MetadataEntry[TMetadata]{
				LocalReference: references.GetOutgoingReference(i),
				Metadata:       m,
			}),
		)
	}
	return outgoingReferences
}

// Unpatch performs the opposite of Patch(). Namely, it assigns indices
// to all references contained in the current message. Metadata that is
// tracked by the ReferencePatcher is converted to references by
// calling into an ObjectReferencer.
//
// As the message can no longer be modified once indices have been
// assigned, it is marshaled, and a view of it is returned. Lists of
// messages can be unpatched using UnpatchList().
func Unpatch[TView protorecord.ValidatedViewConstructor[TView], TReference any, TMetadata ReferenceMetadata](
	referencer ObjectReferencer[TReference, TMetadata],
	m PatchedMessage[protorecord.Built[TView], TMetadata],
) TopLevelMessage[TView, TReference] {
	outgoingReferences := unpatchReferences(referencer, m.Patcher)
	return NewTopLevelMessage(protorecord.ToView(m.Message), outgoingReferences)
}

// UnpatchList is identical to Unpatch(), except that it is applied to
// a list of messages. As lists can't be marshaled on their own, the
// list is wrapped in a list.List<T> message.
func UnpatchList[TView messagetype_pb.TemplateArgument[TView], TReference any, TMetadata ReferenceMetadata](
	referencer ObjectReferencer[TReference, TMetadata],
	m PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[TView]], TMetadata],
) TopLevelMessage[protorecord.RepeatedMessage[TView], TReference] {
	outgoingReferences := unpatchReferences(referencer, m.Patcher)
	list := protorecord.ToView((&list_pb.ListBuilder[TView]{}).SetElements(m.Message).Build())
	return NewTopLevelMessage(list.GetElements(), outgoingReferences)
}

// UnpatchPayload is identical to Unpatch(), except that it can be
// applied to payloads whose type is not known statically. The payload
// is returned in marshaled form.
func UnpatchPayload[TReference any, TMetadata ReferenceMetadata](
	referencer ObjectReferencer[TReference, TMetadata],
	m PatchedMessage[protorecord.Built[protorecord.Message], TMetadata],
) TopLevelMessage[[]byte, TReference] {
	outgoingReferences := unpatchReferences(referencer, m.Patcher)
	return NewTopLevelMessage(util.Must(protorecord.Marshal(m.Message)), outgoingReferences)
}

// ObjectManager represents an environment in which references and
// metadata can be interchanged freely.
type ObjectManager[TReference any, TMetadata ReferenceMetadata] interface {
	ObjectCapturer[TReference, TMetadata]
	ObjectReferencer[TReference, TMetadata]
}

// ObjectExporter can be used to exported references obtained from
// ObjectManager to those of another format, and vice versa.
//
// Calls to ExportReference() also need to ensure that any objects
// referenced by the internal reference format are flushed to storage,
// so that the external reference becomes valid. bonanza_builder may use
// this to flush actions to storage, so that any request to execute an
// action on another worker doesn't fail due to missing objects.
type ObjectExporter[TInternal, TExternal any] interface {
	ExportReference(ctx context.Context, internalReference TInternal) (TExternal, error)
	ImportReference(externalReference TExternal) TInternal
}

// NewExistingObjectMetadataCreator creates a ReferenceMetadataCreator
// that creates metadata for the outgoing references of an existing
// object using an ExistingObjectCapturer. It can, for example, be
// provided to EmbedView().
func NewExistingObjectMetadataCreator[TReference, TMetadata any](
	outgoingReferences object.OutgoingReferences[TReference],
	capturer ExistingObjectCapturer[TReference, TMetadata],
) ReferenceMetadataCreator[TMetadata] {
	return func(index int) TMetadata {
		return capturer.CaptureExistingObject(outgoingReferences.GetOutgoingReference(index))
	}
}
