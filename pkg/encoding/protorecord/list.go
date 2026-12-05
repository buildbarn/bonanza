package protorecord

import (
	"errors"
	"fmt"
)

// The list layout is used to store sequences of byte strings, such as
// marshaled messages. It permits constant time access to any element.
//
// An empty list is stored as zero bytes. A list containing n > 0
// elements is stored as follows:
//
//   - k = n - 1, the number of sizes that follow.
//   - k cumulative sizes: the offset at which each element but the
//     first starts, relative to the start of the payloads.
//   - The payloads of the n elements, concatenated. The last element
//     runs to the end of the list.
//
// All integers in the header are stored as little endian unsigned
// integers of the same width w. The lowest bit of each integer
// indicates whether the corresponding element contains links to other
// objects: the lowest bit of k for the first element, and the lowest
// bit of each cumulative size for the element starting at that offset.
// A flagged element is a link if it is exactly 4 bytes in size, and a
// record otherwise. The values themselves are shifted left by one bit.
//
// The width w is not stored explicitly. Instead, it is the smallest
// number of bytes for which L < 2^(8w-1), where L is the total size of
// the list. This means that lists of up to 127 bytes in size have a
// per-element overhead of a single byte.

// maximumListWidthBytes is the largest width of the integers in the
// header of a container. As containers are less than 4 GiB in size,
// the integers need at most 32 bits, in addition to the bits that are
// reserved for flags.
const maximumListWidthBytes = 5

// widthBytes returns the width of the integers in the header of a
// container having a given total size, where each integer reserves a
// number of low bits for flags.
func widthBytes(sizeBytes uint32, reservedBits int) int {
	w := 1
	// The shift is evaluated using uint32 arithmetic. This is safe,
	// as w < maximumListWidthBytes bounds it to 8*4-reservedBits.
	for w < maximumListWidthBytes && sizeBytes >= 1<<(8*w-reservedBits) {
		w++
	}
	return w
}

// computeContainerSizeBytes returns the total size of a container
// whose header consists of a fixed part and a number of integers, and
// whose payloads have a given total size. The width depends on the
// total size, which in turn depends on the width. Pick the smallest
// width that is consistent. This is the only width that a decoder
// accepts, as it infers the width from the total size.
//
// Sizes are computed using 64-bit arithmetic, so that sizes of payloads
// that are saturated (see PayloadBuilder) can be added without
// overflowing.
func computeContainerSizeBytes(fixedSizeBytes, integersCount int, payloadsSizeBytes uint64, reservedBits int) uint64 {
	for w := 1; ; w++ {
		sizeBytes := uint64(fixedSizeBytes) + uint64(integersCount)*uint64(w) + payloadsSizeBytes
		if w == maximumListWidthBytes || sizeBytes < 1<<(8*w-reservedBits) {
			return sizeBytes
		}
	}
}

// ListWidthBytes returns the width of the integers in the header of a
// list having a given total size.
func ListWidthBytes(sizeBytes int) int {
	return widthBytes(saturateSizeBytes(uint64(sizeBytes)), 1)
}

// ComputeListSizeBytes returns the total size of a list containing a
// given number of elements, whose payloads have a given total size. The
// size saturates at math.MaxUint32 (see PayloadBuilder).
func ComputeListSizeBytes(elementsCount int, payloadsSizeBytes uint64) uint32 {
	if elementsCount == 0 {
		return 0
	}
	return saturateSizeBytes(computeContainerSizeBytes(0, elementsCount, payloadsSizeBytes, 1))
}

func appendListInteger(dst []byte, value, w int) []byte {
	for i := 0; i < w; i++ {
		dst = append(dst, byte(value>>(8*i)))
	}
	return dst
}

func readListInteger(b []byte) int {
	value := 0
	for i := len(b) - 1; i >= 0; i-- {
		value = value<<8 | int(b[i])
	}
	return value
}

func flagBit(hasLinks bool) int {
	if hasLinks {
		return 1
	}
	return 0
}

// AppendListHeader appends the header of a list to a byte slice. The
// payloads of the elements need to be appended separately, in order.
func AppendListHeader(dst []byte, count, payloadsSizeBytes int, elementSize func(index int) int, elementHasLinks func(index int) bool) []byte {
	if count == 0 {
		return dst
	}
	w := widthBytes(saturateSizeBytes(computeContainerSizeBytes(0, count, uint64(payloadsSizeBytes), 1)), 1)
	dst = appendListInteger(dst, (count-1)<<1|flagBit(elementHasLinks(0)), w)
	offset := 0
	for i := range count - 1 {
		offset += elementSize(i)
		dst = appendListInteger(dst, offset<<1|flagBit(elementHasLinks(i+1)), w)
	}
	return dst
}

// AppendList appends a list to a byte slice. The sizes of the elements
// must be provided up front, as they are stored in the header. The
// payloads of the elements are appended by calling appendElement,
// which must append exactly the number of bytes indicated by the
// element's size.
func AppendList(dst []byte, sizes []int, elementHasLinks func(index int) bool, appendElement func(dst []byte, index int) []byte) []byte {
	payloadsSizeBytes := 0
	for _, size := range sizes {
		payloadsSizeBytes += size
	}
	dst = AppendListHeader(dst, len(sizes), payloadsSizeBytes, func(i int) int { return sizes[i] }, elementHasLinks)
	for i, size := range sizes {
		start := len(dst)
		dst = appendElement(dst, i)
		if len(dst)-start != size {
			panic(fmt.Sprintf("element %d has size %d, while %d bytes were appended", i, size, len(dst)-start))
		}
	}
	return dst
}

// NoLinks can be provided to AppendList() and AppendListHeader() for
// lists whose elements don't contain any links.
func NoLinks(int) bool {
	return false
}

// List provides access to the elements of a list stored in the list
// layout, whose header has been validated.
type List struct {
	region Region
	width  int
	count  int
}

var errListTooSmall = errors.New("list is too small to hold its header")

// ParseList validates the header of a list contained in a region. The
// payloads of the elements are not validated.
func ParseList(r Region) (List, error) {
	data := r.Raw()
	if len(data) == 0 {
		return List{region: r}, nil
	}
	w := ListWidthBytes(len(data))
	if len(data) < w {
		return List{}, errListTooSmall
	}
	k := readListInteger(data[:w]) >> 1
	if k >= len(data)/w {
		return List{}, fmt.Errorf("list header contains %d sizes, which exceeds the size of the list", k)
	}
	l := List{
		region: r,
		width:  w,
		count:  k + 1,
	}
	payloadsSizeBytes := len(data) - l.count*w
	previousOffset := 0
	for i := 1; i <= k; i++ {
		offset := readListInteger(data[i*w:(i+1)*w]) >> 1
		if offset < previousOffset {
			return List{}, fmt.Errorf("element %d starts at offset %d, which is before the start of the preceding element at offset %d", i, offset, previousOffset)
		}
		if offset > payloadsSizeBytes {
			return List{}, fmt.Errorf("element %d starts at offset %d, which exceeds the size of the payloads of %d bytes", i, offset, payloadsSizeBytes)
		}
		previousOffset = offset
	}
	return l, nil
}

// NewValidatedList provides access to the elements of a list contained
// in a region, whose header has already been validated.
func NewValidatedList(r Region) List {
	data := r.Raw()
	if len(data) == 0 {
		return List{region: r}
	}
	w := ListWidthBytes(len(data))
	return List{
		region: r,
		width:  w,
		count:  readListInteger(data[:w])>>1 + 1,
	}
}

// Len returns the number of elements in the list.
func (l List) Len() int {
	return l.count
}

// At returns the region of the payload of the element at a given index.
func (l List) At(index int) Region {
	return l.region.nested(l.elementSpan(index))
}

// header returns the integer stored in the header of the list for the
// element at a given index.
func (l List) header(index int) int {
	start := int(l.region.span.offset) + index*l.width
	return readListInteger(l.region.buffer.data[start : start+l.width])
}

// elementStart returns the offset at which the payload of an element
// starts, relative to the start of the list.
func (l List) elementStart(index int) int {
	start := l.count * l.width
	if index > 0 {
		start += l.header(index) >> 1
	}
	return start
}

// elementSpan returns the span of the payload of the element at a
// given index, relative to the start of the list.
func (l List) elementSpan(index int) span {
	start, end := l.elementStart(index), int(l.region.span.length)
	if index < l.count-1 {
		end = l.elementStart(index + 1)
	}
	return newSpan(start, end)
}

// elementHasLinks returns whether the element at a given index is
// flagged as containing links.
func (l List) elementHasLinks(index int) bool {
	return l.header(index)&1 != 0
}

// ForEachListElement calls a function for every element of a list that
// has already been validated and is flagged as containing links,
// providing the offset of the element relative to the start of the
// enclosing object. offset is the offset of the list relative to the
// start of the enclosing object. It is used to locate links.
func ForEachListElement(r Region, offset int, f func(element Region, elementOffset int)) {
	l := NewValidatedList(r)
	for i := range l.count {
		if l.elementHasLinks(i) {
			f(l.At(i), offset+l.elementStart(i))
		}
	}
}
