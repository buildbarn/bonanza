package btree

import (
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
)

// NodeForTesting is an instantiation of Node that is used to
// instantiate the building blocks of Builder for generating mocks to be
// used by tests. It uses the leaves and summaries of the B-trees
// containing file contents, as their leaves can hold references.
type NodeForTesting = Node[model_filesystem_pb.FilePartView, model_filesystem_pb.FileSummaryView, struct{}]
