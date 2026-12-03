package protorecord

import (
	"iter"
)

// repeated captures the operations that are provided by all types that
// are used to access repeated fields, or lists that are stored in a
// similar way, regardless of the type of their values. Each of these
// types contains an assertion that it implements this interface, so
// that their methods remain consistent.
//
// This interface is deliberately not exported. Functions should accept
// the concrete types instead, as there should only be a single type
// for accessing the values of a given type of field. Accepting an
// interface would prevent lists from being embedded into messages
// under construction, prevent inlining, and require the concrete
// types to be boxed.
type repeated[T any] interface {
	// Len returns the number of values.
	Len() int
	// IsEmpty returns true if the list does not contain any values.
	IsEmpty() bool
	// At returns the value at a given index.
	At(index int) T
	// All returns an iterator over all values and their indices.
	All() iter.Seq2[int, T]
	// Values returns an iterator over all values.
	Values() iter.Seq[T]
	// IsSet returns whether the list contains any values. Repeated
	// fields are absent if they don't contain any values.
	IsSet() bool
	// ToSlice returns all values as a slice. This allocates memory
	// in proportion to the number of values, so it should only be
	// used if this is unavoidable.
	ToSlice() []T
}

func _[T RepeatedMessageElement[T]]() {
	var _ repeated[T] = RepeatedMessage[T]{}
}
