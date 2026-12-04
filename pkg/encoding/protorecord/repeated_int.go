package protorecord

import (
	"iter"
)

// Integer is the constraint for the type of the values of a
// RepeatedInt. Enumerations are permitted, as their values are stored
// like those of int32 fields.
type Integer interface {
	~int32 | ~int64 | ~uint32 | ~uint64
}

// RepeatedInt provides read-only access to the values of a repeated
// integer or enumeration field.
//
// Integers are stored using the fewest bytes that hold every value,
// regardless of the type of the field.
type RepeatedInt[T Integer] struct {
	packedValues
}

var (
	_ repeated[int32]  = RepeatedInt[int32]{}
	_ repeated[int64]  = RepeatedInt[int64]{}
	_ repeated[uint32] = RepeatedInt[uint32]{}
	_ repeated[uint64] = RepeatedInt[uint64]{}
)

// NewRepeatedIntFromValidatedField creates a RepeatedInt that provides
// access to the values of a repeated integer or enumeration field
// contained in a validated record. It is used by generated code.
func NewRepeatedIntFromValidatedField[T Integer](m Message, num FieldNumber) RepeatedInt[T] {
	return RepeatedInt[T]{packedValues: newPackedValuesFromValidatedField(m, num)}
}

// FromValidatedRegion creates a RepeatedInt that provides access to the
// values of a packed list that has already been validated. This allows
// lists that have been built to be converted to views using ToView().
func (RepeatedInt[T]) FromValidatedRegion(r Region) RepeatedInt[T] {
	return RepeatedInt[T]{packedValues: newValidatedPackedValues(r)}
}

// isSigned returns whether an integer type is signed. As it only
// depends on the type, it is evaluated at compile time.
func isSigned[T Integer]() bool {
	return ^T(0) < 0
}

// At returns the value at a given index.
func (r RepeatedInt[T]) At(index int) T {
	if isSigned[T]() {
		return T(DecodeInt(r.value(index)))
	}
	return T(DecodeUint(r.value(index)))
}

// All returns an iterator over all values and their indices.
func (r RepeatedInt[T]) All() iter.Seq2[int, T] {
	return allElements(r.Len(), r.At)
}

// Values returns an iterator over all values.
func (r RepeatedInt[T]) Values() iter.Seq[T] {
	return elementValues(r.Len(), r.At)
}

// ToSlice returns all values as a slice, which is cached in the Buffer
// containing the list and must not be modified. If the list is empty,
// nil is returned.
func (r RepeatedInt[T]) ToSlice() []T {
	return packedToSlice(r.list.region, r.Len(), r.At)
}

// BuildRepeatedInt builds the value of a repeated integer or
// enumeration field. If no values are provided, the returned value is
// unset, causing the field to be cleared.
func BuildRepeatedInt[T Integer](values ...T) Built[RepeatedInt[T]] {
	if isSigned[T]() {
		return buildPacked[RepeatedInt[T]](
			values,
			func(v T) int { return SizeInt(int64(v)) },
			func(dst []byte, v T, sizeBytes int) []byte { return AppendPaddedInt(dst, int64(v), sizeBytes) },
		)
	}
	return buildPacked[RepeatedInt[T]](
		values,
		func(v T) int { return SizeUint(uint64(v)) },
		func(dst []byte, v T, sizeBytes int) []byte { return AppendPaddedUint(dst, uint64(v), sizeBytes) },
	)
}
