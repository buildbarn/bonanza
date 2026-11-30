package btree

import (
	"context"

	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	"bonanza.build/pkg/storage/object"
)

// Context contains the properties of a B-tree under construction that
// can't be derived from its schema, as they depend on where the B-tree
// is stored.
type Context[TMetadata model_core.ReferenceMetadata] struct {
	Context            context.Context
	Capturer           model_core.CreatedObjectCapturer[TMetadata]
	Encoder            model_encoding.DeterministicBinaryEncoder
	ReferenceFormat    object.ReferenceFormat
	ChunkingParameters chunking.Parameters
}
