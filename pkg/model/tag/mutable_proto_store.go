package tag

import (
	"context"
)

// MutableProtoStore is a store for messages, allowing them
// both to be read and written. Because multiple operations may interact
// with a single message, this interface permits concurrent
// access to the same message.
//
// The Get() function may be called in parallel, yielding a
// MutableProtoHandle. Because these handles are shared, all methods on
// all handles obtained from a single store must be called while holding
// a global lock. The message embedded in the handle gets
// invalidated after locks are dropped.
type MutableProtoStore[T any] interface {
	Get(ctx context.Context, tagKeyHash DecodableKeyHash) (MutableProtoHandle[T], error)
}

// MutableProtoHandle is a handle that is returned by MutableProtoStore.
// It contains a MutableProto message that contains timing information
// of previous executions of similar actions.
type MutableProtoHandle[T any] interface {
	GetMutableProto() T
	Release(isDirty bool)
}
