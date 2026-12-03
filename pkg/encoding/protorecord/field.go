package protorecord

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Repeated fields of records are stored in a form that depends on the
// number of values they hold:
//
//   - A field holding no values is absent.
//   - A field holding a single value is stored as if the field were
//     singular, having link kind LinkKindNone or
//     LinkKindSingle.
//   - A field holding two or more strings, byte sequences or messages
//     is stored in the list layout, having link kind
//     LinkKindList.
//   - A field holding two or more other scalar values is stored in the
//     packed layout, having link kind LinkKindPacked.
//
// This ensures that every value has exactly one encoding, and that a
// field holding a single value is encoded identically to its singular
// counterpart. Fields can therefore be changed from singular to
// repeated. Singular fields accept values stored in the list or packed
// layout as well, in which case the last value is used. This permits
// changing fields from repeated to singular, as is the case for the
// Protobuf wire format.

var (
	errSingletonList   = errors.New("list contains fewer than two elements, meaning it should have been stored as a single element")
	errSingletonPacked = errors.New("packed list contains fewer than two values, meaning it should have been stored as a single value")
)

// GetRecordFieldOfKind returns the region and link kind of the payload
// of a field contained in a validated record. The boolean return value
// indicates whether the field is present.
func GetRecordFieldOfKind(r Region, num FieldNumber) (Region, LinkKind, bool) {
	b := r.Raw()
	if len(b) == 0 {
		return Region{}, LinkKindNone, false
	}
	h := readRecordHeader(b)
	i, ok := h.fieldIndex(num)
	if !ok {
		return Region{}, LinkKindNone, false
	}
	return r.nested(h.fieldSpan(b, i)), h.fieldKind(b, i), true
}

// GetRecordSingularField returns the payload of a singular field
// holding a scalar value contained in a validated record. If the field
// holds multiple values, as it was written using a schema in which the
// field is repeated, the last value is returned.
func GetRecordSingularField(r Region, num FieldNumber) ([]byte, bool) {
	payload, kind, ok := GetRecordFieldOfKind(r, num)
	switch kind {
	case LinkKindList:
		l := NewValidatedList(payload)
		return l.At(l.count - 1).Raw(), true
	case LinkKindPacked:
		p := readPacked(payload.Raw())
		return p.At(p.count - 1), true
	default:
		return payload.Raw(), ok
	}
}

// ValidateFieldElements validates the payload of a field holding one
// or more strings, byte sequences or messages, calling a function to
// validate each of them. It is used by generated code for both
// singular and repeated fields.
func ValidateFieldElements(payload Region, kind LinkKind, validateElement func(index int, element Region, hasLinks bool) error) error {
	switch kind {
	case LinkKindNone, LinkKindSingle:
		return validateElement(0, payload, kind == LinkKindSingle)
	case LinkKindList:
		l, err := ParseList(payload)
		if err != nil {
			return err
		}
		if l.count < 2 {
			return errSingletonList
		}
		for i := range l.count {
			if err := validateElement(i, l.At(i), l.elementHasLinks(i)); err != nil {
				return fmt.Errorf("element %d: %w", i, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("field has link kind %d, while a single element or a list was expected", kind)
	}
}

// ValidatePackedField validates the payload of a field holding one or
// more scalar values, other than strings and byte sequences. A single
// value is validated using validateSingle, while values contained in a
// packed list are validated using validatePacked. It is used by
// generated code for both singular and repeated fields.
func ValidatePackedField(payload []byte, kind LinkKind, width PackedWidth, validateSingle, validatePacked func([]byte) error) error {
	switch kind {
	case LinkKindNone:
		return validateSingle(payload)
	case LinkKindPacked:
		p, err := ParsePacked(payload, width)
		if err != nil {
			return err
		}
		if p.count < 2 {
			return errSingletonPacked
		}
		for i := range p.count {
			if err := validatePacked(p.At(i)); err != nil {
				return fmt.Errorf("value %d: %w", i, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("field has link kind %d, while a single value or a packed list was expected", kind)
	}
}

// NewRepeatedMessageFromValidatedField creates a RepeatedMessage that
// provides access to the elements of a repeated message field contained
// in a validated record. It is used by generated code.
func NewRepeatedMessageFromValidatedField[T RepeatedMessageElement[T]](m Message, num FieldNumber) RepeatedMessage[T] {
	payload, kind, ok := GetRecordFieldOfKind(m.region, num)
	switch {
	case !ok:
		return RepeatedMessage[T]{}
	case kind == LinkKindList:
		return newRepeatedMessageFromValidatedList[T](payload)
	default:
		return RepeatedMessage[T]{
			list:           List{region: payload},
			single:         true,
			singleHasLinks: kind == LinkKindSingle,
		}
	}
}

// GetValidatedFieldElements converts the elements of a repeated field
// holding strings or byte sequences contained in a validated record. It
// is used by generated code.
func GetValidatedFieldElements[T any](r Region, num FieldNumber, convert func([]byte) T) []T {
	payload, kind, ok := GetRecordFieldOfKind(r, num)
	switch {
	case !ok:
		return nil
	case kind == LinkKindList:
		l := NewValidatedList(payload)
		elements := make([]T, 0, l.count)
		for i := range l.count {
			elements = append(elements, convert(l.At(i).Raw()))
		}
		return elements
	default:
		return []T{convert(payload.Raw())}
	}
}

// DecodePackedField decodes the values of a repeated scalar field
// contained in a validated record. It is used by generated code.
func DecodePackedField[T any](r Region, num FieldNumber, decode func([]byte) T) []T {
	payload, kind, ok := GetRecordFieldOfKind(r, num)
	switch {
	case !ok:
		return nil
	case kind == LinkKindPacked:
		return DecodePacked(payload.Raw(), decode)
	default:
		return []T{decode(payload.Raw())}
	}
}

// The encoding of sets of links (messages having option
// bonanza.encoding.protorecord.link_set) in the record layout follows the same
// rules as repeated fields: an empty set is stored as zero bytes, a set
// containing a single link is stored as a plain 4-byte index, and
// larger sets are stored as packed lists of indices.

// ValidateLinkSet validates the encoding of a set of links, and checks
// that all of them have an index below linkTableSize.
func ValidateLinkSet(b []byte, linkTableSize int) error {
	switch len(b) {
	case 0:
		return nil
	case LinkSizeBytes:
		return ValidateLinkIndex(b, linkTableSize)
	}
	p, err := parsePackedStructure(b)
	if err != nil {
		return err
	}
	if !p.hasLinks {
		return errors.New("packed list of links is not flagged as containing links")
	}
	if p.count < 2 {
		return errSingletonPacked
	}
	return validatePackedLinkIndices(p, linkTableSize)
}

// ValidateMessageField validates the elements of a field holding
// messages, and checks that the flags indicating whether elements
// contain links match their contents. As messages of any type may
// contain links in fields that are unknown to the schema, the contents
// of each element are inspected. It is used by generated code.
func ValidateMessageField[TView interface {
	ParsableView[TView]
	ContainsLinks() bool
}](payload Region, kind LinkKind, maximumDepth, linkTableSize int) error {
	return ValidateFieldElements(payload, kind, func(_ int, element Region, flagged bool) error {
		var zero TView
		view, err := zero.Parse(element, maximumDepth, linkTableSize)
		if err != nil {
			return err
		}
		if flagged != view.ContainsLinks() {
			return ErrLinkFlagMismatch
		}
		return nil
	})
}

// LinkSetKind returns the link kind of a field containing a set of
// links, given the size of its encoded form.
func LinkSetKind(sizeBytes int) LinkKind {
	switch sizeBytes {
	case 0:
		return LinkKindNone
	case LinkSizeBytes:
		return LinkKindSingle
	default:
		return LinkKindPacked
	}
}

// ComputeLinkSetSizeBytes returns the size of a set of links containing
// a given number of links.
func ComputeLinkSetSizeBytes(count int) int {
	if count == 1 {
		return LinkSizeBytes
	}
	return ComputePackedSizeBytes(count, LinkSizeBytes)
}

// AppendLinkSet appends a set of links to a byte slice.
func AppendLinkSet(dst []byte, indices []uint32) []byte {
	if len(indices) == 1 {
		return binary.LittleEndian.AppendUint32(dst, indices[0])
	}
	return AppendPackedLinks(dst, indices)
}

// GetLinkSetIndices returns the indices of the links contained in a
// validated set of links.
func GetLinkSetIndices(b []byte) []uint32 {
	if len(b) == LinkSizeBytes {
		return []uint32{binary.LittleEndian.Uint32(b)}
	}
	return DecodePacked(b, func(value []byte) uint32 {
		return binary.LittleEndian.Uint32(value)
	})
}

// AppendLinkSetSlots appends the locations of the indices of the links
// contained in a validated set of links.
func AppendLinkSetSlots(dst []LinkSlot, b []byte, offset int) []LinkSlot {
	if len(b) == LinkSizeBytes {
		return append(dst, LinkSlot{Offset: offset, Index: binary.LittleEndian.Uint32(b)})
	}
	ForEachPackedValue(b, offset, func(value []byte, valueOffset int) {
		dst = append(dst, LinkSlot{Offset: valueOffset, Index: binary.LittleEndian.Uint32(value)})
	})
	return dst
}
