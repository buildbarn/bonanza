package evaluation

import (
	"context"
	"errors"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_format "bonanza.build/pkg/model/format"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"
)

// ErrMissingDependency is an error that can be returned by
// Computer.Compute*Value() to indicate that a value could not be
// computed due to a dependent value being missing. Retrying the
// computation after the values of dependencies will allow further
// progress.
var ErrMissingDependency = errors.New("missing dependency")

// Computer of values belonging to keys. Keys are always provided in the
// form of a typed, encoded payload. Values are opaque to the evaluation
// framework. They are yielded by the computer in the form of a
// protorecord.PayloadBuilder. They are unmarshaled using an Unmarshaler that is
// provided by the caller of Environment.GetValue(), or by
// ComputeObject(), which is provided the format of the key to
// determine the type of the value.
//
// Values may have an object associated with them, consisting of an
// arbitrary Go value that is derived from the message. These are useful
// for values that are expensive to convert to the form in which they
// are used, or for which it is desirable that only a single instance
// exists. Objects are not written to the cache, and can't depend on
// anything other than the value.
type Computer[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	ComputeValue(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, TReference], e Environment[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], TMetadata], error)
	ComputeObject(keyFormat model_format.Format, value model_core.TopLevelMessage[[]byte, TReference]) (any, error)
	IsLookup(keyFormat model_format.Format) bool
}

// ComputerForTesting is used to generate mocks that are used by
// RecursiveComputer's unit tests.
type ComputerForTesting Computer[object.LocalReference, model_core.ReferenceMetadata]
