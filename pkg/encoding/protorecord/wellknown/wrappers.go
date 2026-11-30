package wellknown

import (
	"bonanza.build/pkg/encoding/protorecord"
)

// NewStringValue creates a google.protobuf.StringValue message holding
// a string. This message can be used to store strings in places that
// require a message, such as the leaves of B-trees.
func NewStringValue(value string) protorecord.Built[StringValueView] {
	return (&StringValueBuilder{}).SetValue(value).Build()
}
