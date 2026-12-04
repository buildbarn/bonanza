package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	testlinks_pb "bonanza.build/pkg/proto/encoding/protorecord/testlinks"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/stretchr/testify/require"
)

func TestFieldNumberForSetter(t *testing.T) {
	t.Run("Message", func(t *testing.T) {
		require.Equal(t, protorecord.FieldNumber(1), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetScalars))
		require.Equal(t, protorecord.FieldNumber(4), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetChild))
		require.Equal(t, protorecord.FieldNumber(6), protorecord.FieldNumberForSetter((*testlinks_pb.LinksBuilder).SetLinks))
	})

	t.Run("Oneof", func(t *testing.T) {
		require.Equal(t, protorecord.FieldNumber(10), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetChoiceScalars))
		require.Equal(t, protorecord.FieldNumber(4), protorecord.FieldNumberForSetter((*testlinks_pb.LinksBuilder).SetChoiceLink))
	})
}
