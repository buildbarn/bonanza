package protorecord

import (
	"errors"
	"unsafe"
)

// Key is a comparable representation of a message that has been built,
// holding its marshaled form. As the encoding of messages is canonical,
// two keys are equal if and only if the messages they were created from
// are equal. This allows messages to be compared using ==, or to be
// used as keys of maps.
//
// Only messages that don't contain any links or fields that are unknown
// to the schema can be converted to keys. The meaning of links depends
// on the table they refer to, which is not part of the key. Unknown
// fields cannot be interpreted, meaning messages whose known fields are
// equal could otherwise yield keys that differ.
//
// The zero value corresponds to an empty message.
type Key[TView ValidatedViewConstructor[TView]] struct {
	data string
}

var (
	errKeyContainsLinks    = errors.New("message contains links")
	errKeyHasUnknownFields = errors.New("message contains fields that are unknown to the schema")
	errKeyMessageNotSet    = errors.New("message is not set")
)

// NewKey converts a message that has been built to a key. This fails
// if the message contains links, or fields that are unknown to the
// schema.
func NewKey[TView ValidatedViewConstructor[TView]](m Built[TView]) (Key[TView], error) {
	switch {
	case !m.IsSet():
		return Key[TView]{}, errKeyMessageNotSet
	case m.flags&PayloadContainsLinks != 0:
		return Key[TView]{}, errKeyContainsLinks
	case m.flags&PayloadContainsLinksOrUnknownFields != 0:
		return Key[TView]{}, errKeyHasUnknownFields
	}
	// The marshaled data isn't referenced by anything else, so it
	// can be converted to a string without copying it.
	data, err := Marshal(m)
	if err != nil {
		return Key[TView]{}, err
	}
	return Key[TView]{data: unsafe.String(unsafe.SliceData(data), len(data))}, nil
}

// NewKeyFromView converts a message backed by a view to a key. It is
// equivalent to embedding the message using NewEmbedded() and calling
// NewKey(), but only copies the data of the message once.
func NewKeyFromView[TView interface {
	ValidatedViewConstructor[TView]
	Embeddable
}](view TView) (Key[TView], error) {
	data := view.Raw()
	switch {
	case data == nil:
		return Key[TView]{}, errKeyMessageNotSet
	case view.ContainsLinks():
		return Key[TView]{}, errKeyContainsLinks
	case view.HasUnknownFields():
		return Key[TView]{}, errKeyHasUnknownFields
	}
	return Key[TView]{data: string(data)}, nil
}

// raw returns the marshaled form of the message, without copying it.
// The returned slice may not be modified.
func (k Key[TView]) raw() []byte {
	return unsafe.Slice(unsafe.StringData(k.data), len(k.data))
}

// View returns a view of the message. The view refers to the data held
// by the key, so it does not need to be copied.
func (k Key[TView]) View() TView {
	var view TView
	return view.FromValidatedRegion(newValidatedRegion(k.raw()))
}

// Built returns the message in built form, so that it can be stored in
// fields of messages under construction.
func (k Key[TView]) Built() Built[TView] {
	return BuildPayload[TView](keyBuilder(k.data))
}

// keyBuilder is a PayloadBuilder for a message held by a key.
type keyBuilder string

func (b keyBuilder) ComputeSize() (uint32, PayloadFlags) {
	return uint32(len(b)), 0
}

func (b keyBuilder) AppendTo(dst []byte) []byte {
	return append(dst, b...)
}
