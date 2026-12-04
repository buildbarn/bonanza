package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/stretchr/testify/require"
)

func TestFieldNumberForSetter(t *testing.T) {
	t.Run("Message", func(t *testing.T) {
		require.Equal(t, protorecord.FieldNumber(1), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetScalars))
		require.Equal(t, protorecord.FieldNumber(4), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetChild))
		require.Equal(t, protorecord.FieldNumber(14), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetLinkSet))
	})

	t.Run("Oneof", func(t *testing.T) {
		require.Equal(t, protorecord.FieldNumber(10), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetChoiceScalars))
		require.Equal(t, protorecord.FieldNumber(11), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetChoiceLink))
	})
}
