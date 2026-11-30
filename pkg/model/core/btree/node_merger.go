package btree

import (
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_format "bonanza.build/pkg/model/format"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

// NodeMerger is invoked whenever a list of tree nodes is gathered that
// should be placed as siblings in a single B-tree object. It is
// responsible for constructing the B-tree object and yielding a message
// that can be placed in the parent object to reference it.
type NodeMerger[TNode builderNode, TMetadata model_core.ReferenceMetadata] func(model_core.PatchedMessage[[]TNode, TMetadata]) (model_core.PatchedMessage[TNode, TMetadata], error)

// NodeMergerForTesting is an instantiation of NodeMerger for generating
// mocks to be used by tests.
type NodeMergerForTesting NodeMerger[NodeForTesting, model_core.ReferenceMetadata]

// newObjectCreatingNodeMerger creates a NodeMerger that stores nodes in
// an object, and computes a parent node referring to it.
func newObjectCreatingNodeMerger[TNode builderNode, TMetadata model_core.ReferenceMetadata](encoder model_encoding.DeterministicBinaryEncoder, referenceFormat object.ReferenceFormat, parentNodeComputer ParentNodeComputer[TNode, TMetadata]) NodeMerger[TNode, TMetadata] {
	return func(list model_core.PatchedMessage[[]TNode, TMetadata]) (model_core.PatchedMessage[TNode, TMetadata], error) {
		// Marshal each of the messages, prepending its size.
		createdObject, err := model_core.MarshalAndEncodeDeterministic(list.ToMarshaler(model_format.MessageListMarshaler[TNode]{}), referenceFormat, encoder)
		if err != nil {
			return model_core.PatchedMessage[TNode, TMetadata]{}, util.StatusWrap(err, "Failed to marshal list")
		}

		// Construct a parent node that references the object
		// containing the children.
		return parentNodeComputer(createdObject, list.Message)
	}
}
