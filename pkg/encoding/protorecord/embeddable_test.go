package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/stretchr/testify/require"
)

func TestEmbeddable(t *testing.T) {
	// Views of messages having option not_directly_embeddable set
	// should not implement Embeddable, meaning that they can't be
	// embedded on their own. Messages containing them can still be
	// embedded.
	_, ok := any(testmessages_pb.NotDirectlyEmbeddableView{}).(protorecord.Embeddable)
	require.False(t, ok)
	_, ok = any(testmessages_pb.ContainsNotDirectlyEmbeddableView{}).(protorecord.Embeddable)
	require.True(t, ok)
}
