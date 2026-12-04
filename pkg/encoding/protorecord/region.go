package protorecord

import (
	"fmt"
	"math"
)

// Region refers to data contained in a Buffer, such as a message or a
// list of messages, by its span within the data of the Buffer. Unlike
// Message, a Region may refer to data that has not been validated. It
// is provided to Parse() methods of generated views, which validate the
// data and return a view that embeds a Message referring to it.
type Region struct {
	buffer *Buffer
	span   span
}

var errBufferTooLarge = fmt.Errorf("data exceeds maximum size of %d bytes", uint32(math.MaxUint32))

// NewRegion places data in a new Buffer, and returns a region spanning
// all of it. The data must not be modified while the region, or any
// views obtained from it, are in use.
func NewRegion(b []byte) (Region, error) {
	if uint64(len(b)) > math.MaxUint32 {
		return Region{}, errBufferTooLarge
	}
	if b == nil {
		b = []byte{}
	}
	return Region{
		buffer: &Buffer{data: b},
		span:   newSpan(0, len(b)),
	}, nil
}

// newValidatedRegion places data that has already been validated in a
// new Buffer, and returns a region spanning all of it.
func newValidatedRegion(b []byte) Region {
	r, err := NewRegion(b)
	if err != nil {
		panic(err)
	}
	return r
}

// nested returns the region of data contained in the current region,
// given its span relative to the start of the current region.
func (r Region) nested(inner span) Region {
	return Region{buffer: r.buffer, span: r.span.nested(inner)}
}

// IsSet returns whether the region refers to a buffer.
func (r Region) IsSet() bool {
	return r.buffer != nil
}

// Raw returns the data contained in the region, or nil if the region
// is not set.
func (r Region) Raw() []byte {
	if r.buffer == nil {
		return nil
	}
	return r.span.slice(r.buffer.data)
}

// ValidatedMessage returns a Message that refers to the data contained
// in the region. It may only be called after the data has been
// validated. It is used by generated code.
func (r Region) ValidatedMessage() Message {
	return Message{region: r}
}
