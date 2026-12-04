package protorecord

import (
	"iter"
	"unsafe"
)

// Float is the constraint for the type of the values of a
// RepeatedFloat.
type Float interface {
	~float32 | ~float64
}

// RepeatedFloat provides read-only access to the values of a repeated
// float or double field. Values of both types are stored as double
// precision values, using the fewest bytes that hold every value.
type RepeatedFloat[T Float] struct {
	packedValues
}

var (
	_ repeated[float32] = RepeatedFloat[float32]{}
	_ repeated[float64] = RepeatedFloat[float64]{}
)

// NewRepeatedFloatFromValidatedField creates a RepeatedFloat that
// provides access to the values of a repeated float or double field
// contained in a validated record. It is used by generated code.
func NewRepeatedFloatFromValidatedField[T Float](m Message, num FieldNumber) RepeatedFloat[T] {
	return RepeatedFloat[T]{packedValues: newPackedValuesFromValidatedField(m, num)}
}

// FromValidatedRegion creates a RepeatedFloat that provides access to
// the values of a packed list that has already been validated. This
// allows lists that have been built to be converted to views using
// ToView().
func (RepeatedFloat[T]) FromValidatedRegion(r Region) RepeatedFloat[T] {
	return RepeatedFloat[T]{packedValues: newValidatedPackedValues(r)}
}

// isSinglePrecision returns whether a floating point type is single
// precision. As it only depends on the type, it is evaluated at
// compile time.
func isSinglePrecision[T Float]() bool {
	return unsafe.Sizeof(T(0)) == 4
}

// widenFloat converts a floating point value to the double precision
// value in which it is stored.
func widenFloat[T Float](v T) float64 {
	if isSinglePrecision[T]() {
		return WidenFloat32(float32(v))
	}
	return float64(v)
}

// At returns the value at a given index.
func (r RepeatedFloat[T]) At(index int) T {
	v := DecodeFloat(r.value(index))
	if isSinglePrecision[T]() {
		return T(NarrowFloat64(v))
	}
	return T(v)
}

// All returns an iterator over all values and their indices.
func (r RepeatedFloat[T]) All() iter.Seq2[int, T] {
	return allElements(r.Len(), r.At)
}

// Values returns an iterator over all values.
func (r RepeatedFloat[T]) Values() iter.Seq[T] {
	return elementValues(r.Len(), r.At)
}

// ToSlice returns all values as a slice, which is cached in the Buffer
// containing the list and must not be modified. If the list is empty,
// nil is returned.
func (r RepeatedFloat[T]) ToSlice() []T {
	return packedToSlice(r.list.region, r.Len(), r.At)
}

// BuildRepeatedFloat builds the value of a repeated float or double
// field. If no values are provided, the returned value is unset,
// causing the field to be cleared.
func BuildRepeatedFloat[T Float](values ...T) Built[RepeatedFloat[T]] {
	return buildPacked[RepeatedFloat[T]](
		values,
		func(v T) int { return SizeFloat(widenFloat(v)) },
		func(dst []byte, v T, sizeBytes int) []byte { return AppendPaddedFloat(dst, widenFloat(v), sizeBytes) },
	)
}
