package protorecord

import (
	"fmt"
	"iter"
)

// repeatedList provides access to the elements of a list stored in the
// list layout, or of a repeated field whose elements are stored in the
// list layout. It is embedded into the types that provide access to
// repeated message, string and bytes fields.
type repeatedList struct {
	// The elements, stored in the list layout. If single is set,
	// the RepeatedMessage instead contains a single element, whose
	// region is the region of the list. This is the case for
	// repeated fields holding a single element, as these are stored
	// as if the field were singular.
	list           List
	single         bool
	singleHasLinks bool
}

// newValidatedRepeatedList creates a repeatedList that provides access
// to the elements of a list that has already been validated.
func newValidatedRepeatedList(r Region) repeatedList {
	return repeatedList{list: NewValidatedList(r)}
}

// newRepeatedListFromValidatedField creates a repeatedList that
// provides access to the elements of a repeated field contained in a
// validated record.
func newRepeatedListFromValidatedField(m Message, num FieldNumber) repeatedList {
	payload, layout, ok := GetRecordFieldWithLayout(m.region, num)
	switch {
	case !ok:
		return repeatedList{}
	case layout == FieldLayoutListOfFlaggedElements:
		return newValidatedRepeatedList(payload)
	default:
		return repeatedList{
			list:           List{region: payload},
			single:         true,
			singleHasLinks: layout == FieldLayoutLinkOrMessageWithLinks,
		}
	}
}

// element returns the payload of the element at a given index.
func (r repeatedList) element(index int) Region {
	if r.single {
		if index != 0 {
			panic(fmt.Sprintf("index %d out of range with length 1", index))
		}
		return r.list.region
	}
	if index < 0 || index >= r.list.count {
		panic(fmt.Sprintf("index %d out of range with length %d", index, r.list.count))
	}
	return r.list.At(index)
}

// elementHasLinks returns whether the element at a given index is
// flagged as containing links.
func (r repeatedList) elementHasLinks(index int) bool {
	if r.single {
		return r.singleHasLinks
	}
	return r.list.elementHasLinks(index)
}

// elementStart returns the offset at which the element at a given index
// starts, relative to the start of the list.
func (r repeatedList) elementStart(index int) int {
	if r.single {
		return 0
	}
	return r.list.elementStart(index)
}

// Len returns the number of elements.
func (r repeatedList) Len() int {
	if r.single {
		return 1
	}
	return r.list.count
}

// IsEmpty returns true if the list does not contain any elements.
func (r repeatedList) IsEmpty() bool {
	return r.Len() == 0
}

// IsSet returns whether the list contains any elements. Lists are
// stored in repeated fields, which are absent if they don't contain any
// elements.
func (r repeatedList) IsSet() bool {
	return !r.IsEmpty()
}

// Raw returns the marshaled form of the list. If the list was obtained
// from a repeated field holding a single element, this is the marshaled
// form of the element. If the list is empty, nil is
// returned.
func (r repeatedList) Raw() []byte {
	if r.IsEmpty() {
		return nil
	}
	return r.list.region.Raw()
}

// embed returns a payload for copying the list into a message under
// construction. It is part of Embeddable.
func (r repeatedList) embed(links *embeddedMessage, flags PayloadFlags) Built[[]byte] {
	if links == nil && !r.single && r.list.count > 1 {
		// Lists holding multiple elements are stored
		// identically regardless of whether they are the value
		// of a field, meaning they can be copied verbatim.
		return newVerbatimPayload(r.list.region, flags, FieldLayoutListOfFlaggedElements)
	}
	return buildFieldEncoder[[]byte](r.embedList(setEmbeddedData(links, r.Raw(), flags)))
}

// embedList returns a payload for copying the list into a message
// under construction, given its marshaled form. Lists holding a single
// element are stored as if the field were singular if they are the
// value of a field, and in the list layout otherwise.
func (r repeatedList) embedList(e *embeddedMessage) *embeddedList {
	switch {
	case r.single:
		header := AppendListHeader(nil, 1, len(e.data), func(int) int { return len(e.data) }, func(int) bool { return r.singleHasLinks })
		return &embeddedList{
			list: &embeddedMessage{
				prefix: header,
				data:   e.data,
				slots:  e.slots,
				flags:  e.flags,
			},
			field:       e,
			fieldLayout: fieldLayoutForFlags(e.flags),
		}
	case r.list.count == 1:
		flags := e.flags
		if !r.list.elementHasLinks(0) {
			flags &^= PayloadContainsLinks
		}
		return &embeddedList{
			list:        e,
			field:       e.nested(r.list.elementSpan(0), flags),
			fieldLayout: fieldLayoutForFlags(flags),
		}
	default:
		return &embeddedList{
			list:        e,
			field:       e,
			fieldLayout: FieldLayoutListOfFlaggedElements,
		}
	}
}

// allElements returns an iterator over the elements of a list and
// their indices, given a function to access them by index.
func allElements[T any](n int, at func(int) T) iter.Seq2[int, T] {
	return func(yield func(int, T) bool) {
		for i := range n {
			if !yield(i, at(i)) {
				return
			}
		}
	}
}

// elementValues returns an iterator over the elements of a list, given
// a function to access them by index.
func elementValues[T any](n int, at func(int) T) iter.Seq[T] {
	return func(yield func(T) bool) {
		for i := range n {
			if !yield(at(i)) {
				return
			}
		}
	}
}
