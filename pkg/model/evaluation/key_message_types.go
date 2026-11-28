package evaluation

import (
	"fmt"
	"strings"

	"bonanza.build/pkg/encoding/protorecord/reflection"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// getSiblingMessageDescriptor returns the message type that is declared
// next to the message type of a key. Keys of type Foo.Key are expected
// to have sibling message types like Foo.Value and Foo.Progress, which
// is the naming convention that is enforced by generate_computer.
func getSiblingMessageDescriptor(registry *reflection.Registry, keyMessageName, siblingName string) (reflection.MessageDescriptor, error) {
	parent, ok := strings.CutSuffix(keyMessageName, ".Key")
	if !ok {
		return reflection.MessageDescriptor{}, fmt.Errorf("key message type %#v is not named \"Key\"", keyMessageName)
	}
	siblingFullName := parent + "." + siblingName
	descriptor, ok := registry.FindMessageByName(siblingFullName)
	if !ok {
		return reflection.MessageDescriptor{}, status.Errorf(codes.NotFound, "Message type %#v not found", siblingFullName)
	}
	return descriptor, nil
}

// GetValueMessageDescriptor returns the message type of the value that
// belongs to a key. As values in evaluations are stored without type
// information, it is derived from the type of the key: values of keys
// of type Foo.Key have type Foo.Value.
func GetValueMessageDescriptor(registry *reflection.Registry, keyMessageName string) (reflection.MessageDescriptor, error) {
	return getSiblingMessageDescriptor(registry, keyMessageName, "Value")
}

// GetProgressMessageDescriptor returns the message type of the progress
// that is reported while evaluating a key. As progress messages are
// sent without type information, it is derived from the type of the
// key: progress of keys of type Foo.Key has type Foo.Progress.
func GetProgressMessageDescriptor(registry *reflection.Registry, keyMessageName string) (reflection.MessageDescriptor, error) {
	return getSiblingMessageDescriptor(registry, keyMessageName, "Progress")
}
