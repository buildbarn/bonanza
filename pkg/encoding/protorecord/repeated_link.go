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
// construction. Lists of links can only be stored in fields of records,
// where lists holding a single link are stored as if the field were
// singular. It is part of Embeddable.
func (r RepeatedLink[T]) embed(links *embeddedMessage, flags PayloadFlags) Built[[]byte] {
	layout := FieldLayoutPackedScalarsOrLinks
	if r.single {
		layout = FieldLayoutLinkOrMessageWithLinks
	}
	return embedRegion(r.list.region, links, flags, layout)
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

func (b *linkListBuilder[T]) ComputeSize() (uint32, PayloadFlags) {
	return ComputePackedSizeBytes(len(b.values), LinkSizeBytes), LinkFlags
}

func (b *linkListBuilder[T]) AppendTo(dst []byte) []byte {
	dst = AppendPackedHeader(dst, len(b.values), LinkSizeBytes, true)
	for _, value := range b.values {
		dst = AppendLink(dst, int(*value))
	}
	return dst
}

// linkBuilder is a PayloadBuilder for a single link, whose index is
// only read when it is marshaled.
type linkBuilder[T Link] struct {
	value *T
}

func (linkBuilder[T]) ComputeSize() (uint32, PayloadFlags) {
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
	switch len(values) {
	case 0:
		return Built[RepeatedLink[T]]{}
	case 1:
		// Lists holding a single link are stored as if the
		// field were singular. As linkBuilder only holds a
		// pointer, it can be stored in an interface without
		// requiring an allocation.
		return Built[RepeatedLink[T]]{
			payload: linkBuilder[T]{value: values[0]},
			span:    span{length: LinkSizeBytes},
			flags:   LinkFlags,
			layout:  FieldLayoutLinkOrMessageWithLinks,
		}
	default:
		return buildList[RepeatedLink[T]](&linkListBuilder[T]{values: values}, FieldLayoutPackedScalarsOrLinks)
	}
}
