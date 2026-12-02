package protorecord

// span identifies a range of data by its offset and length, relative
// to the start of the data containing it.
type span struct {
	offset uint32
	length uint32
}

// newSpan creates a span ranging from start to end.
func newSpan(start, end int) span {
	return span{offset: uint32(start), length: uint32(end - start)}
}

// end returns the offset at which the span ends.
func (s span) end() uint32 {
	return s.offset + s.length
}

// slice returns the data covered by the span.
func (s span) slice(b []byte) []byte {
	return b[s.offset:s.end():s.end()]
}

// nested converts a span that is relative to the start of the current
// span to one that is relative to the data containing the current span.
func (s span) nested(inner span) span {
	return span{offset: s.offset + inner.offset, length: inner.length}
}
