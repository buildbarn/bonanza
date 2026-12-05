package core

// Unmarshaler converts payloads back to values of a given type.
type Unmarshaler[T any] interface {
	// Unmarshal a payload to its native representation. The
	// degree is the number of outgoing references that are
	// associated with the payload (e.g., the degree of the object
	// containing it). Payloads containing links whose indices
	// don't refer to any of the outgoing references are rejected,
	// so that resolving references contained in the resulting
	// value can't fail.
	Unmarshal(data []byte, degree int) (T, error)
}

type erasedUnmarshaler[T any] struct {
	base Unmarshaler[T]
}

// EraseUnmarshaler converts an Unmarshaler yielding values of a
// concrete type to one that yields values of type any. This can be
// used by code that needs to unmarshal values of different types, while
// leaving it up to the caller to determine which type is used.
//
// If the provided Unmarshaler is comparable, the resulting Unmarshaler
// is comparable as well.
func EraseUnmarshaler[T any](base Unmarshaler[T]) Unmarshaler[any] {
	return erasedUnmarshaler[T]{base: base}
}

func (u erasedUnmarshaler[T]) Unmarshal(data []byte, degree int) (any, error) {
	value, err := u.base.Unmarshal(data, degree)
	if err != nil {
		return nil, err
	}
	return value, nil
}
