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

// GetRecordFieldOfKind returns the payload and link kind of a field
// contained in a validated record. The boolean return value indicates
// whether the field is present.
func GetRecordFieldOfKind(b []byte, num Number) ([]byte, LinkKind, bool) {
	if len(b) == 0 {
		return nil, LinkKindNone, false
	}
	h := readRecordHeader(b)
	i, ok := h.fieldIndex(num)
	if !ok {
		return nil, LinkKindNone, false
	}
	return h.fieldPayload(b, i), h.fieldKind(b, i), true
}

// GetRecordSingularField returns the payload of a singular field
// contained in a validated record. If the field holds multiple values,
// as it was written using a schema in which the field is repeated, the
// last value is returned.
func GetRecordSingularField(b []byte, num Number) ([]byte, bool) {
	payload, kind, ok := GetRecordFieldOfKind(b, num)
	switch kind {
	case LinkKindList:
		l := readList(payload)
		return l.element(l.count - 1), true
	case LinkKindPacked:
		p := readPacked(payload)
		return p.At(p.count - 1), true
	default:
		return payload, ok
	}
}

// ValidateFieldElements validates the payload of a field holding one
// or more strings, byte sequences or messages, calling a function to
// validate each of them. It is used by generated code for both
// singular and repeated fields.
func ValidateFieldElements(payload []byte, kind LinkKind, validateElement func(index int, element []byte, hasLinks bool) error) error {
	switch kind {
	case LinkKindNone, LinkKindSingle:
		return validateElement(0, payload, kind == LinkKindSingle)
	case LinkKindList:
		l, err := parseList(payload)
		if err != nil {
			return err
		}
		if l.count < 2 {
			return errSingletonList
		}
		for i := range l.count {
			if err := validateElement(i, l.element(i), l.elementHasLinks(i)); err != nil {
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

// NewRepeatedFromValidatedField creates a Repeated that provides access
// to the elements of a repeated message field contained in a validated
// record. It is used by generated code.
func NewRepeatedFromValidatedField[T RepeatedElement[T]](b []byte, num Number) Repeated[T] {
	payload, kind, ok := GetRecordFieldOfKind(b, num)
	switch {
	case !ok:
		return Repeated[T]{}
	case kind == LinkKindList:
		return NewRepeatedFromValidatedList[T](payload)
	default:
		return Repeated[T]{
			data:           payload,
			single:         true,
			singleHasLinks: kind == LinkKindSingle,
		}
	}
}

// GetValidatedFieldElements converts the elements of a repeated field
// holding strings, byte sequences or messages contained in a validated
// record. It is used by generated code.
func GetValidatedFieldElements[T any](b []byte, num Number, convert func([]byte) T) []T {
	payload, kind, ok := GetRecordFieldOfKind(b, num)
	switch {
	case !ok:
		return nil
	case kind == LinkKindList:
		return GetValidatedListElements(payload, convert)
	default:
		return []T{convert(payload)}
	}
}

// DecodePackedField decodes the values of a repeated scalar field
// contained in a validated record. It is used by generated code.
func DecodePackedField[T any](b []byte, num Number, decode func([]byte) T) []T {
	payload, kind, ok := GetRecordFieldOfKind(b, num)
	switch {
	case !ok:
		return nil
	case kind == LinkKindPacked:
		return DecodePacked(payload, decode)
	default:
		return []T{decode(payload)}
	}
}

// ForEachFieldElement calls a function for every element of a field
// holding one or more messages that is flagged as containing links.
// offset is the offset of the payload relative to the start of the
// enclosing object. It is used by generated code to locate links.
func ForEachFieldElement(payload []byte, offset int, kind LinkKind, f func(element []byte, elementOffset int)) {
	switch kind {
	case LinkKindSingle:
		f(payload, offset)
	case LinkKindList:
		ForEachListElement(payload, offset, f)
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
// of each element are inspected. If visit is not nil, it is called for
// each element after it has been validated. It is used by generated
// code.
func ValidateMessageField[TView any, TViewPtr interface {
	View[TView]
	ContainsLinks() bool
}](payload []byte, kind LinkKind, depth, linkTableSize int, visit func(i int, element TView) error) error {
	return ValidateFieldElements(payload, kind, func(i int, element []byte, flagged bool) error {
		var view TView
		if err := TViewPtr(&view).Parse(element, depth, linkTableSize); err != nil {
			return err
		}
		if flagged != TViewPtr(&view).ContainsLinks() {
			return ErrLinkFlagMismatch
		}
		if visit != nil {
			return visit(i, view)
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
