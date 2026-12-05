package analysis

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestCheckRequiredProviders(t *testing.T) {
	const (
		ccInfo     = "@@rules_cc+//cc:defs.bzl%CcInfo"
		javaInfo   = "@@rules_java+//java:defs.bzl%JavaInfo"
		pyInfo     = "@@rules_python+//python:defs.bzl%PyInfo"
		ruleTarget = "@@main+//:rule"
	)
	newProviderInstances := func(providerIdentifiers ...string) protorecord.RepeatedMessage[model_starlark_pb.StructView] {
		providerInstances := make([]model_starlark_pb.StructView, 0, len(providerIdentifiers))
		for _, providerIdentifier := range providerIdentifiers {
			providerInstance := (&model_starlark_pb.StructBuilder{}).SetProviderInstanceProperties(
				(&model_starlark_pb.Provider_InstancePropertiesBuilder{}).SetProviderIdentifier(providerIdentifier).Build(),
			).Build()
			providerInstances = append(providerInstances, util.Must(protorecord.Parse[model_starlark_pb.StructView](
				util.Must(protorecord.Marshal(providerInstance)),
				protorecord.UnknownLinkTableSize,
			)))
		}
		return protorecordtest.NewRepeatedMessage(providerInstances...)
	}
	newProviderSet := func(providerIdentifiers ...string) *model_starlark_pb.ProviderSetBuilder {
		return (&model_starlark_pb.ProviderSetBuilder{}).
			SetProviderIdentifiers(protorecord.BuildRepeatedString(providerIdentifiers...))
	}

	t.Run("EmptySet", func(t *testing.T) {
		// An empty set is satisfied by any target.
		require.NoError(t, checkRequiredProviders(ruleTarget, protorecord.RepeatedMessage[model_starlark_pb.StructView]{}, protosToViews[model_starlark_pb.ProviderSetView]([]*model_starlark_pb.ProviderSetBuilder{newProviderSet()})))
	})

	t.Run("NoSets", func(t *testing.T) {
		// If no sets are provided, no rule targets are
		// accepted.
		require.EqualError(
			t,
			checkRequiredProviders(ruleTarget, newProviderInstances(ccInfo), protorecord.RepeatedMessage[model_starlark_pb.ProviderSetView]{}),
			"target \"@@main+//:rule\" does not have all mandatory providers of any of the sets ",
		)
	})

	t.Run("SingleSetSatisfied", func(t *testing.T) {
		require.NoError(t, checkRequiredProviders(
			ruleTarget,
			newProviderInstances(ccInfo, javaInfo, pyInfo),
			protosToViews[model_starlark_pb.ProviderSetView]([]*model_starlark_pb.ProviderSetBuilder{newProviderSet(ccInfo, pyInfo)}),
		))
	})

	t.Run("SingleSetUnsatisfied", func(t *testing.T) {
		require.EqualError(
			t,
			checkRequiredProviders(
				ruleTarget,
				newProviderInstances(ccInfo),
				protosToViews[model_starlark_pb.ProviderSetView]([]*model_starlark_pb.ProviderSetBuilder{newProviderSet(ccInfo, javaInfo, pyInfo)}),
			),
			"target \"@@main+//:rule\" does not have all mandatory providers of any of the sets [@@rules_cc+//cc:defs.bzl%CcInfo, @@rules_java+//java:defs.bzl%JavaInfo, @@rules_python+//python:defs.bzl%PyInfo]",
		)
	})

	t.Run("MultipleSetsSatisfied", func(t *testing.T) {
		// It is sufficient if one of the sets is satisfied.
		require.NoError(t, checkRequiredProviders(
			ruleTarget,
			newProviderInstances(javaInfo),
			protosToViews[model_starlark_pb.ProviderSetView]([]*model_starlark_pb.ProviderSetBuilder{newProviderSet(ccInfo), newProviderSet(javaInfo)}),
		))
		require.NoError(t, checkRequiredProviders(
			ruleTarget,
			newProviderInstances(ccInfo, javaInfo, pyInfo),
			protosToViews[model_starlark_pb.ProviderSetView]([]*model_starlark_pb.ProviderSetBuilder{newProviderSet(ccInfo, javaInfo), newProviderSet(ccInfo, pyInfo)}),
		))
	})

	t.Run("MultipleSetsInterleaved", func(t *testing.T) {
		// The first set fails on a provider that sorts after a
		// provider of the second set, which is still matched.
		require.NoError(t, checkRequiredProviders(
			ruleTarget,
			newProviderInstances(ccInfo, pyInfo),
			protosToViews[model_starlark_pb.ProviderSetView]([]*model_starlark_pb.ProviderSetBuilder{newProviderSet(ccInfo, javaInfo), newProviderSet(pyInfo)}),
		))
	})

	t.Run("RequiredProviderAfterAllInstances", func(t *testing.T) {
		// A required provider that sorts after all provider
		// instances is missing.
		require.EqualError(
			t,
			checkRequiredProviders(
				ruleTarget,
				newProviderInstances(ccInfo),
				protosToViews[model_starlark_pb.ProviderSetView]([]*model_starlark_pb.ProviderSetBuilder{newProviderSet(ccInfo, pyInfo)}),
			),
			"target \"@@main+//:rule\" does not have all mandatory providers of any of the sets [@@rules_cc+//cc:defs.bzl%CcInfo, @@rules_python+//python:defs.bzl%PyInfo]",
		)
	})

	t.Run("MultipleSetsUnsatisfied", func(t *testing.T) {
		require.EqualError(
			t,
			checkRequiredProviders(
				ruleTarget,
				newProviderInstances(pyInfo),
				protosToViews[model_starlark_pb.ProviderSetView]([]*model_starlark_pb.ProviderSetBuilder{newProviderSet(ccInfo), newProviderSet(javaInfo)}),
			),
			"target \"@@main+//:rule\" does not have all mandatory providers of any of the sets [@@rules_cc+//cc:defs.bzl%CcInfo], [@@rules_java+//java:defs.bzl%JavaInfo]",
		)
	})
}
