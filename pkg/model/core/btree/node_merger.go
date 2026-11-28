package btree

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
)

// NodeMerger is invoked whenever a list of tree nodes is gathered that
// should be placed as siblings in a single B-tree object. It is
// responsible for constructing the B-tree object and yielding a message
// that can be placed in the parent object to reference it.
type NodeMerger[TNode protorecord.MessageBuilder, TMetadata model_core.ReferenceMetadata] func(model_core.PatchedMessage[[]TNode, TMetadata]) (model_core.PatchedMessage[TNode, TMetadata], error)

// NodeMergerForTesting is an instantiation of NodeMerger for generating
// mocks to be used by tests.
type NodeMergerForTesting NodeMerger[*model_filesystem_pb.FileContentsBuilder, model_core.ReferenceMetadata]
