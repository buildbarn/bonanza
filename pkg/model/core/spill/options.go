package spill

import (
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	"bonanza.build/pkg/storage/object"
)

// Options contains the properties that are needed to create spill
// objects. As they depend on where a message is stored, they can't be
// derived from the schema.
//
// The minimum size determines when fields are spilled, and the sizes
// of the spill objects. It is typically the minimum size of the
// chunking parameters that are used to construct B-trees. Other
// chunking parameters (e.g., the horizon) don't apply, as spill
// objects are formed by cutting at fixed positions.
type Options[TMetadata model_core.ReferenceMetadata] struct {
	Capturer         model_core.CreatedObjectCapturer[TMetadata]
	Encoder          model_encoding.DeterministicBinaryEncoder
	ReferenceFormat  object.ReferenceFormat
	MinimumSizeBytes int
}
