package protorecord

import (
	"fmt"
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
// construction. Lists of scalar values can only be stored in fields of
// records, where lists holding a single value are stored as if the
// field were singular. Either way, the list can be copied verbatim. It
// is part of Embeddable.
func (p packedValues) embed(links *embeddedMessage, flags PayloadFlags) Built[[]byte] {
	if p.single {
		return embedScalarValue(p.list.region)
	}
	return newVerbatimPayload(p.list.region, flags, FieldLayoutPackedScalarsOrLinks)
}

// embedScalarValue returns a payload for copying a single scalar value
// into a message under construction, given its marshaled form as it is
// stored if the field is singular.
func embedScalarValue(value Region) Built[[]byte] {
	if value.span.length == 0 {
		// The value may not be backed by a Buffer. Use a
		// payload that is non-nil, so that the field is set.
		return Built[[]byte]{
			payload: emptyMessage{},
		}
	}
	return newVerbatimPayload(value, 0, FieldLayoutValueWithoutLinks)
}

// packedBuilder is a PayloadBuilder for a list of scalar values,
// stored in the packed layout.
type packedBuilder[T any] struct {
	values         []T
	valueSizeBytes int
	appendPadded   func(dst []byte, v T, sizeBytes int) []byte
}

// newPackedBuilder creates a packedBuilder for a list of scalar values,
// given functions that compute the minimum width of each value, and
// append values padded to a given width.
func newPackedBuilder[T any](values []T, sizeBytes func(v T) int, appendPadded func(dst []byte, v T, sizeBytes int) []byte) *packedBuilder[T] {
	b := &packedBuilder[T]{
		values:         values,
		valueSizeBytes: 1,
		appendPadded:   appendPadded,
	}
	for _, v := range values {
		b.valueSizeBytes = max(b.valueSizeBytes, sizeBytes(v))
	}
	return b
}

func (b *packedBuilder[T]) ComputeSize() (uint32, PayloadFlags) {
	return ComputePackedSizeBytes(len(b.values), b.valueSizeBytes), 0
}

func (b *packedBuilder[T]) AppendTo(dst []byte) []byte {
	dst = AppendPackedHeader(dst, len(b.values), b.valueSizeBytes, false)
	for _, v := range b.values {
		dst = b.appendPadded(dst, v, b.valueSizeBytes)
	}
	return dst
}

// singleScalarBuilder is a PayloadBuilder for a single scalar value,
// stored as if the field were singular.
type singleScalarBuilder[T any] struct {
	value        T
	sizeBytes    int
	appendPadded func(dst []byte, v T, sizeBytes int) []byte
}

func (b *singleScalarBuilder[T]) ComputeSize() (uint32, PayloadFlags) {
	return uint32(b.sizeBytes), 0
}

func (b *singleScalarBuilder[T]) AppendTo(dst []byte) []byte {
	return b.appendPadded(dst, b.value, b.sizeBytes)
}

// buildPacked converts a list of scalar values into a payload, so that
// it can be stored in a repeated field of a message under construction.
// If the list is empty, the returned value is unset, meaning that
// repeated fields set to it are cleared.
func buildPacked[TList, T any](values []T, sizeBytes func(v T) int, appendPadded func(dst []byte, v T, sizeBytes int) []byte) Built[TList] {
	switch len(values) {
	case 0:
		return Built[TList]{}
	case 1:
		// Lists holding a single value are stored as if the
		// field were singular.
		v := values[0]
		valueSizeBytes := sizeBytes(v)
		var payload PayloadBuilder = emptyMessage{}
		if valueSizeBytes > 0 {
			payload = &singleScalarBuilder[T]{
				value:        v,
				sizeBytes:    valueSizeBytes,
				appendPadded: appendPadded,
			}
		}
		return Built[TList]{
			payload: payload,
			span:    span{length: uint32(valueSizeBytes)},
		}
	default:
		return buildList[TList](newPackedBuilder(values, sizeBytes, appendPadded), FieldLayoutPackedScalarsOrLinks)
	}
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
