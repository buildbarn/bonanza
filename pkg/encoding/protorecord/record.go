package protorecord

import (
	"errors"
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
//   - The presence mask, stored as a LEB128 encoded integer using the
//     fewest bytes possible. Bits 0 and 1 hold the link kind of the
//     first present field. Bit k + 1 is set if field k is present.
//   - m - 1 cumulative sizes: the offset at which each field but the
//     first starts, relative to the start of the payloads. The lowest
//     two bits of each size hold the link kind of the field that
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
// The link kinds permit locating all links contained in a record
// without knowing its schema. This allows links contained in unknown
// fields to be patched.

// LinkKind indicates how a field of a record is stored, and whether it
// contains links.
type LinkKind uint8

const (
	// LinkKindNone indicates that the field holds a single value
	// that does not contain any links.
	LinkKindNone LinkKind = 0
	// LinkKindSingle indicates that the field holds a single value
	// that contains links. If its payload is exactly 4 bytes in
	// size, it is a link. Otherwise, it is a record.
	LinkKindSingle LinkKind = 1
	// LinkKindList indicates that the field holds two or more
	// values that are stored in the list layout. The header of the
	// list flags the elements that contain links.
	LinkKindList LinkKind = 2
	// LinkKindPacked indicates that the field holds two or more
	// values that are stored in the packed layout. The header of
	// the packed list indicates whether the values are indices of
	// links.
	LinkKindPacked LinkKind = 3
)

const (
	// MaximumRecordFieldNumber is the highest field number that this
	// implementation supports. The format itself permits any field
	// number, as the presence mask is LEB128 encoded. As the mask is
	// decoded into a 64-bit integer and its lowest two bits hold a
	// link kind, field numbers are limited to 62.
	MaximumRecordFieldNumber = 62

	recordKindMask               uint64 = 3
	maximumPresenceMaskSizeBytes        = 10
)

// RecordFieldBit returns the bit in the presence mask of a record that
// indicates that a given field is present.
func RecordFieldBit(num Number) uint64 {
	if num <= 0 || num > MaximumRecordFieldNumber {
		panic(fmt.Sprintf("field number %d cannot be stored in a record", num))
	}
	return 1 << (num + 1)
}

func presenceMaskSizeBytes(mask uint64) int {
	if mask == 0 {
		return 0
	}
	return (bits.Len64(mask) + 6) / 7
}

func appendPresenceMask(dst []byte, mask uint64) []byte {
	for mask >= 0x80 {
		dst = append(dst, byte(mask)|0x80)
		mask >>= 7
	}
	if mask != 0 {
		dst = append(dst, byte(mask))
	}
	return dst
}

// recordHeader contains the properties of a record that can be derived
// from its header.
type recordHeader struct {
	mask          uint64
	maskSizeBytes int
	width         int
	count         int
	payloadsStart int
}

// RecordFieldNumbers returns the numbers of the fields that are present
// in a validated record, in increasing order.
func RecordFieldNumbers(b []byte) iter.Seq[Number] {
	return func(yield func(Number) bool) {
		remaining := readRecordHeader(b).mask &^ recordKindMask
		for remaining != 0 {
			num := Number(bits.TrailingZeros64(remaining) - 1)
			remaining &= remaining - 1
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
	var mask uint64
	maskSizeBytes := 0
	for shift := 0; ; shift += 7 {
		c := b[maskSizeBytes]
		maskSizeBytes++
		mask |= uint64(c&0x7f) << shift
		if c < 0x80 {
			break
		}
	}
	h := recordHeader{
		mask:          mask,
		maskSizeBytes: maskSizeBytes,
		width:         widthBytes(len(b), 2),
		count:         bits.OnesCount64(mask &^ recordKindMask),
	}
	h.payloadsStart = maskSizeBytes + (h.count-1)*h.width
	return h
}

var (
	errPresenceMaskTruncated  = errors.New("presence mask is truncated")
	errPresenceMaskTooLarge   = errors.New("presence mask contains field numbers that exceed 62, which is not supported by this implementation")
	errPresenceMaskNotMinimal = errors.New("presence mask is not encoded using the fewest bytes possible")
	errKindWithoutFields      = errors.New("presence mask contains a link kind, even though no fields are present")
)

// parseRecordHeader validates and reads the header of a record. The
// payloads of the fields are not validated.
func parseRecordHeader(b []byte) (recordHeader, error) {
	if len(b) == 0 {
		return recordHeader{}, nil
	}

	// Validate the presence mask.
	maskSizeBytes := 0
	for {
		if maskSizeBytes >= len(b) {
			return recordHeader{}, errPresenceMaskTruncated
		}
		c := b[maskSizeBytes]
		maskSizeBytes++
		if c < 0x80 {
			if c == 0 {
				return recordHeader{}, errPresenceMaskNotMinimal
			}
			break
		}
		if maskSizeBytes >= maximumPresenceMaskSizeBytes {
			return recordHeader{}, errPresenceMaskTooLarge
		}
	}
	if maskSizeBytes == maximumPresenceMaskSizeBytes && b[maskSizeBytes-1] > 1 {
		return recordHeader{}, errPresenceMaskTooLarge
	}
	h := readRecordHeader(b)
	if h.count == 0 {
		return recordHeader{}, errKindWithoutFields
	}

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

// fieldPayload returns the payload of the i-th field that is present
// in the record.
func (h recordHeader) fieldPayload(b []byte, i int) []byte {
	start, end := h.fieldStart(b, i), len(b)
	if i < h.count-1 {
		end = h.fieldStart(b, i+1)
	}
	return b[start:end:end]
}

// fieldKind returns the link kind of the i-th field that is present in
// the record.
func (h recordHeader) fieldKind(b []byte, i int) LinkKind {
	if i == 0 {
		return LinkKind(h.mask & recordKindMask)
	}
	return LinkKind(h.sizeEntry(b, i) & 3)
}

// fieldIndex returns the index of a field among the fields present in
// the record, and whether the field is present.
func (h recordHeader) fieldIndex(num Number) (int, bool) {
	bit := RecordFieldBit(num)
	if h.mask&bit == 0 {
		return 0, false
	}
	return bits.OnesCount64(h.mask & (bit - 1) &^ recordKindMask), true
}

// GetRecordField returns the payload of a field contained in a
// validated record. The boolean return value indicates whether the
// field is present. The payload of a field that is present is never
// nil, even if it is empty.
func GetRecordField(b []byte, num Number) ([]byte, bool) {
	if len(b) == 0 {
		return nil, false
	}
	h := readRecordHeader(b)
	i, ok := h.fieldIndex(num)
	if !ok {
		return nil, false
	}
	return h.fieldPayload(b, i), true
}

// HasRecordField returns whether a field is present in a validated
// record.
func HasRecordField(b []byte, num Number) bool {
	return readRecordHeader(b).mask&RecordFieldBit(num) != 0
}

// RecordHasLinks returns whether a validated record contains one or
// more links, either directly or in records nested in it.
func RecordHasLinks(b []byte) bool {
	h := readRecordHeader(b)
	for i := range h.count {
		switch h.fieldKind(b, i) {
		case LinkKindSingle:
			return true
		case LinkKindList:
			l := readList(h.fieldPayload(b, i))
			for j := range l.count {
				if l.elementHasLinks(j) {
					return true
				}
			}
		case LinkKindPacked:
			if readPacked(h.fieldPayload(b, i)).hasLinks {
				return true
			}
		}
	}
	return false
}

// RecordFieldMask returns the bits in the presence mask of a record
// that correspond to a set of fields. It is used by generated code to
// compute masks of oneofs.
func RecordFieldMask(nums ...Number) uint64 {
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
func WhichRecordField(b []byte, members uint64) Number {
	present := readRecordHeader(b).mask & members &^ recordKindMask
	if present == 0 {
		return 0
	}
	return Number(bits.TrailingZeros64(present) - 1)
}

// RecordField is a field contained in a record.
type RecordField struct {
	Payload  []byte
	LinkKind LinkKind
}

// Record provides access to the fields of a record whose header has been
// validated. It is used by generated code to validate the payloads of
// the fields.
type Record struct {
	data   []byte
	header recordHeader
}

// ParseRecord validates the header of a record.
func ParseRecord(b []byte) (Record, error) {
	h, err := parseRecordHeader(b)
	if err != nil {
		return Record{}, err
	}
	return Record{data: b, header: h}, nil
}

// Fields returns an iterator over the numbers, payloads and link kinds
// of all fields that are present in the record, in field number order.
func (r Record) Fields() iter.Seq2[Number, RecordField] {
	return func(yield func(Number, RecordField) bool) {
		remaining := r.header.mask &^ recordKindMask
		for i := 0; remaining != 0; i++ {
			num := Number(bits.TrailingZeros64(remaining) - 1)
			remaining &= remaining - 1
			if !yield(num, RecordField{
				Payload:  r.header.fieldPayload(r.data, i),
				LinkKind: r.header.fieldKind(r.data, i),
			}) {
				return
			}
		}
	}
}

// CheckOneof returns an error if more than one member of a oneof is
// present in a record.
func (r Record) CheckOneof(members uint64) error {
	if bits.OnesCount64(r.header.mask&members&^recordKindMask) > 1 {
		return OneofError()
	}
	return nil
}

// ComputeRecordSizeBytes returns the total size of a record having a
// given presence mask, whose fields have payloads of a given total
// size. The presence mask must not contain a link kind.
func ComputeRecordSizeBytes(mask uint64, payloadsSizeBytes int) int {
	count := bits.OnesCount64(mask)
	if count == 0 {
		return 0
	}
	// The link kind of the first field is stored in the lowest two
	// bits of the presence mask. These never affect its size.
	return computeContainerSizeBytes(presenceMaskSizeBytes(mask), count-1, payloadsSizeBytes, 2)
}

// AppendRecordHeader appends the presence mask and the cumulative sizes
// of a record to a byte slice. The sizes and link kinds of the fields
// that are present must be provided in field number order. The payloads
// themselves need to be appended separately, in the same order. It is
// used by generated code.
func AppendRecordHeader(dst []byte, mask uint64, sizes []int, kinds []LinkKind) []byte {
	if mask&recordKindMask != 0 {
		panic("presence mask contains a link kind")
	}
	count := bits.OnesCount64(mask)
	if count != len(sizes) || count != len(kinds) {
		panic(fmt.Sprintf("presence mask contains %d fields, while %d sizes and %d kinds were provided", count, len(sizes), len(kinds)))
	}
	if count == 0 {
		return dst
	}
	payloadsSizeBytes := 0
	for _, size := range sizes {
		payloadsSizeBytes += size
	}
	w := widthBytes(ComputeRecordSizeBytes(mask, payloadsSizeBytes), 2)
	dst = appendPresenceMask(dst, mask|uint64(kinds[0]))
	offset := 0
	for i, size := range sizes[:len(sizes)-1] {
		offset += size
		dst = appendListInteger(dst, offset<<2|int(kinds[i+1]), w)
	}
	return dst
}

// AppendRecord appends a record to a byte slice. The sizes and link
// kinds of the payloads of the fields that are present must be provided
// in field number order. The payloads are appended by calling
// appendField, which must append exactly the number of bytes indicated
// by the field's size.
func AppendRecord(dst []byte, mask uint64, sizes []int, kinds []LinkKind, appendField func(dst []byte, index int) []byte) []byte {
	dst = AppendRecordHeader(dst, mask, sizes, kinds)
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
func GetRecordMessage(b []byte, num Number) Message {
	payload, ok := GetRecordSingularField(b, num)
	if !ok {
		return Message{}
	}
	return Message{b: payload}
}

// ForEachRecordField calls a function for every field that is present
// in a validated record, providing the offset of the field's payload
// relative to the start of the enclosing object and the field's link
// kind. It is used by generated code to locate links.
func ForEachRecordField(b []byte, offset int, f func(num Number, payload []byte, payloadOffset int, kind LinkKind)) {
	if len(b) == 0 {
		return
	}
	h := readRecordHeader(b)
	remaining := h.mask &^ recordKindMask
	for i := 0; remaining != 0; i++ {
		num := Number(bits.TrailingZeros64(remaining) - 1)
		remaining &= remaining - 1
		f(num, h.fieldPayload(b, i), offset+h.fieldStart(b, i), h.fieldKind(b, i))
	}
}
