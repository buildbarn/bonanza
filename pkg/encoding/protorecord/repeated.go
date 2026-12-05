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
	// ToSlice returns all values as a slice. The slice is computed
	// once, and cached in the Buffer containing the list, meaning
	// that it is shared by all callers and must not be modified.
	// As the slice has no spare capacity, appending to it yields a
	// new slice.
	ToSlice() []T
}

// sliceKey is the key of slices returned by ToSlice() that are cached
// in a Buffer, identifying the list by its offset.
type sliceKey[T any] struct {
	offset uint32
}

// cachedSlice returns the values of the list contained in a region as
// a slice, which is computed once and cached in the Buffer containing
// the list. Slices are only cached for non-empty lists, as only those
// have a unique offset.
func cachedSlice[T any](r Region, compute func() []T) []T {
	if r.buffer == nil || r.span.length == 0 {
		return compute()
	}
	return loadOrComputeDerived(r.buffer, sliceKey[T]{offset: r.span.offset}, compute)
}
