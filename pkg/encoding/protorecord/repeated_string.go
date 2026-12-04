package protorecord

import (
	"iter"
)

// RepeatedString provides read-only access to the values of a repeated
// string field. The values are not copied, meaning that they refer to
// the data of the message from which the field was obtained.
//
// Values are only decoded when accessed. This means that unlike a slice
// of strings, a RepeatedString does not require any memory to be
// allocated in proportion to the number of values. It can also be
// copied to other messages as a whole using NewEmbedded().
type RepeatedString struct {
	repeatedList
}

var _ repeated[string] = RepeatedString{}

// NewRepeatedStringFromValidatedField creates a RepeatedString that
// provides access to the values of a repeated string field contained
// in a validated record. It is used by generated code.
func NewRepeatedStringFromValidatedField(m Message, num FieldNumber) RepeatedString {
	return RepeatedString{repeatedList: newRepeatedListFromValidatedField(m, num)}
}

// FromValidatedRegion creates a RepeatedString that provides access to
// the values of a list of strings stored in the list layout that has
// already been validated.
func (RepeatedString) FromValidatedRegion(r Region) RepeatedString {
	return RepeatedString{repeatedList: newValidatedRepeatedList(r)}
}

// At returns the value at a given index.
func (r RepeatedString) At(index int) string {
	return bytesToString(r.element(index).Raw())
}

// All returns an iterator over all values and their indices.
func (r RepeatedString) All() iter.Seq2[int, string] {
	return allElements(r.Len(), r.At)
}

// Values returns an iterator over all values.
func (r RepeatedString) Values() iter.Seq[string] {
	return elementValues(r.Len(), r.At)
}

// ToSlice returns all values as a slice, which is cached in the Buffer
// containing the list and must not be modified. If the list is empty,
// nil is returned.
func (r RepeatedString) ToSlice() []string {
	if r.IsEmpty() {
		return nil
	}
	return cachedSlice(r.list.region, func() []string {
		values := make([]string, 0, r.Len())
		for value := range r.Values() {
			values = append(values, value)
		}
		return values
	})
}

// ContainsLinks returns false, as strings cannot contain links.
func (RepeatedString) ContainsLinks() bool {
	return false
}

// HasUnknownFields returns false, as strings do not have fields.
func (RepeatedString) HasUnknownFields() bool {
	return false
}

// AppendLinkSlots returns the provided slots as is, as strings cannot
// contain links.
func (RepeatedString) AppendLinkSlots(dst []LinkSlot, offset int) []LinkSlot {
	return dst
}

// stringBuilder is a PayloadBuilder for the value of a string.
type stringBuilder string

func (b stringBuilder) ComputeSize() (int, PayloadFlags) {
	return len(b), 0
}

func (b stringBuilder) AppendTo(dst []byte) []byte {
	return append(dst, b...)
}

// BuildRepeatedString builds the value of a repeated string field. If
// no values are provided, the returned value is unset, causing the
// field to be cleared.
func BuildRepeatedString(values ...string) Built[RepeatedString] {
	if len(values) == 0 {
		return Built[RepeatedString]{}
	}
	elements := make([]Built[[]byte], 0, len(values))
	for _, value := range values {
		elements = append(elements, BuildPayload[[]byte](stringBuilder(value)))
	}
	return buildFieldEncoder[RepeatedString](newListBuilder(elements))
}
