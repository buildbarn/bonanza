package protorecord

import (
	"fmt"
	"iter"
	"math/bits"
)

// AppendBitmask appends a list of booleans to a byte slice, stored as
// a bitmask. Value i is stored in bit i%8 of byte i/8. The values are
// followed by a single set bit, so that the number of values can be
// derived from the position of the highest set bit. A list of n values
// is thus stored using n/8+1 bytes, where the last byte is never zero.
//
// Singular bool fields are stored as a bitmask holding a single value
// as well (see AppendBool). Lists of booleans are thus stored the same
// way, regardless of whether they are the value of a field.
func AppendBitmask(dst []byte, values []bool) []byte {
	var b byte
	for i, v := range values {
		if v {
			b |= 1 << (i % 8)
		}
		if i%8 == 7 {
			dst = append(dst, b)
			b = 0
		}
	}
	return append(dst, b|1<<(len(values)%8))
}

// bitmaskSizeBytes returns the size of a bitmask holding a given
// number of booleans.
func bitmaskSizeBytes(n int) int {
	return n/8 + 1
}

// BitmaskLen returns the number of booleans stored in a validated
// bitmask.
func BitmaskLen(b []byte) int {
	return 8*(len(b)-1) + bits.Len8(b[len(b)-1]) - 1
}

// BitmaskAt returns a boolean stored in a validated bitmask.
func BitmaskAt(b []byte, index int) bool {
	return b[index/8]&(1<<(index%8)) != 0
}

// RepeatedBool provides read-only access to the values of a repeated
// bool field.
type RepeatedBool struct {
	// The region containing the values, stored as a bitmask, and
	// the number of values contained in it. The region is also
	// used to cache the slice returned by ToSlice().
	region Region
	count  int
}

var _ repeated[bool] = RepeatedBool{}

// newRepeatedBool creates a RepeatedBool that provides access to the
// values of a bitmask that has already been validated.
func newRepeatedBool(r Region) RepeatedBool {
	b := r.Raw()
	if len(b) == 0 {
		return RepeatedBool{}
	}
	return RepeatedBool{region: r, count: BitmaskLen(b)}
}

// NewRepeatedBoolFromValidatedField creates a RepeatedBool that
// provides access to the values of a repeated bool field contained in a
// validated record. It is used by generated code.
func NewRepeatedBoolFromValidatedField(m Message, num FieldNumber) RepeatedBool {
	payload, _, ok := GetRecordFieldWithLayout(m.region, num)
	if !ok {
		return RepeatedBool{}
	}
	return newRepeatedBool(payload)
}

// FromValidatedRegion creates a RepeatedBool that provides access to
// the values of a bitmask that has already been validated. This allows
// lists that have been built to be converted to views using ToView().
func (RepeatedBool) FromValidatedRegion(r Region) RepeatedBool {
	return newRepeatedBool(r)
}

// Len returns the number of values.
func (r RepeatedBool) Len() int {
	return r.count
}

// IsEmpty returns true if the list does not contain any values.
func (r RepeatedBool) IsEmpty() bool {
	return r.count == 0
}

// At returns the value at a given index.
func (r RepeatedBool) At(index int) bool {
	if index < 0 || index >= r.count {
		panic(fmt.Sprintf("index %d out of range with length %d", index, r.count))
	}
	return BitmaskAt(r.region.Raw(), index)
}

// All returns an iterator over all values and their indices.
func (r RepeatedBool) All() iter.Seq2[int, bool] {
	return allElements(r.Len(), r.At)
}

// Values returns an iterator over all values.
func (r RepeatedBool) Values() iter.Seq[bool] {
	return elementValues(r.Len(), r.At)
}

// IsSet returns whether the list contains any values. Lists are stored
// in repeated fields, which are absent if they don't contain any
// values.
func (r RepeatedBool) IsSet() bool {
	return !r.IsEmpty()
}

// ToSlice returns all values as a slice, which is cached in the Buffer
// containing the list and must not be modified. If the list is empty,
// nil is returned.
func (r RepeatedBool) ToSlice() []bool {
	return packedToSlice(r.region, r.Len(), r.At)
}

// Raw returns the marshaled form of the list. If the list is empty,
// nil is returned.
func (r RepeatedBool) Raw() []byte {
	if r.count == 0 {
		return nil
	}
	return r.region.Raw()
}

// ContainsLinks returns false, as scalar values are never links.
func (RepeatedBool) ContainsLinks() bool {
	return false
}

// HasUnknownFields returns false, as scalar values don't have any
// fields.
func (RepeatedBool) HasUnknownFields() bool {
	return false
}

// AppendLinkSlots returns dst as is, as scalar values are never links.
func (RepeatedBool) AppendLinkSlots(dst []LinkSlot, offset int) []LinkSlot {
	return dst
}

// embed returns a payload for copying the list into a message under
// construction. Bitmasks are stored identically regardless of whether
// they are the value of a field. It is part of Embeddable.
func (r RepeatedBool) embed(links *embeddedMessage, flags PayloadFlags) Built[[]byte] {
	return embedRegion(r.region, links, flags)
}

// boolListBuilder is a PayloadBuilder for a list of booleans, which
// are stored as a bitmask.
type boolListBuilder []bool

func (b boolListBuilder) ComputeSize() (int, PayloadFlags) {
	return bitmaskSizeBytes(len(b)), 0
}

func (b boolListBuilder) AppendTo(dst []byte) []byte {
	return AppendBitmask(dst, b)
}

// BuildRepeatedBool builds the value of a repeated bool field. If no
// values are provided, the returned value is unset, causing the field
// to be cleared.
func BuildRepeatedBool(values ...bool) Built[RepeatedBool] {
	if len(values) == 0 {
		return Built[RepeatedBool]{}
	}
	return BuildPayload[RepeatedBool](boolListBuilder(values))
}
