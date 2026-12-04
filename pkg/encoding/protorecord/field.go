package protorecord

import (
	"errors"
	"fmt"
)

// Repeated fields of records are stored in a form that depends on the
// number of values they hold:
//
//   - A field holding no values is absent.
//   - A field holding a single value is stored as if the field were
//     singular, having field layout FieldLayoutValueWithoutLinks or
//     FieldLayoutLinkOrMessageWithLinks.
//   - A field holding two or more strings, byte sequences or messages
//     is stored in the list layout, having field layout
//     FieldLayoutListOfFlaggedElements.
//   - A field holding two or more links or other scalar values, apart
//     from booleans, is stored in the packed layout, having field layout
//     FieldLayoutPackedScalarsOrLinks.
//
// Bool fields are an exception. They store their values as a bitmask
// (see AppendBitmask), having field layout FieldLayoutValueWithoutLinks,
// regardless of how many values they hold.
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

// GetRecordFieldWithLayout returns the region and field layout of the payload
// of a field contained in a validated record. The boolean return value
// indicates whether the field is present.
func GetRecordFieldWithLayout(r Region, num FieldNumber) (Region, FieldLayout, bool) {
	b := r.Raw()
	if len(b) == 0 {
		return Region{}, FieldLayoutValueWithoutLinks, false
	}
	h := readRecordHeader(b)
	i, ok := h.fieldIndex(num)
	if !ok {
		return Region{}, FieldLayoutValueWithoutLinks, false
	}
	return r.nested(h.fieldSpan(b, i)), h.fieldLayout(b, i), true
}

// GetRecordSingularField returns the payload of a singular field
// holding a scalar value contained in a validated record. If the field
// holds multiple values, as it was written using a schema in which the
// field is repeated, the last value is returned.
func GetRecordSingularField(r Region, num FieldNumber) ([]byte, bool) {
	payload, layout, ok := GetRecordFieldWithLayout(r, num)
	switch layout {
	case FieldLayoutListOfFlaggedElements:
		l := NewValidatedList(payload)
		return l.At(l.count - 1).Raw(), true
	case FieldLayoutPackedScalarsOrLinks:
		p := readPacked(payload)
		return p.At(p.count - 1), true
	default:
		return payload.Raw(), ok
	}
}

// ValidateFieldElements validates the payload of a field holding one
// or more strings, byte sequences or messages, calling a function to
// validate each of them. It is used by generated code for both
// singular and repeated fields.
func ValidateFieldElements(payload Region, layout FieldLayout, validateElement func(index int, element Region, hasLinks bool) error) error {
	switch layout {
	case FieldLayoutValueWithoutLinks, FieldLayoutLinkOrMessageWithLinks:
		return validateElement(0, payload, layout == FieldLayoutLinkOrMessageWithLinks)
	case FieldLayoutListOfFlaggedElements:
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
		return fmt.Errorf("field has field layout %d, while a single element or a list was expected", layout)
	}
}

// ValidatePackedField validates the payload of a field holding one or
// more scalar values, other than strings and byte sequences. A single
// value is validated using validateSingle, while values contained in a
// packed list are validated using validatePacked. It is used by
// generated code for both singular and repeated fields.
func ValidatePackedField(payload []byte, layout FieldLayout, width PackedWidth, validateSingle, validatePacked func([]byte) error) error {
	switch layout {
	case FieldLayoutValueWithoutLinks:
		return validateSingle(payload)
	case FieldLayoutPackedScalarsOrLinks:
		h, err := parsePacked(payload, width)
		if err != nil {
			return err
		}
		if h.count < 2 {
			return errSingletonPacked
		}
		for i := range h.count {
			if err := validatePacked(h.valueAt(payload, i)); err != nil {
				return fmt.Errorf("value %d: %w", i, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("field has field layout %d, while a single value or a packed list was expected", layout)
	}
}

// ValidateBoolField validates the payload of a singular or repeated
// bool field. Its values are stored as a bitmask (see AppendBitmask),
// even if it holds a single value. These fields never contain links.
func ValidateBoolField(payload []byte, layout FieldLayout) error {
	if layout != FieldLayoutValueWithoutLinks {
		return FieldLayoutError(layout, FieldLayoutValueWithoutLinks)
	}
	switch {
	case len(payload) == 0 || payload[len(payload)-1] == 0:
		return errors.New("bitmask of booleans does not end with a bit indicating its length")
	case BitmaskLen(payload) == 0:
		return errors.New("bitmask of booleans does not hold any values, meaning the field must be omitted")
	default:
		return nil
	}
}

// NewRepeatedMessageFromValidatedField creates a RepeatedMessage that
// provides access to the elements of a repeated message field contained
// in a validated record. It is used by generated code.
func NewRepeatedMessageFromValidatedField[T RepeatedMessageElement[T]](m Message, num FieldNumber) RepeatedMessage[T] {
	return RepeatedMessage[T]{repeatedList: newRepeatedListFromValidatedField(m, num)}
}

// ValidateMessageField validates the elements of a field holding
// messages, and checks that the flags indicating whether elements
// contain links match their contents. As messages of any type may
// contain links in fields that are unknown to the schema, the contents
// of each element are inspected. It is used by generated code.
func ValidateMessageField[TView interface {
	ParsableView[TView]
	ContainsLinks() bool
}](payload Region, layout FieldLayout, maximumDepth, linkTableSize int) error {
	return ValidateFieldElements(payload, layout, func(_ int, element Region, flagged bool) error {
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
