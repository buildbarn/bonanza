package format

import (
	"encoding"
)

// Raw is a Format for payloads containing
// arbitrary binary data, such as file contents.
type Raw struct{}

var (
	_ Marshaler[[]byte]   = Raw{}
	_ Unmarshaler[[]byte] = Raw{}
)

// Format returns the format of the payloads.
func (Raw) Format() Format {
	return RawFormat
}

// Unmarshal returns the payload as is. As the payload is opaque, the
// degree is ignored.
func (Raw) Unmarshal(data []byte, degree int) ([]byte, error) {
	return data, nil
}

// NewMarshaler converts a byte slice to a BinaryMarshaler that returns
// the original byte slice when marshaled.
func (Raw) NewMarshaler(value []byte) encoding.BinaryMarshaler {
	return rawBinaryMarshaler{data: value}
}

type rawBinaryMarshaler struct {
	data []byte
}

func (rm rawBinaryMarshaler) MarshalBinary() ([]byte, error) {
	return rm.data, nil
}
