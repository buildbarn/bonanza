package protorecord

import (
	"fmt"
	"iter"
	"math/bits"
)

// The record layout is used to store messages. It permits constant
// time access to any field.
//
// A record in which no fields are present is stored as zero bytes.
// Otherwise, a record containing m present fields is stored as follows:
//
//   - The presence mask: a stream of bits in which bits 0 and 1 hold
//     the field layout of the first present field, and bit k + 1 is set
//     if field k is present. It is stored as a sequence of groups of
//     seven bits, and skips over large ranges of absent fields (see
//     presence_mask.go).
//   - m - 1 cumulative sizes: the offset at which each field but the
//     first starts, relative to the start of the payloads. The lowest
//     two bits of each size hold the field layout of the field that
//     starts at that offset. The offsets themselves are shifted left by
//     two bits.
//   - The payloads of the m fields, concatenated in field number order.
//     The last field runs to the end of the record.
//
// As with the list layout, the cumulative sizes are stored as little
// endian unsigned integers of width w, where w is the smallest number
// of bytes for which L < 2^(8w-2), L being the total size of the
// record.
//
// The field layouts permit locating all links contained in a record
// without knowing its schema. This allows links contained in unknown
// fields to be patched.

// FieldLayout indicates how the payload of a field of a record is
// stored, and whether it contains links.
//
// A payload contains links if it is a link, or if it is a record or
// list in which a field or element is marked as containing links.
// Payloads are marked in one of three ways: by having layout
// FieldLayoutLinkOrMessageWithLinks, by being an element of a list
// whose flag is set, or by being a packed list whose stride is zero.
// Validation ensures that a payload is marked if and only if it
// contains at least one link. A payload that is not marked
// therefore contains no links, regardless of the schema used to
// interpret it. This allows code that does not know the schema of a
// message to locate all of its links, or to rule out their existence.
type FieldLayout uint8

const (
	// FieldLayoutValueWithoutLinks indicates that the field holds
	// a single value of any type that does not contain any links,
	// or the values of a bool field, stored as a bitmask. The
	// payload is opaque without knowing the schema.
	FieldLayoutValueWithoutLinks FieldLayout = 0
	// FieldLayoutLinkOrMessageWithLinks indicates that the field
	// holds a single value that contains at least one link. If its
	// payload is exactly 4 bytes in size, it is a link. Otherwise,
	// it is a record, in which at least one field is marked as
	// containing links.
	FieldLayoutLinkOrMessageWithLinks FieldLayout = 1
	// FieldLayoutListOfFlaggedElements indicates that the field
	// holds two or more strings, byte sequences or messages, stored
	// in the list layout. The flag of each element is set if and
	// only if the element is a link or a record containing links,
	// in which case it is interpreted like a payload having layout
	// FieldLayoutLinkOrMessageWithLinks.
	FieldLayoutListOfFlaggedElements FieldLayout = 2
	// FieldLayoutPackedScalarsOrLinks indicates that the field
	// holds two or more scalar values, stored in the packed layout.
	// The stride stored in the header of the packed list is zero
	// if and only if the values are links, which is only the case
	// for sets of links.
	FieldLayoutPackedScalarsOrLinks FieldLayout = 3
)

const (
	// MaximumRecordFieldNumber is the highest field number that
	// records written by this implementation may contain. The
	// format itself permits any field number, as the presence mask
	// is LEB128 encoded. Generated code accesses fields using a
	// 64-bit mask whose lowest two bits hold a field layout, which
	// limits field numbers to 62.
	//
	// Records containing fields with higher numbers can still be
	// parsed. These fields are treated as unknown fields, and are
	// reported as having number 0 when iterating over the fields of
	// a record. This ensures that the limit can be raised without
	// causing existing implementations to reject records.
	MaximumRecordFieldNumber = 62

	recordLayoutMask uint64 = 3
)

// RecordFieldBit returns the bit in the presence mask of a record that
// indicates that a given field is present.
func RecordFieldBit(num FieldNumber) uint64 {
	if num <= 0 || num > MaximumRecordFieldNumber {
		panic(fmt.Sprintf("field number %d cannot be stored in a record", num))
	}
	return 1 << (num + 1)
}

// recordHeader contains the properties of a record that can be derived
// from its header.
type recordHeader struct {
	// The lowest 64 bits of the presence mask. These contain the
	// field layout of the first field, and the bits of fields 1 to
	// 62. As fields are stored in field number order, these bits
	// suffice to locate these fields, even if fields with higher
	// numbers are present.
	mask uint64
	// The number of fields whose numbers exceed 62. These are
	// stored after all other fields.
	highFieldsCount int
	maskSizeBytes   int
	width           int
	// The number of fields that are present, including fields
	// whose numbers exceed 62.
	count         int
	payloadsStart int
}

// fieldNumbers returns an iterator over the fields that are present in
// a validated record, yielding the index of each field among the fields
// that are present and its number. Fields whose numbers exceed 62 are
// reported as having number 0.
func (h recordHeader) fieldNumbers() iter.Seq2[int, FieldNumber] {
	return func(yield func(int, FieldNumber) bool) {
		i := 0
		for remaining := h.mask &^ recordLayoutMask; remaining != 0; remaining &= remaining - 1 {
			if !yield(i, FieldNumber(bits.TrailingZeros64(remaining)-1)) {
				return
			}
			i++
		}
		for range h.highFieldsCount {
			if !yield(i, 0) {
				return
			}
			i++
		}
	}
}

// RecordFieldNumbers returns the numbers of the fields that are present
// in a validated record, in increasing order. Fields whose numbers
// exceed MaximumRecordFieldNumber are reported as having number 0.
func RecordFieldNumbers(r Region) iter.Seq[FieldNumber] {
	return func(yield func(FieldNumber) bool) {
		b := r.Raw()
		if len(b) == 0 {
			return
		}
		for _, num := range readRecordHeader(b).fieldNumbers() {
			if !yield(num) {
				return
			}
		}
	}
}

// readRecordHeader reads the header of a record that has already been
// validated.
func readRecordHeader(b []byte) recordHeader {
	if len(b) == 0 {
		return recordHeader{}
	}
	mask, maskSizeBytes, highFieldsCount := readPresenceMask(b)
	h := recordHeader{
		mask:            mask,
		highFieldsCount: highFieldsCount,
		maskSizeBytes:   maskSizeBytes,
		width:           widthBytes(len(b), 2),
		count:           bits.OnesCount64(mask&^recordLayoutMask) + highFieldsCount,
	}
	h.payloadsStart = maskSizeBytes + (h.count-1)*h.width
	return h
}

// parseRecordHeader validates and reads the header of a record. The
// payloads of the fields are not validated.
func parseRecordHeader(b []byte) (recordHeader, error) {
	if len(b) == 0 {
		return recordHeader{}, nil
	}
	if _, err := validatePresenceMask(b); err != nil {
		return recordHeader{}, err
	}
	// Every token of a presence mask introduces at least one
	// field, meaning that the record contains at least one field.
	h := readRecordHeader(b)

	// Validate the cumulative sizes.
	if h.payloadsStart > len(b) {
		return recordHeader{}, fmt.Errorf("record header contains %d sizes, which exceeds the size of the record", h.count-1)
	}
	payloadsSizeBytes := len(b) - h.payloadsStart
	previousOffset := 0
	for i := 1; i < h.count; i++ {
		offset := h.sizeEntry(b, i) >> 2
		if offset < previousOffset {
			return recordHeader{}, fmt.Errorf("field %d starts at offset %d, which is before the start of the preceding field at offset %d", i, offset, previousOffset)
		}
		if offset > payloadsSizeBytes {
			return recordHeader{}, fmt.Errorf("field %d starts at offset %d, which exceeds the size of the payloads of %d bytes", i, offset, payloadsSizeBytes)
		}
		previousOffset = offset
	}
	return h, nil
}

// sizeEntry returns the integer stored in the header for the i-th
// field that is present, where i > 0.
func (h recordHeader) sizeEntry(b []byte, i int) int {
	start := h.maskSizeBytes + (i-1)*h.width
	return readListInteger(b[start : start+h.width])
}

// fieldStart returns the offset at which the payload of the i-th field
// that is present starts, relative to the start of the record.
func (h recordHeader) fieldStart(b []byte, i int) int {
	if i == 0 {
		return h.payloadsStart
	}
	return h.payloadsStart + h.sizeEntry(b, i)>>2
}

// fieldSpan returns the span of the payload of the i-th field that is
// present in the record, relative to the start of the record.
func (h recordHeader) fieldSpan(b []byte, i int) span {
	start, end := h.fieldStart(b, i), len(b)
	if i < h.count-1 {
		end = h.fieldStart(b, i+1)
	}
	return newSpan(start, end)
}

// fieldLayout returns the field layout of the i-th field that is present in
// the record.
func (h recordHeader) fieldLayout(b []byte, i int) FieldLayout {
	if i == 0 {
		return FieldLayout(h.mask & recordLayoutMask)
	}
	return FieldLayout(h.sizeEntry(b, i) & 3)
}

// fieldIndex returns the index of a field among the fields present in
// the record, and whether the field is present.
func (h recordHeader) fieldIndex(num FieldNumber) (int, bool) {
	bit := RecordFieldBit(num)
	if h.mask&bit == 0 {
		return 0, false
	}
	return bits.OnesCount64(h.mask & (bit - 1) &^ recordLayoutMask), true
}

// HasRecordField returns whether a field is present in a validated
// record.
func HasRecordField(r Region, num FieldNumber) bool {
	return readRecordHeader(r.Raw()).mask&RecordFieldBit(num) != 0
}

// RecordHasLinks returns whether a validated record contains one or
// more links, either directly or in records nested in it.
func RecordHasLinks(r Region) bool {
	b := r.Raw()
	h := readRecordHeader(b)
	for i := range h.count {
		switch h.fieldLayout(b, i) {
		case FieldLayoutLinkOrMessageWithLinks:
			return true
		case FieldLayoutListOfFlaggedElements:
			l := NewValidatedList(r.nested(h.fieldSpan(b, i)))
			for j := range l.count {
				if l.elementHasLinks(j) {
					return true
				}
			}
		case FieldLayoutPackedScalarsOrLinks:
			if readPacked(h.fieldSpan(b, i).slice(b)).hasLinks {
				return true
			}
		}
	}
	return false
}

// RecordHasUnknownFields returns whether a validated record contains
// fields that are unknown to the schema, either directly or in messages
// nested in it. knownFields holds the bits of the fields declared in
// the schema, of which messageFields holds the ones containing
// messages. For each element of these fields, elementHasUnknownFields
// is called to determine whether the element contains unknown fields.
// It is used by generated code.
func RecordHasUnknownFields(m Message, knownFields, messageFields uint64, elementHasUnknownFields func(num FieldNumber, element Message) bool) bool {
	b := m.Raw()
	if len(b) == 0 {
		return false
	}
	h := readRecordHeader(b)
	if h.highFieldsCount > 0 || h.mask&^recordLayoutMask&^knownFields != 0 {
		return true
	}
	if h.mask&messageFields == 0 {
		return false
	}
	for i, num := range h.fieldNumbers() {
		if h.mask&RecordFieldBit(num)&messageFields == 0 {
			continue
		}
		payload := m.region.nested(h.fieldSpan(b, i))
		if h.fieldLayout(b, i) == FieldLayoutListOfFlaggedElements {
			l := NewValidatedList(payload)
			for j := range l.count {
				if elementHasUnknownFields(num, Message{region: l.At(j)}) {
					return true
				}
			}
		} else if elementHasUnknownFields(num, Message{region: payload}) {
			return true
		}
	}
	return false
}

// RecordFieldMask returns the bits in the presence mask of a record
// that correspond to a set of fields. It is used by generated code to
// compute masks of oneofs.
func RecordFieldMask(nums ...FieldNumber) uint64 {
	var mask uint64
	for _, num := range nums {
		mask |= RecordFieldBit(num)
	}
	return mask
}

// WhichRecordField returns the number of the field with the lowest
// number that is present in a validated record, out of a set of fields
// whose bits are provided. This can be used to determine which member
// of a oneof is set. If none of the fields are present, zero is
// returned.
func WhichRecordField(r Region, members uint64) FieldNumber {
	present := readRecordHeader(r.Raw()).mask & members &^ recordLayoutMask
	if present == 0 {
		return 0
	}
	return FieldNumber(bits.TrailingZeros64(present) - 1)
}

// RecordField is a field contained in a record.
type RecordField struct {
	Region Region
	Layout FieldLayout
}

// Record provides access to the fields of a record whose header has been
// validated. It is used by generated code to validate the payloads of
// the fields.
type Record struct {
	region Region
	data   []byte
	header recordHeader
}

// ParseRecord validates the header of a record contained in a region.
func ParseRecord(r Region) (Record, error) {
	b := r.Raw()
	h, err := parseRecordHeader(b)
	if err != nil {
		return Record{}, err
	}
	return Record{region: r, data: b, header: h}, nil
}

// Fields returns an iterator over the numbers, regions and field layouts
// of all fields that are present in the record, in field number order.
// Fields whose numbers exceed MaximumRecordFieldNumber are reported as
// having number 0.
func (r Record) Fields() iter.Seq2[FieldNumber, RecordField] {
	return func(yield func(FieldNumber, RecordField) bool) {
		if len(r.data) == 0 {
			return
		}
		for i, num := range r.header.fieldNumbers() {
			if !yield(num, RecordField{
				Region: r.region.nested(r.header.fieldSpan(r.data, i)),
				Layout: r.header.fieldLayout(r.data, i),
			}) {
				return
			}
		}
	}
}

// CheckOneof returns an error if more than one member of a oneof is
// present in a record.
func (r Record) CheckOneof(members uint64) error {
	if bits.OnesCount64(r.header.mask&members&^recordLayoutMask) > 1 {
		return OneofError()
	}
	return nil
}

// ComputeRecordSizeBytes returns the total size of a record having a
// given presence mask, whose fields have payloads of a given total
// size. The presence mask must not contain a field layout.
func ComputeRecordSizeBytes(mask uint64, payloadsSizeBytes int) int {
	count := bits.OnesCount64(mask)
	if count == 0 {
		return 0
	}
	// The field layout of the first field is stored in the lowest two
	// bits of the presence mask. These never affect its size.
	return computeContainerSizeBytes(presenceMaskSizeBytes(mask), count-1, payloadsSizeBytes, 2)
}

// WorstCaseMessageFieldSizeBytes returns an upper bound on the
// number of bytes that a field contributes to the size of a record,
// given the field's number and the size of its payload. The size of
// any record is at most the sum of these bounds for the fields it
// contains.
//
// The bound includes the payload, a cumulative size, and the token of
// the presence mask that introduces the field. Fields whose bits lie
// in the first token of the presence mask are always introduced by a
// group, taking up a single byte. Other fields may be introduced by a
// skip, taking up two bytes. The width of the cumulative sizes depends
// on the size of the record, which messageSizeBytes must be an upper
// bound of. The widths of the cumulative sizes of a record only
// decrease as it gets smaller, meaning that the bound remains valid if
// messageSizeBytes is larger than needed.
//
// Removing fields from a record generally makes it smaller, but not
// always: removing a field can cause the presence mask to grow by up
// to two bytes. If the field has an empty payload, this may exceed the
// space saved by removing its cumulative size. Using the size of a
// record as messageSizeBytes for records containing a subset of its
// fields is thus only approximately correct. If this underestimates
// the width of the cumulative sizes, the sum of the bounds may be a few
// bytes too low.
//
// This function can be used to estimate the size of records containing
// arbitrary subsets of a given set of fields, without encoding them.
func WorstCaseMessageFieldSizeBytes(messageSizeBytes int, fieldNumber FieldNumber, fieldSizeBytes int) int {
	if fieldNumber < 1 || fieldNumber > MaximumRecordFieldNumber {
		panic(fmt.Sprintf("field number %d is not between 1 and %d", fieldNumber, MaximumRecordFieldNumber))
	}
	maskSizeBytes := 2
	if RecordFieldBit(fieldNumber) < 1<<minimumSkipBits {
		maskSizeBytes = 1
	}
	return maskSizeBytes + widthBytes(messageSizeBytes, 2) + fieldSizeBytes
}

// AppendRecordHeader appends the presence mask and the cumulative sizes
// of a record to a byte slice. The sizes and field layouts of the fields
// that are present must be provided in field number order. The payloads
// themselves need to be appended separately, in the same order. It is
// used by generated code.
func AppendRecordHeader(dst []byte, mask uint64, sizes []int, layouts []FieldLayout) []byte {
	if mask&recordLayoutMask != 0 {
		panic("presence mask contains a field layout")
	}
	count := bits.OnesCount64(mask)
	if count != len(sizes) || count != len(layouts) {
		panic(fmt.Sprintf("presence mask contains %d fields, while %d sizes and %d layouts were provided", count, len(sizes), len(layouts)))
	}
	if count == 0 {
		return dst
	}
	payloadsSizeBytes := 0
	for _, size := range sizes {
		payloadsSizeBytes += size
	}
	w := widthBytes(ComputeRecordSizeBytes(mask, payloadsSizeBytes), 2)
	dst = appendPresenceMask(dst, mask, layouts[0])
	offset := 0
	for i, size := range sizes[:len(sizes)-1] {
		offset += size
		dst = appendListInteger(dst, offset<<2|int(layouts[i+1]), w)
	}
	return dst
}

// AppendRecord appends a record to a byte slice. The sizes and link
// layouts of the payloads of the fields that are present must be provided
// in field number order. The payloads are appended by calling
// appendField, which must append exactly the number of bytes indicated
// by the field's size.
func AppendRecord(dst []byte, mask uint64, sizes []int, layouts []FieldLayout, appendField func(dst []byte, index int) []byte) []byte {
	dst = AppendRecordHeader(dst, mask, sizes, layouts)
	for i, size := range sizes {
		start := len(dst)
		dst = appendField(dst, i)
		if len(dst)-start != size {
			panic(fmt.Sprintf("field %d has size %d, while %d bytes were appended", i, size, len(dst)-start))
		}
	}
	return dst
}

// GetRecordMessage returns a singular message field contained in a
// validated record. If the field is absent, the returned Message is not
// set.
func GetRecordMessage(m Message, num FieldNumber) Message {
	payload, layout, ok := GetRecordFieldWithLayout(m.region, num)
	if !ok {
		return Message{}
	}
	if layout == FieldLayoutListOfFlaggedElements {
		// The field holds multiple values, as it was written
		// using a schema in which the field is repeated.
		l := NewValidatedList(payload)
		return Message{region: l.At(l.count - 1)}
	}
	return Message{region: payload}
}

// GetRecordLinkSet returns a field containing a set of links contained
// in a validated record. Unlike GetRecordMessage(), it does not
// interpret packed lists as multiple values. If the field is absent,
// the returned Message is not set.
func GetRecordLinkSet(m Message, num FieldNumber) Message {
	payload, _, ok := GetRecordFieldWithLayout(m.region, num)
	if !ok {
		return Message{}
	}
	return Message{region: payload}
}

// ForEachRecordField calls a function for every field that is present
// in a validated record, providing the offset of the field's payload
// relative to the start of the enclosing object and the field's link
// layout. It is used by generated code to locate links. Fields whose
// numbers exceed MaximumRecordFieldNumber are reported as having number
// 0.
func ForEachRecordField(r Region, offset int, f func(num FieldNumber, payload Region, payloadOffset int, layout FieldLayout)) {
	b := r.Raw()
	if len(b) == 0 {
		return
	}
	h := readRecordHeader(b)
	for i, num := range h.fieldNumbers() {
		f(num, r.nested(h.fieldSpan(b, i)), offset+h.fieldStart(b, i), h.fieldLayout(b, i))
	}
}
