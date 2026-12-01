package core

import (
	"context"

	"bonanza.build/pkg/storage/dag"
	"bonanza.build/pkg/storage/object"
)

// CreatedObject holds the contents of an object that was created using
// ReferenceMessagePatcher. It also holds the metadata that was provided
// to ReferenceMessagePatcher.AddReference(), provided in the same order
// as the outgoing references of the created object.
type CreatedObject[TMetadata ReferenceMetadata] struct {
	*object.Contents
	Metadata []TMetadata
}

// Capture the contents of a created object, returning the metadata of
// the object in the form of a MetadataEntry[TMetadata], which can be
// provided to ReferenceMessagePatcher.AddReference() to let a message
// refer to the object.
//
// Ownership of the metadata of the object's outgoing references is
// transferred to the capturer, even if capturing fails.
func (o CreatedObject[TMetadata]) Capture(ctx context.Context, capturer CreatedObjectCapturer[TMetadata]) (MetadataEntry[TMetadata], error) {
	capturedObject, err := capturer.CaptureCreatedObject(ctx, o)
	if err != nil {
		return MetadataEntry[TMetadata]{}, err
	}
	return MetadataEntry[TMetadata]{
		LocalReference: o.GetLocalReference(),
		Metadata:       capturedObject,
	}, nil
}

// Discard the metadata of the object's outgoing references. This can be
// used by implementations of CreatedObjectCapturer that don't retain
// the metadata, or that fail to capture the object.
func (o CreatedObject[TMetadata]) Discard() {
	for _, metadata := range o.Metadata {
		metadata.Discard()
	}
}

// CreatedObjectTree is CreatedObject applied recursively. Namely, it
// can hold the contents of a tree of objects that were created using
// ReferenceMessagePatcher in memory.
type CreatedObjectTree CreatedObject[CreatedObjectTree]

var (
	_ ReferenceMetadata         = CreatedObjectTree{}
	_ WalkableReferenceMetadata = CreatedObjectTree{}
	_ object.BasicReference     = CreatedObjectTree{}
)

// Discard any resources owned by the CreatedObjectTree.
func (CreatedObjectTree) Discard() {}

// ToObjectContentsWalker returns an ObjectContentsWalker that allows
// traversing all objects contained in the CreatedObjectTree.
func (t CreatedObjectTree) ToObjectContentsWalker() dag.ObjectContentsWalker {
	return &createdObjectTreeWalker{
		tree: &t,
	}
}

type createdObjectTreeWalker struct {
	tree *CreatedObjectTree
}

func (tw *createdObjectTreeWalker) GetContents(ctx context.Context) (*object.Contents, []dag.ObjectContentsWalker, error) {
	contents := tw.tree.Contents
	metadata := tw.tree.Metadata
	children := make([]dag.ObjectContentsWalker, 0, len(metadata))
	for i := range metadata {
		children = append(children, &createdObjectTreeWalker{
			tree: &metadata[i],
		})
	}

	tw.tree = nil
	return contents, children, nil
}

func (tw *createdObjectTreeWalker) Discard() {
	tw.tree = nil
}
