package protorecord

import (
	"iter"
)

// RepeatedBool provides read-only access to the values of a repeated
// bool field.
type RepeatedBool struct {
	packedValues
}

var _ repeated[bool] = RepeatedBool{}

// NewRepeatedBoolFromValidatedField creates a RepeatedBool that
// provides access to the values of a repeated bool field contained in a
// validated record. It is used by generated code.
func NewRepeatedBoolFromValidatedField(m Message, num FieldNumber) RepeatedBool {
	return RepeatedBool{packedValues: newPackedValuesFromValidatedField(m, num)}
}

// FromValidatedRegion creates a RepeatedBool that provides access to
// the values of a packed list that has already been validated. This
// allows lists that have been built to be converted to views using
// ToView().
func (RepeatedBool) FromValidatedRegion(r Region) RepeatedBool {
	return RepeatedBool{packedValues: newValidatedPackedValues(r)}
}

// At returns the value at a given index.
func (r RepeatedBool) At(index int) bool {
	return DecodeUint(r.value(index)) != 0
}

// All returns an iterator over all values and their indices.
func (r RepeatedBool) All() iter.Seq2[int, bool] {
	return allElements(r.Len(), r.At)
}

// Values returns an iterator over all values.
func (r RepeatedBool) Values() iter.Seq[bool] {
	return elementValues(r.Len(), r.At)
}

// ToSlice returns all values as a slice. If the list is empty, nil is
// returned.
func (r RepeatedBool) ToSlice() []bool {
	return packedToSlice(r.Len(), r.At)
}

// BuildRepeatedBool builds the value of a repeated bool field. If no
// values are provided, the returned value is unset, causing the field
// to be cleared.
func BuildRepeatedBool(values ...bool) Built[RepeatedBool] {
	return buildPacked[RepeatedBool](
		values,
		SizeBool,
		func(dst []byte, v bool, sizeBytes int) []byte {
			return AppendPaddedUint(dst, uint64(SizeBool(v)), sizeBytes)
		},
	)
}
