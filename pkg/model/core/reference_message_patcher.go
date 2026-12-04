package core

import (
	"bytes"
	"context"
	"sort"

	"bonanza.build/pkg/ds"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"
)

// ReferenceMetadata is freeform metadata that can be associated with
// any reference managed by a ReferenceMessagePatcher.
//
// Simple implementations of ReferenceMessagePatcher may capture the
// contents of the object referenced, causing the full Merkle tree to
// reside in memory. Alternatively, implementations may also store
// information on how the data that is referenced was obtained, so that
// it may be recomputed if needed.
//
// As ReferenceMatadata may contain things like file descriptors, a
// Discard() method is provided to release such resources in case
// ReferenceMessagePatcher encounters duplicate references.
type ReferenceMetadata interface {
	Discard()
}

// ReferenceMetadataCreator is invoked by NewPatchedMessageFromExisting
// for every reference that is encountered, allowing metadata for the
// outgoing reference to be created.
type ReferenceMetadataCreator[T any] func(index int) T

// patchedReference is a link contained in a message under
// construction, whose index is assigned by SortAndSetReferences().
// Links referring to the same outgoing reference form a singly linked
// list, so that adding links does not require any allocations other
// than that of the patchedReference itself.
type patchedReference struct {
	link int
	next *patchedReference
}

// unassignedLink is the value of links whose index has not been
// assigned by SortAndSetReferences() yet. Attempting to marshal
// messages containing them causes a panic.
const unassignedLink = -1

// newPatchedReference allocates a link whose index is assigned by
// SortAndSetReferences().
func newPatchedReference() *patchedReference {
	return &patchedReference{link: unassignedLink}
}

// patchedReferences contains the metadata of an outgoing reference,
// and the list of all links referring to it.
type patchedReferences[TMetadata ReferenceMetadata] struct {
	metadata       TMetadata
	firstReference *patchedReference
	// Pointer to the next field of the last link in the list, so
	// that lists can be concatenated in constant time.
	lastReference **patchedReference
}

// newPatchedReferences creates a list of links referring to an
// outgoing reference, containing a single link.
func newPatchedReferences[TMetadata ReferenceMetadata](metadata TMetadata, reference *patchedReference) patchedReferences[TMetadata] {
	return patchedReferences[TMetadata]{
		metadata:       metadata,
		firstReference: reference,
		lastReference:  &reference.next,
	}
}

// append the links contained in another list to the current list.
// Every link must be part of at most one list, as the list would
// otherwise contain a cycle.
func (l *patchedReferences[TMetadata]) append(other patchedReferences[TMetadata]) {
	*l.lastReference = other.firstReference
	l.lastReference = other.lastReference
}

// ReferenceMessagePatcher keeps track of all references that are
// contained within a given message under construction. For each of
// these references, it stores the actual object.LocalReference that is
// associated with them.
//
// Once the message has been fully constructed, SortAndSetReferences()
// can be used to return a sorted, deduplicated list of all outgoing
// references of the message, and to assign the indices of the
// references, so that they refer to the correct outgoing reference.
//
// Each reference is tracked by exactly one ReferenceMessagePatcher.
// Merge() and MapReferenceMessagePatcherMetadata() therefore empty the
// patcher whose references they take over.
type ReferenceMessagePatcher[TMetadata ReferenceMetadata] struct {
	references map[object.LocalReference]patchedReferences[TMetadata]
	height     int
}

// NewReferenceMessagePatcher creates a new ReferenceMessagePatcher that
// does not contain any references.
func NewReferenceMessagePatcher[TMetadata ReferenceMetadata]() *ReferenceMessagePatcher[TMetadata] {
	return &ReferenceMessagePatcher[TMetadata]{}
}

func (p *ReferenceMessagePatcher[TMetadata]) maybeIncreaseHeight(height int) {
	if p.height < height {
		p.height = height
	}
}

// MetadataEntry contains both the key (reference) and value (metadata)
// of which ReferenceMessagePatcher tracks.
type MetadataEntry[TMetadata any] struct {
	object.LocalReference
	Metadata TMetadata
}

// AddReference allocates a new reference that is associated with a
// given object.LocalReference and caller provided metadata. The
// reference can be stored in Reference fields of messages under
// construction. Its index is assigned by SortAndSetReferences().
func (p *ReferenceMessagePatcher[TMetadata]) AddReference(capturedObject MetadataEntry[TMetadata]) *model_core_pb.Reference {
	reference := newPatchedReference()
	p.addPatchedReference(reference, capturedObject)
	return (*model_core_pb.Reference)(&reference.link)
}

// AddDecodableReference is a helper function for
// AddReference that can be called in the common case where a
// DecodableReference needs to be emitted.
func (p *ReferenceMessagePatcher[TMetadata]) AddDecodableReference(capturedObject Decodable[MetadataEntry[TMetadata]]) *model_core_pb.DecodableReferenceBuilder {
	return (&model_core_pb.DecodableReferenceBuilder{}).
		SetReference(p.AddReference(capturedObject.Value)).
		SetDecodingParameters(capturedObject.GetDecodingParameters())
}

// CaptureAndAddDecodableReference captures an object and builds
// a reference to it for embedding in a parent.
func (p *ReferenceMessagePatcher[TMetadata]) CaptureAndAddDecodableReference(
	ctx context.Context,
	createdObject Decodable[CreatedObject[TMetadata]],
	capturer CreatedObjectCapturer[TMetadata],
) (*model_core_pb.DecodableReferenceBuilder, error) {
	capturedObject, err := createdObject.Value.Capture(ctx, capturer)
	if err != nil {
		return nil, err
	}
	return p.AddDecodableReference(CopyDecodable(createdObject, capturedObject)), nil
}

// addPatchedReference adds a newly allocated link to the list of links
// referring to a given outgoing reference.
func (p *ReferenceMessagePatcher[TMetadata]) addPatchedReference(patchedReference *patchedReference, capturedObject MetadataEntry[TMetadata]) {
	if p.references == nil {
		p.references = map[object.LocalReference]patchedReferences[TMetadata]{}
	}
	reference := capturedObject.LocalReference
	newReferences := newPatchedReferences(capturedObject.Metadata, patchedReference)
	if existingReferences, ok := p.references[reference]; ok {
		capturedObject.Metadata.Discard()
		existingReferences.append(newReferences)
		p.references[reference] = existingReferences
	} else {
		p.references[reference] = newReferences
		p.maybeIncreaseHeight(reference.GetHeight() + 1)
	}
}

// Merge multiple instances of ReferenceMessagePatcher together. This
// method can be used when multiple Protobuf messages are combined into
// a larger message, and are eventually stored as a single object.
func (p *ReferenceMessagePatcher[TMetadata]) Merge(other *ReferenceMessagePatcher[TMetadata]) {
	if p == other {
		// Merging would cause the lists of links to contain
		// cycles, and discard metadata that is still in use.
		panic("attempted to merge a reference message patcher into itself")
	}
	// Reduce the worst-case time complexity by always merging the
	// small map into the larger one.
	if len(p.references) < len(other.references) {
		p.references, other.references = other.references, p.references
	}
	for reference, newReferences := range other.references {
		if existingReferences, ok := p.references[reference]; ok {
			newReferences.metadata.Discard()
			existingReferences.append(newReferences)
			p.references[reference] = existingReferences
		} else {
			p.references[reference] = newReferences
		}
	}
	p.maybeIncreaseHeight(other.height)
	other.empty()
}

func (p *ReferenceMessagePatcher[TMetadata]) empty() {
	clear(p.references)
	p.height = 0
}

// Discard all resources owned by all metadata managed by this reference
// message patcher.
func (p *ReferenceMessagePatcher[TMetadata]) Discard() {
	for _, references := range p.references {
		references.metadata.Discard()
	}
	p.empty()
}

// GetHeight returns the height that the object of the Protobuf message
// would have if it were created with the current set of outgoing
// references.
func (p *ReferenceMessagePatcher[TMetadata]) GetHeight() int {
	return p.height
}

// GetReferencesSizeBytes returns the size that all of the outgoing
// references would have if an object were created with the current set
// of outgoing references.
func (p *ReferenceMessagePatcher[TMetadata]) GetReferencesSizeBytes() int {
	for reference := range p.references {
		return reference.GetReferenceFormat().GetReferenceSizeBytes() * len(p.references)
	}
	return 0
}

// SortAndSetReferences returns a sorted list of all outgoing references
// of the Protobuf message. This list can be provided to
// object.NewContents() to construct an actual object for storage. In
// addition to that, a list of user provided metadata is returned that
// sorted along the same order.
func (p *ReferenceMessagePatcher[TMetadata]) SortAndSetReferences() (object.OutgoingReferencesList[object.LocalReference], []TMetadata) {
	// Created a sorted list of outgoing references.
	sortedReferences := referencesList{
		Slice: make(ds.Slice[object.LocalReference], 0, len(p.references)),
	}
	for reference := range p.references {
		sortedReferences.Slice = append(sortedReferences.Slice, reference)
	}
	sort.Sort(sortedReferences)

	// Extract metadata associated with the references. Also assign
	// indices to the references. These should both respect
	// the same order as the outgoing references.
	sortedMetadata := make([]TMetadata, 0, len(p.references))
	for i, reference := range sortedReferences.Slice {
		references := p.references[reference]
		for patchedReference := references.firstReference; patchedReference != nil; patchedReference = patchedReference.next {
			patchedReference.link = i
		}
		sortedMetadata = append(sortedMetadata, references.metadata)
	}
	return object.OutgoingReferencesList[object.LocalReference](sortedReferences.Slice), sortedMetadata
}

type referencesList struct {
	ds.Slice[object.LocalReference]
}

func (l referencesList) Less(i, j int) bool {
	return bytes.Compare(
		l.Slice[i].GetRawReference(),
		l.Slice[j].GetRawReference(),
	) < 0
}

// MapReferenceMessagePatcherMetadata replaces a ReferenceMessagePatcher
// with a new instance that contains the same references, but has
// metadata mapped to other values, potentially of another type.
func MapReferenceMessagePatcherMetadata[TOld, TNew ReferenceMetadata](pOld *ReferenceMessagePatcher[TOld], mapMetadata func(MetadataEntry[TOld]) TNew) *ReferenceMessagePatcher[TNew] {
	pNew := &ReferenceMessagePatcher[TNew]{
		references: make(map[object.LocalReference]patchedReferences[TNew], len(pOld.references)),
		height:     pOld.height,
	}
	for reference, oldReferences := range pOld.references {
		pNew.references[reference] = patchedReferences[TNew]{
			metadata: mapMetadata(MetadataEntry[TOld]{
				LocalReference: reference,
				Metadata:       oldReferences.metadata,
			}),
			firstReference: oldReferences.firstReference,
			lastReference:  oldReferences.lastReference,
		}
	}
	pOld.empty()
	return pNew
}

// ReferenceMetadataCreatorForTesting is an instantiation of
// ReferenceMetadataCreator for generating mocks to be used by tests.
type ReferenceMetadataCreatorForTesting ReferenceMetadataCreator[ReferenceMetadata]
