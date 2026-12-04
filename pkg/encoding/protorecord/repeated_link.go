package protorecord

import (
	"iter"
)

// RepeatedLink provides read-only access to the values of a repeated
// field whose elements are links, such as repeated
// bonanza.model.core.Reference fields.
//
// Fields holding a single link store it as if the field were singular.
// Fields holding two or more links store them in the packed layout,
// having stride zero. Lists that are not stored in a field always use
// the packed layout. Lists can be built using BuildRepeatedLink(), or
// be copied from views using NewEmbedded().
type RepeatedLink[T Link] struct {
	packedValues
}

var (
	_ repeated[int] = RepeatedLink[int]{}
	_ Embeddable    = RepeatedLink[int]{}
)

// NewRepeatedLinkFromValidatedField creates a RepeatedLink that
// provides access to the values of a repeated link field contained in
// a validated record. It is used by generated code.
func NewRepeatedLinkFromValidatedField[T Link](m Message, num FieldNumber) RepeatedLink[T] {
	return RepeatedLink[T]{packedValues: newPackedValuesFromValidatedField(m, num)}
}

// FromValidatedRegion creates a RepeatedLink that provides access to
// the links of a packed list that has already been validated. This
// allows lists that have been built to be converted to views using
// ToView().
func (RepeatedLink[T]) FromValidatedRegion(r Region) RepeatedLink[T] {
	return RepeatedLink[T]{packedValues: newValidatedPackedValues(r)}
}

// ContainsLinks returns true if the list contains any links.
func (r RepeatedLink[T]) ContainsLinks() bool {
	return !r.IsEmpty()
}

// AppendLinkSlots appends the locations of the indices of all links in
// the list, given the offset of the list's marshaled form (see Raw())
// relative to the start of the enclosing object.
func (r RepeatedLink[T]) AppendLinkSlots(dst []LinkSlot, offset int) []LinkSlot {
	if r.single {
		return append(dst, LinkSlot{Offset: offset, Index: decodeLink(r.list.region.Raw())})
	}
	for i := range r.list.count {
		dst = append(dst, LinkSlot{
			Offset: offset + packedHeaderSizeBytes + i*LinkSizeBytes,
			Index:  decodeLink(r.list.At(i)),
		})
	}
	return dst
}

// embed returns a payload for copying the list into a message under
// construction. It is part of Embeddable.
func (r RepeatedLink[T]) embed(links *embeddedMessage, flags PayloadFlags) Built[[]byte] {
	return buildFieldEncoder[[]byte](r.embedList(setEmbeddedData(links, r.Raw(), flags)))
}

// embedList returns a payload for copying the list into a message
// under construction, given its marshaled form. Lists holding a single
// link are stored as if the field were singular if they are the value
// of a field, and in the packed layout otherwise.
func (r RepeatedLink[T]) embedList(e *embeddedMessage) *embeddedList {
	switch {
	case r.single:
		return &embeddedList{
			list: &embeddedMessage{
				prefix: AppendPackedHeader(nil, 1, LinkSizeBytes, true),
				data:   e.data,
				slots:  e.slots,
				flags:  e.flags,
			},
			field:       e,
			fieldLayout: FieldLayoutLinkOrMessageWithLinks,
		}
	case r.list.count == 1:
		return &embeddedList{
			list: e,
			field: e.nested(span{
				offset: packedHeaderSizeBytes,
				length: LinkSizeBytes,
			}, e.flags),
			fieldLayout: FieldLayoutLinkOrMessageWithLinks,
		}
	default:
		return &embeddedList{
			list:        e,
			field:       e,
			fieldLayout: FieldLayoutPackedScalarsOrLinks,
		}
	}
}

// At returns the value at a given index.
func (r RepeatedLink[T]) At(index int) T {
	return T(decodeLink(r.value(index)))
}

// All returns an iterator over all values and their indices.
func (r RepeatedLink[T]) All() iter.Seq2[int, T] {
	return allElements(r.Len(), r.At)
}

// Values returns an iterator over all values.
func (r RepeatedLink[T]) Values() iter.Seq[T] {
	return elementValues(r.Len(), r.At)
}

// ToSlice returns all values as a slice, which is cached in the Buffer
// containing the list and must not be modified. If the list is empty,
// nil is returned.
func (r RepeatedLink[T]) ToSlice() []T {
	return packedToSlice(r.list.region, r.Len(), r.At)
}

// linkListBuilder is a PayloadBuilder for a list of links, stored in
// the packed layout. The indices of the links are only read when the
// list is marshaled.
type linkListBuilder[T Link] struct {
	values []*T
}

func (b *linkListBuilder[T]) ComputeSize() (int, PayloadFlags) {
	return ComputePackedSizeBytes(len(b.values), LinkSizeBytes), LinkFlags
}

func (b *linkListBuilder[T]) AppendTo(dst []byte) []byte {
	dst = AppendPackedHeader(dst, len(b.values), LinkSizeBytes, true)
	for _, value := range b.values {
		dst = AppendLink(dst, int(*value))
	}
	return dst
}

// fieldEncoding returns how the list is stored if it is the value of a
// repeated field. A list holding a single link is stored as if the
// field were singular.
func (b *linkListBuilder[T]) fieldEncoding() fieldEncoding {
	if len(b.values) == 1 {
		return fieldEncoding{
			payload:   linkBuilder[T]{value: b.values[0]},
			sizeBytes: LinkSizeBytes,
			layout:    FieldLayoutLinkOrMessageWithLinks,
		}
	}
	sizeBytes, _ := b.ComputeSize()
	return fieldEncoding{
		payload:   b,
		sizeBytes: sizeBytes,
		layout:    FieldLayoutPackedScalarsOrLinks,
	}
}

// linkBuilder is a PayloadBuilder for a single link, whose index is
// only read when it is marshaled.
type linkBuilder[T Link] struct {
	value *T
}

func (linkBuilder[T]) ComputeSize() (int, PayloadFlags) {
	return LinkSizeBytes, LinkFlags
}

func (b linkBuilder[T]) AppendTo(dst []byte) []byte {
	return AppendLink(dst, int(*b.value))
}

// BuildRepeatedLink builds the value of a repeated link field. Neither
// the slice nor the indices are copied, as they are only read when the
// message is marshaled. This permits indices to be assigned after the
// list is built, but also means that modifying them afterwards affects
// the marshaled message. If no values are provided, the returned value
// is unset, causing the field to be cleared.
func BuildRepeatedLink[T Link](values ...*T) Built[RepeatedLink[T]] {
	if len(values) == 0 {
		return Built[RepeatedLink[T]]{}
	}
	return buildFieldEncoder[RepeatedLink[T]](&linkListBuilder[T]{values: values})
}
