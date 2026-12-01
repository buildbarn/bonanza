package spill

import (
	"iter"
	"math/bits"
)

// maximumFields is the maximum number of fields that may be provided
// to Build(), as sets of fields are stored as bit masks.
const maximumFields = 64

// fieldSet is a set of fields provided to Build(), where bit i
// corresponds to the i-th field.
type fieldSet uint64

// allFields returns a set containing the first n fields.
func allFields(n int) fieldSet {
	return fieldSet(^uint64(0) >> (maximumFields - n))
}

func (s fieldSet) contains(i int) bool {
	return s&(1<<i) != 0
}

// count returns the number of fields contained in the set.
func (s fieldSet) count() int {
	return bits.OnesCount64(uint64(s))
}

// first returns a set containing only the field with the lowest index
// contained in the set.
func (s fieldSet) first() fieldSet {
	return s & -s
}

// last returns a set containing only the field with the highest index
// contained in the set.
func (s fieldSet) last() fieldSet {
	if s == 0 {
		return 0
	}
	return 1 << (maximumFields - 1 - bits.LeadingZeros64(uint64(s)))
}

// split the set into subsets of consecutive fields. Each element of
// starts denotes the field at which a subset starts. The first field
// in the set is expected to be contained in starts.
func (s fieldSet) split(starts fieldSet) iter.Seq[fieldSet] {
	return func(yield func(fieldSet) bool) {
		for starts != 0 {
			starts &= starts - 1
			subset := s & (starts.first() - 1)
			if !yield(subset) {
				return
			}
			s &^= subset
		}
	}
}

// indices returns the indices of the fields contained in the set, in
// increasing order.
func (s fieldSet) indices() iter.Seq[int] {
	return func(yield func(int) bool) {
		for s != 0 {
			if !yield(bits.TrailingZeros64(uint64(s))) {
				return
			}
			s &= s - 1
		}
	}
}
