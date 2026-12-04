package protorecord

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// LinkSlot describes the location of the index of a link in the
// marshaled form of a message.
type LinkSlot struct {
	// Offset of the four bytes holding the index, relative to the
	// start of the marshaled message.
	Offset int
	// The index currently stored in the slot.
	Index int
}

// AppendLinkSlotsOfLayout appends the locations of the indices of all
// links contained in a payload of a given field layout, without relying on
// a schema. offset is the offset of the payload relative to the start
// of the enclosing object. The payload must have been validated.
func AppendLinkSlotsOfLayout(dst []LinkSlot, r Region, offset int, layout FieldLayout) []LinkSlot {
	switch layout {
	case FieldLayoutLinkOrMessageWithLinks:
		if b := r.Raw(); len(b) == LinkSizeBytes {
			return append(dst, LinkSlot{Offset: offset, Index: decodeLink(b)})
		}
		return AppendRecordLinkSlots(dst, r, offset)
	case FieldLayoutListOfFlaggedElements:
		return AppendListLinkSlots(dst, r, offset)
	case FieldLayoutPackedScalarsOrLinks:
		if b := r.Raw(); readPackedHeader(b).hasLinks {
			ForEachPackedValue(b, offset, func(value []byte, valueOffset int) {
				dst = append(dst, LinkSlot{Offset: valueOffset, Index: decodeLink(value)})
			})
		}
		return dst
	default:
		return dst
	}
}

// AppendRecordLinkSlots appends the locations of the indices of all
// links contained in a record, without relying on a schema.
func AppendRecordLinkSlots(dst []LinkSlot, r Region, offset int) []LinkSlot {
	ForEachRecordField(r, offset, func(_ FieldNumber, payload Region, payloadOffset int, layout FieldLayout) {
		dst = AppendLinkSlotsOfLayout(dst, payload, payloadOffset, layout)
	})
	return dst
}

// AppendListLinkSlots appends the locations of the indices of all links
// contained in a list, without relying on a schema.
func AppendListLinkSlots(dst []LinkSlot, r Region, offset int) []LinkSlot {
	ForEachListElement(r, offset, func(element Region, elementOffset int) {
		dst = AppendRecordLinkSlots(dst, element, elementOffset)
	})
	return dst
}

// LinkSizeBytes is the size of a link, being a 4-byte little endian
// index.
const LinkSizeBytes = 4

// Link is the constraint for the types that are generated for links
// declared in schemas (e.g., "link Reference;"). The value of a link is
// the zero-based index of the entry in the table that links refer to,
// such as the outgoing references of the object containing the
// message.
//
// The number of bits used to store indices is an implementation detail
// of the encoding, which is why links are represented as plain
// integers.
type Link interface {
	~int
}

// LinkFlags are the flags of a payload that is a link.
const LinkFlags = PayloadContainsLinks | PayloadContainsLinksOrUnknownFields

// AppendLink appends the encoded form of the index of a link to a
// buffer. It panics if the index is negative or does not fit in the
// encoding, which may happen if the index of a link is never assigned.
func AppendLink(dst []byte, index int) []byte {
	return binary.LittleEndian.AppendUint32(dst, encodeLink(index))
}

// encodeLink converts the index of a link to the form in which it is
// stored. It panics if the index is negative or does not fit.
func encodeLink(index int) uint32 {
	if index < 0 || uint64(index) > math.MaxUint32 {
		panic(fmt.Sprintf("link index %d cannot be marshaled", index))
	}
	return uint32(index)
}

// decodeLink returns the index of a link stored in a validated payload.
func decodeLink(b []byte) int {
	return int(binary.LittleEndian.Uint32(b))
}

// GetRecordLink returns the value of a singular link field contained in
// a validated record. If the field holds multiple links, as it was
// written using a schema in which the field is repeated, the last link
// is returned. The boolean return value indicates whether the field is
// present.
func GetRecordLink[T Link](m Message, num FieldNumber) (T, bool) {
	payload, ok := GetRecordSingularField(m.region, num)
	if !ok {
		return 0, false
	}
	return T(decodeLink(payload)), true
}

// ValidateLinkField validates the payload of a singular or repeated
// field whose elements are links. A field holding a single link stores
// it as if the field were singular. A field holding two or more links
// stores them in the packed layout. It is used by generated code.
func ValidateLinkField(payload Region, layout FieldLayout, linkTableSize int) error {
	switch layout {
	case FieldLayoutLinkOrMessageWithLinks:
		return ValidateLinkIndex(payload.Raw(), linkTableSize)
	case FieldLayoutPackedScalarsOrLinks:
		b := payload.Raw()
		h, err := parsePackedStructure(b)
		if err != nil {
			return err
		}
		if !h.hasLinks {
			return errors.New("packed list of scalar values was provided, while a packed list of links was expected")
		}
		if h.count < 2 {
			return errSingletonPacked
		}
		return validatePackedLinkIndices(h, b, linkTableSize)
	default:
		return fmt.Errorf("field has field layout %d, while a link or a packed list of links was expected", layout)
	}
}

// ValidateLinksOfLayout validates the structure of a payload of a given
// field layout, to the extent needed to locate the links contained in it.
// It is used by generated code to validate unknown fields, whose schema
// is not known. The maximumDepth is the number of levels of nested
// messages that are permitted below the payload. It only applies to
// payloads that are known to be messages, as they contain links.
func ValidateLinksOfLayout(payload Region, layout FieldLayout, maximumDepth, linkTableSize int) error {
	switch layout {
	case FieldLayoutValueWithoutLinks:
		return nil
	case FieldLayoutLinkOrMessageWithLinks:
		return validateSingleLinks(payload, maximumDepth, linkTableSize)
	case FieldLayoutListOfFlaggedElements:
		return ValidateFieldElements(payload, layout, func(_ int, element Region, hasLinks bool) error {
			if !hasLinks {
				return nil
			}
			// Elements of lists are never links.
			return validateRecordLinks(element, maximumDepth, linkTableSize)
		})
	case FieldLayoutPackedScalarsOrLinks:
		// The type of the values is not known. Only validate
		// the structure of the list, which suffices to locate
		// any links.
		b := payload.Raw()
		h, err := parsePackedStructure(b)
		if err != nil {
			return err
		}
		if h.count < 2 {
			return errSingletonPacked
		}
		if h.hasLinks {
			return validatePackedLinkIndices(h, b, linkTableSize)
		}
		return nil
	default:
		return fmt.Errorf("invalid field layout %d", layout)
	}
}

func validateSingleLinks(payload Region, maximumDepth, linkTableSize int) error {
	// Links don't count as a level of nesting, as is the case for
	// known fields holding links.
	b := payload.Raw()
	if len(b) == LinkSizeBytes {
		return ValidateLinkIndex(b, linkTableSize)
	}
	if len(b) < LinkSizeBytes {
		return fmt.Errorf("payload of %d bytes is marked as containing links, which is too small to hold a link", len(b))
	}
	return validateRecordLinks(payload, maximumDepth, linkTableSize)
}

// validateRecordLinks validates the structure of a record that is
// marked as containing links, to the extent needed to locate them.
func validateRecordLinks(payload Region, maximumDepth, linkTableSize int) error {
	if err := CheckDepth(maximumDepth); err != nil {
		return err
	}
	r, err := ParseRecord(payload)
	if err != nil {
		return err
	}
	for num, field := range r.Fields() {
		if err := ValidateLinksOfLayout(field.Region, field.Layout, maximumDepth-1, linkTableSize); err != nil {
			return fmt.Errorf("field %d: %w", num, err)
		}
	}
	// As the fields have been validated, the marks on them are
	// accurate. Require that at least one of them is marked, so
	// that a record can't claim to contain links without actually
	// containing any. Otherwise marks would only provide an upper
	// bound, and could be used to let records that don't contain
	// any links be treated as if they do.
	if !RecordHasLinks(payload) {
		return errRecordWithoutLinks
	}
	return nil
}

var errRecordWithoutLinks = errors.New("record is marked as containing links, but none of its fields are")

// UnknownLinkTableSize can be provided as the size of the table that
// links refer to when validating messages for which it is not known,
// meaning that the indices of links are not checked. It should only be
// used by tests and tooling that inspect messages with arbitrary
// indices. Other code should provide the actual size.
const UnknownLinkTableSize = math.MaxInt

// checkLinkIndex returns an error if the index of a link does not refer
// to an entry in the table that links refer to, given its size.
func checkLinkIndex(index uint32, linkTableSize int) error {
	if int64(index) >= int64(linkTableSize) {
		return fmt.Errorf("link index %d is out of range, as the link table only has %d entries", index, linkTableSize)
	}
	return nil
}

// ValidateLinkIndex validates the encoding of the zero-based index of a
// link, and checks that it is below linkTableSize.
func ValidateLinkIndex(b []byte, linkTableSize int) error {
	if len(b) != LinkSizeBytes {
		return fmt.Errorf("link is %d bytes in size, while %d bytes were expected", len(b), LinkSizeBytes)
	}
	return checkLinkIndex(binary.LittleEndian.Uint32(b), linkTableSize)
}

// validatePackedLinkIndices checks that all values of a packed list
// holding links are below linkTableSize, given the header and data of
// the packed list.
func validatePackedLinkIndices(h packedHeader, b []byte, linkTableSize int) error {
	if linkTableSize == UnknownLinkTableSize {
		return nil
	}
	for i := range h.count {
		if err := checkLinkIndex(binary.LittleEndian.Uint32(h.valueAt(b, i)), linkTableSize); err != nil {
			return err
		}
	}
	return nil
}

// ErrLinkFlagMismatch is returned when the flag of an element of a list
// does not match whether the element contains links.
var ErrLinkFlagMismatch = errors.New("link flag does not match whether the element contains links")

// FieldLayoutError returns an error indicating that a field of a record
// has a different field layout than expected.
func FieldLayoutError(actual, expected FieldLayout) error {
	return fmt.Errorf("field has field layout %d, while %d was expected", actual, expected)
}
