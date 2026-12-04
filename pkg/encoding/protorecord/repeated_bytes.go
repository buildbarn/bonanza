package protorecord

import (
	"iter"
)

// RepeatedBytes provides read-only access to the values of a repeated
// bytes field. The values are not copied, meaning that they refer to
// the data of the message from which the field was obtained, and must
// not be modified.
//
// Values are only decoded when accessed. This means that unlike a slice
// of byte sequences, a RepeatedBytes does not require any memory to be
// allocated in proportion to the number of values. It can also be
// copied to other messages as a whole using NewEmbedded().
type RepeatedBytes struct {
	repeatedList
}

var _ repeated[[]byte] = RepeatedBytes{}

// NewRepeatedBytesFromValidatedField creates a RepeatedBytes that
// provides access to the values of a repeated bytes field contained in
// a validated record. It is used by generated code.
func NewRepeatedBytesFromValidatedField(m Message, num FieldNumber) RepeatedBytes {
	return RepeatedBytes{repeatedList: newRepeatedListFromValidatedField(m, num)}
}

// FromValidatedRegion creates a RepeatedBytes that provides access to
// the values of a list of byte sequences stored in the list layout that
// has already been validated.
func (RepeatedBytes) FromValidatedRegion(r Region) RepeatedBytes {
	return RepeatedBytes{repeatedList: newValidatedRepeatedList(r)}
}

// At returns the value at a given index.
func (r RepeatedBytes) At(index int) []byte {
	return r.element(index).Raw()
}

// All returns an iterator over all values and their indices.
func (r RepeatedBytes) All() iter.Seq2[int, []byte] {
	return allElements(r.Len(), r.At)
}

// Values returns an iterator over all values.
func (r RepeatedBytes) Values() iter.Seq[[]byte] {
	return elementValues(r.Len(), r.At)
}

// ToSlice returns all values as a slice, which is cached in the Buffer
// containing the list and must not be modified. If the list is empty,
// nil is returned.
func (r RepeatedBytes) ToSlice() [][]byte {
	if r.IsEmpty() {
		return nil
	}
	return cachedSlice(r.list.region, func() [][]byte {
		values := make([][]byte, 0, r.Len())
		for value := range r.Values() {
			values = append(values, value)
		}
		return values
	})
}

// ContainsLinks returns false, as byte sequences cannot contain links.
func (RepeatedBytes) ContainsLinks() bool {
	return false
}

// HasUnknownFields returns false, as byte sequences do not have fields.
func (RepeatedBytes) HasUnknownFields() bool {
	return false
}

// AppendLinkSlots returns the provided slots as is, as byte sequences
// cannot contain links.
func (RepeatedBytes) AppendLinkSlots(dst []LinkSlot, offset int) []LinkSlot {
	return dst
}

// BuildRepeatedBytes builds the value of a repeated bytes field. If no
// values are provided, the returned value is unset, causing the field
// to be cleared.
func BuildRepeatedBytes(values ...[]byte) Built[RepeatedBytes] {
	if len(values) == 0 {
		return Built[RepeatedBytes]{}
	}
	elements := make([]Built[[]byte], 0, len(values))
	for _, value := range values {
		elements = append(elements, BuildPayload[[]byte](bytesBuilder(value)))
	}
	return buildFieldEncoder[RepeatedBytes](newListBuilder(elements))
}
