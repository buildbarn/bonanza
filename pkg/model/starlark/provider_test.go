package starlark_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"
)

func TestProviderSetsSatisfiedBy(t *testing.T) {
	newProviderSet := func(providerIdentifiers ...string) model_starlark_pb.ProviderSetView {
		return model_core.MustBuildView[model_starlark_pb.ProviderSetView]((&model_starlark_pb.ProviderSetBuilder{}).
			SetProviderIdentifiers(protorecord.BuildRepeatedString(providerIdentifiers...)))
	}
	providerIdentifiers := []string{"A", "C", "D"}

	t.Run("NoSets", func(t *testing.T) {
		require.False(t, model_starlark.ProviderSetsSatisfiedBy(protorecord.NewRepeatedMessageFromSlice([]model_starlark_pb.ProviderSetView(nil)), providerIdentifiers))
	})

	t.Run("EmptySet", func(t *testing.T) {
		// An empty set is satisfied by any list of providers.
		require.True(t, model_starlark.ProviderSetsSatisfiedBy(protorecord.NewRepeatedMessageFromSlice([]model_starlark_pb.ProviderSetView{newProviderSet()}), nil))
	})

	t.Run("Satisfied", func(t *testing.T) {
		require.True(t, model_starlark.ProviderSetsSatisfiedBy(protorecord.NewRepeatedMessageFromSlice([]model_starlark_pb.ProviderSetView{newProviderSet("A", "D")}), providerIdentifiers))
		require.True(t, model_starlark.ProviderSetsSatisfiedBy(protorecord.NewRepeatedMessageFromSlice([]model_starlark_pb.ProviderSetView{newProviderSet("B"), newProviderSet("C")}), providerIdentifiers))
	})

	t.Run("Unsatisfied", func(t *testing.T) {
		require.False(t, model_starlark.ProviderSetsSatisfiedBy(protorecord.NewRepeatedMessageFromSlice([]model_starlark_pb.ProviderSetView{newProviderSet("A", "B")}), providerIdentifiers))
		require.False(t, model_starlark.ProviderSetsSatisfiedBy(protorecord.NewRepeatedMessageFromSlice([]model_starlark_pb.ProviderSetView{newProviderSet("E")}), providerIdentifiers))
	})
}
