package codegen

import (
	"strings"
	"testing"

	descriptor_pb "bonanza.build/pkg/proto/encoding/protorecord/descriptor"

	"github.com/stretchr/testify/require"
)

func TestDescriptorKinds(t *testing.T) {
	// As this package is used by protoc-gen-go-view, which
	// generates the code for the schema of descriptors, it cannot
	// depend on that code. The values of the kinds of fields that
	// are written to descriptors are therefore declared
	// separately. They must match the values of enum
	// FieldRecord.Kind.
	require.Len(t, descriptorKinds, len(descriptor_pb.FieldRecord_Kind_name)-1)
	for kind, value := range descriptorKinds {
		name := strings.ToUpper(kind.String())
		expected, ok := descriptor_pb.FieldRecord_Kind_value[name]
		require.True(t, ok, "enum FieldRecord.Kind has no value named %s", name)
		require.Equal(t, uint64(expected), value, name)
	}
}
