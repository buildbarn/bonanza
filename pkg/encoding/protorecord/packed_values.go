package protorecord

import (
	"fmt"
	"slices"
)

// packedValues provides access to the values of a repeated field whose
// values are stored in the packed layout, such as repeated integer,
// enumeration and floating point fields. Fields holding a single value
// store it as if the field were singular. Fields holding two or more
// values store them in the packed layout (see AppendPackedHeader).
// Lists that are not stored in a field always use the packed layout.
//
// It is embedded into the types that provide access to these fields.
// Values are only decoded when accessed. This means that unlike a
// slice, these types do not require any memory to be allocated in
// proportion to the number of values. All values can be accessed in
// constant time.
type packedValues struct {
	// The values, stored in the packed layout. If single is set,
	// the field instead contains a single value, whose marshaled
	// form is the data contained in the region of the list. The
	// region is also used to cache the slice returned by
	// ToSlice().
	list   PackedList
	single bool
}

// newPackedValuesFromValidatedField creates a packedValues that
// provides access to the values of a repeated scalar field contained in
// a validated record.
func newPackedValuesFromValidatedField(m Message, num FieldNumber) packedValues {
	payload, layout, ok := GetRecordFieldWithLayout(m.region, num)
	switch {
	case !ok:
		return packedValues{}
	case layout == FieldLayoutPackedScalarsOrLinks:
		return packedValues{list: readPacked(payload)}
	default:
		return packedValues{
			list:   PackedList{region: payload},
			single: true,
		}
	}
}

// newValidatedPackedValues creates a packedValues that provides access
// to the values of a packed list that has already been validated.
func newValidatedPackedValues(r Region) packedValues {
	return packedValues{list: readPacked(r)}
}

// Len returns the number of values.
func (p packedValues) Len() int {
	if p.single {
		return 1
	}
	return p.list.count
}

// IsEmpty returns true if the list does not contain any values.
func (p packedValues) IsEmpty() bool {
	return p.Len() == 0
}

// value returns the marshaled form of the value at a given index.
func (p packedValues) value(index int) []byte {
	if p.single {
		if index != 0 {
			panic(fmt.Sprintf("index %d out of range with length 1", index))
		}
		return p.list.region.Raw()
	}
	return p.list.At(index)
}

// IsSet returns whether the list contains any values. Lists are stored
// in repeated fields, which are absent if they don't contain any
// values.
func (p packedValues) IsSet() bool {
	return !p.IsEmpty()
}

// Raw returns the marshaled form of the list. If the list was obtained
// from a repeated field holding a single value, this is the marshaled
// form of the value. If the list is empty, nil is returned.
func (p packedValues) Raw() []byte {
	switch {
	case p.single:
		// Values may be stored using zero bytes. Return a
		// non-nil slice, so that the value is not mistaken for
		// an absent field.
		if value := p.list.region.Raw(); value != nil {
			return value
		}
		return []byte{}
	case p.list.count == 0:
		return nil
	default:
		return p.list.region.Raw()
	}
}

// ContainsLinks returns false, as scalar values are never links.
func (packedValues) ContainsLinks() bool {
	return false
}

// HasUnknownFields returns false, as scalar values don't have any
// fields.
func (packedValues) HasUnknownFields() bool {
	return false
}

// AppendLinkSlots returns dst as is, as scalar values are never links.
func (packedValues) AppendLinkSlots(dst []LinkSlot, offset int) []LinkSlot {
	return dst
}

// embed returns a payload for copying the list into a message under
// construction. It is part of Embeddable.
func (p packedValues) embed(links *embeddedMessage, flags PayloadFlags) Built[[]byte] {
	if links == nil && !p.single && p.list.count > 1 {
		// Lists holding multiple values are stored identically
		// regardless of whether they are the value of a field,
		// meaning they can be copied verbatim.
		return newVerbatimPayload(p.list.region, flags, FieldLayoutPackedScalarsOrLinks)
	}
	return buildFieldEncoder[[]byte](p.embedList(setEmbeddedData(links, p.Raw(), flags)))
}

// embedList returns a payload for copying the list into a message
// under construction, given its marshaled form. Lists holding a single
// value are stored as if the field were singular if they are the value
// of a field, and in the packed layout otherwise.
func (p packedValues) embedList(e *embeddedMessage) *embeddedList {
	switch {
	case p.single:
		// Values in packed lists take at least one byte, while
		// singular fields store zero values as zero bytes.
		prefix := AppendPackedHeader(nil, 1, max(len(e.data), 1), false)
		if len(e.data) == 0 {
			prefix = append(prefix, 0)
		}
		return &embeddedList{
			list: &embeddedMessage{
				prefix: prefix,
				data:   e.data,
			},
			field:       e,
			fieldLayout: FieldLayoutValueWithoutLinks,
		}
	case p.list.count == 1:
		// Values whose bytes are all zero need to be stored as
		// zero bytes if the field is singular.
		field := &embeddedMessage{}
		if slices.ContainsFunc(p.list.At(0), func(b byte) bool { return b != 0 }) {
			field = e.nested(span{
				offset: packedHeaderSizeBytes,
				length: uint32(p.list.valueSizeBytes),
			}, 0)
		}
		return &embeddedList{
			list:        e,
			field:       field,
			fieldLayout: FieldLayoutValueWithoutLinks,
		}
	default:
		return &embeddedList{
			list:        e,
			field:       e,
			fieldLayout: FieldLayoutPackedScalarsOrLinks,
		}
	}
}

// packedBuilder is a PayloadBuilder for a list of scalar values,
// stored in the packed layout.
type packedBuilder[T any] struct {
	values         []T
	valueSizeBytes int
	sizeBytes      func(v T) int
	appendPadded   func(dst []byte, v T, sizeBytes int) []byte
}

// newPackedBuilder creates a packedBuilder for a list of scalar values,
// given functions that compute the minimum width of each value, and
// append values padded to a given width.
func newPackedBuilder[T any](values []T, sizeBytes func(v T) int, appendPadded func(dst []byte, v T, sizeBytes int) []byte) *packedBuilder[T] {
	b := &packedBuilder[T]{
		values:         values,
		valueSizeBytes: 1,
		sizeBytes:      sizeBytes,
		appendPadded:   appendPadded,
	}
	for _, v := range values {
		b.valueSizeBytes = max(b.valueSizeBytes, sizeBytes(v))
	}
	return b
}

func (b *packedBuilder[T]) ComputeSize() (int, PayloadFlags) {
	return ComputePackedSizeBytes(len(b.values), b.valueSizeBytes), 0
}

func (b *packedBuilder[T]) AppendTo(dst []byte) []byte {
	dst = AppendPackedHeader(dst, len(b.values), b.valueSizeBytes, false)
	for _, v := range b.values {
		dst = b.appendPadded(dst, v, b.valueSizeBytes)
	}
	return dst
}

// fieldEncoding returns how the list is stored if it is the value of a
// repeated field. A list holding a single value is stored as if the
// field were singular.
func (b *packedBuilder[T]) fieldEncoding() fieldEncoding {
	if len(b.values) == 1 {
		v := b.values[0]
		value := bytesBuilder(b.appendPadded(nil, v, b.sizeBytes(v)))
		return fieldEncoding{
			payload:   value,
			sizeBytes: len(value),
			layout:    FieldLayoutValueWithoutLinks,
		}
	}
	sizeBytes, _ := b.ComputeSize()
	return fieldEncoding{
		payload:   b,
		sizeBytes: sizeBytes,
		layout:    FieldLayoutPackedScalarsOrLinks,
	}
}

// buildPacked converts a list of scalar values into a payload, so that
// it can be stored in a repeated field of a message under construction.
// If the list is empty, the returned value is unset, meaning that
// repeated fields set to it are cleared.
func buildPacked[TList, T any](values []T, sizeBytes func(v T) int, appendPadded func(dst []byte, v T, sizeBytes int) []byte) Built[TList] {
	if len(values) == 0 {
		return Built[TList]{}
	}
	return buildFieldEncoder[TList](newPackedBuilder(values, sizeBytes, appendPadded))
}

// packedToSlice returns all values of a list as a slice, given a
// function to access them by index. The slice is cached in the Buffer
// containing the list. If the list is empty, nil is returned.
func packedToSlice[T any](r Region, n int, at func(int) T) []T {
	if n == 0 {
		return nil
	}
	return cachedSlice(r, func() []T {
		values := make([]T, 0, n)
		for i := range n {
			values = append(values, at(i))
		}
		return values
	})
}
