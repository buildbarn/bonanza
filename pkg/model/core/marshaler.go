package core

import (
	"bonanza.build/pkg/encoding/protorecord"
)

// Marshaler converts values of a given type to a payload, such as the
// contents of an object or the value of a bonanza.model.core.Opaque.
type Marshaler[T any] interface {
	// NewMarshaler converts a native value to a PayloadBuilder.
	// This prevents further access to the value's contents, but
	// does allow it to be passed along in contexts where the data
	// is only expected to be marshaled and stored.
	NewMarshaler(value T) protorecord.PayloadBuilder
}
