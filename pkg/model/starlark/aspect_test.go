package starlark_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestAspect(t *testing.T) {
	referenceFormat := util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1))
	valueEncodingOptions := &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
		Context:                  t.Context(),
		ObjectEncoder:            model_encoding.NewChainedDeterministicBinaryEncoder(nil),
		ObjectChunkingParameters: util.Must(chunking.NewParameters(32*1024, 8*32*1024, referenceFormat)),
	}
	const preamble = "A = provider()\nB = provider()\nC = provider()\ndef _impl(target, ctx):\n    pass\n"
	exec := func(t *testing.T, code string) (map[string]eval.Value, error) {
		thread := newTestThread(t)
		thread.SetLocal(model_starlark.LabelResolverKey, NewMockLabelResolver(gomock.NewController(t)))
		return execBzlFile(
			thread,
			util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl")),
			preamble+code,
			nil,
		)
	}
	encodeAspect := func(t *testing.T, code string) model_starlark_pb.Aspect_DefinitionView {
		globals, err := exec(t, code+"\nASPECT = aspect(implementation = _impl, **ARGS)\n")
		require.NoError(t, err)
		identifier := util.Must(label.NewCanonicalStarlarkIdentifier("@@rules+//:defs.bzl%ASPECT"))
		encodedAspect, err := encodeValueView(globals["ASPECT"].(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(newTestThread(t), nil, &identifier, valueEncodingOptions))
		require.NoError(t, err)
		return encodedAspect.Message.GetAspect().GetDefinition()
	}
	attrNames := func(definition model_starlark_pb.Aspect_DefinitionView) []string {
		namedAttrs := definition.GetAttrs()
		names := make([]string, 0, namedAttrs.Len())
		for namedAttr := range namedAttrs.Values() {
			names = append(names, namedAttr.GetName())
		}
		return names
	}

	t.Run("Defaults", func(t *testing.T) {
		definition := encodeAspect(t, "ARGS = {}")
		require.NotNil(t, definition.GetImplementation())
		require.False(t, definition.GetAttrAspects().IsSet())
		require.False(t, definition.GetToolchainsAspects().IsSet())

		// Aspects get the same private attrs as rules, except
		// for the public "toolchains" attr.
		require.Equal(t, []string{"__configuration", "__default_toolchains", "__target_platform"}, attrNames(definition))

		// Toolchains are placed in the default exec group,
		// which is always present.
		require.Equal(t, 1, definition.GetExecGroups().Len())
		require.Equal(t, "", definition.GetExecGroups().At(0).GetName())

		// By default, aspects apply to all targets, but don't
		// see the providers of other aspects.
		require.Equal(t, 1, definition.GetRequiredProviders().Len())
		protorecordtest.RequireEqual(t, &model_starlark_pb.ProviderSetBuilder{}, definition.GetRequiredProviders().At(0))
		require.True(t, definition.GetRequiredAspectProviders().IsEmpty())
		require.False(t, definition.GetPropagationPredicate().IsSet())
	})

	t.Run("AllFields", func(t *testing.T) {
		definition := encodeAspect(t, `
_dep = aspect(implementation = _impl)
def _predicate(ctx):
    return True
ARGS = {
    "apply_to_generating_rules": True,
    "attr_aspects": ["srcs", "deps", "srcs"],
    "attrs": {
        "flag": attr.bool(),
        "count": attr.int(),
        "mode": attr.string(values = ["a", "b"]),
        "_tool": attr.label(cfg = "exec"),
    },
    "fragments": ["cpp"],
    "propagation_predicate": _predicate,
    "provides": [B, A],
    "required_aspect_providers": [[C], [A, B]],
    "required_providers": [A],
    "requires": [_dep, _dep],
    "toolchains": ["//:toolchain_type"],
    "toolchains_aspects": ["//:z_type", "//:toolchain_type"],
}`)
		require.True(t, definition.GetApplyToGeneratingRules())
		protorecordtest.RequireEqual(t, (&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
			SetFixed((&model_starlark_pb.Aspect_PropagationEdges_FixedBuilder{}).
				SetNames(protorecord.BuildRepeatedString("deps", "srcs")).Build()), definition.GetAttrAspects())
		require.Equal(t, []string{"__configuration", "__default_toolchains", "__fragments", "__target_platform", "_tool", "count", "flag", "mode"}, attrNames(definition))
		require.NotNil(t, definition.GetPropagationPredicate())
		require.Equal(t, []string{"@@rules+//:defs.bzl%A", "@@rules+//:defs.bzl%B"}, definition.GetProvides().ToSlice())
		require.Equal(t, 2, definition.GetRequiredAspectProviders().Len())
		protorecordtest.RequireEqual(t, (&model_starlark_pb.ProviderSetBuilder{}).
			SetProviderIdentifiers(protorecord.BuildRepeatedString("@@rules+//:defs.bzl%A", "@@rules+//:defs.bzl%B")), definition.GetRequiredAspectProviders().At(0))
		protorecordtest.RequireEqual(t, (&model_starlark_pb.ProviderSetBuilder{}).
			SetProviderIdentifiers(protorecord.BuildRepeatedString("@@rules+//:defs.bzl%C")), definition.GetRequiredAspectProviders().At(1))
		require.Equal(t, 1, definition.GetRequiredProviders().Len())
		protorecordtest.RequireEqual(t, (&model_starlark_pb.ProviderSetBuilder{}).
			SetProviderIdentifiers(protorecord.BuildRepeatedString("@@rules+//:defs.bzl%A")), definition.GetRequiredProviders().At(0))
		require.Equal(t, []string{"@@rules+//:defs.bzl%_dep"}, definition.GetRequires().ToSlice())
		protorecordtest.RequireEqual(t, (&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
			SetFixed((&model_starlark_pb.Aspect_PropagationEdges_FixedBuilder{}).
				SetNames(protorecord.BuildRepeatedString("@@rules+//:toolchain_type", "@@rules+//:z_type")).Build()), definition.GetToolchainsAspects())
		require.Equal(t, 1, definition.GetExecGroups().Len())
		require.Equal(t, 1, definition.GetExecGroups().At(0).GetExecGroup().GetToolchains().Len())
	})

	t.Run("AttrAspectsWildcard", func(t *testing.T) {
		definition := encodeAspect(t, `ARGS = {"attr_aspects": ["*"]}`)
		protorecordtest.RequireEqual(t, (&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
			SetAll((&wellknown.EmptyBuilder{}).Build()), definition.GetAttrAspects())

		_, err := exec(t, `ASPECT = aspect(implementation = _impl, attr_aspects = ["*", "deps"])`)
		require.ErrorContains(t, err, "for parameter attr_aspects: at index 0: invalid Starlark identifier")
	})

	t.Run("ToolchainsAspectsWildcard", func(t *testing.T) {
		definition := encodeAspect(t, `ARGS = {"toolchains_aspects": ["*"]}`)
		protorecordtest.RequireEqual(t, (&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
			SetAll((&wellknown.EmptyBuilder{}).Build()), definition.GetToolchainsAspects())
	})

	t.Run("PropagationFunctions", func(t *testing.T) {
		definition := encodeAspect(t, `
def _attr_aspects(ctx):
    return ["deps"]
def _toolchains_aspects(ctx):
    return []
ARGS = {
    "attr_aspects": _attr_aspects,
    "toolchains_aspects": _toolchains_aspects,
}`)
		require.NotNil(t, definition.GetAttrAspects().GetFunction())
		require.NotNil(t, definition.GetToolchainsAspects().GetFunction())
	})

	t.Run("EmptyPropagationEdges", func(t *testing.T) {
		definition := encodeAspect(t, `ARGS = {"attr_aspects": [], "toolchains_aspects": []}`)
		require.False(t, definition.GetAttrAspects().IsSet())
		require.False(t, definition.GetToolchainsAspects().IsSet())
	})

	t.Run("InvalidAttrs", func(t *testing.T) {
		_, err := exec(t, `ASPECT = aspect(implementation = _impl, attrs = {"deps": attr.label_list()})`)
		require.ErrorContains(t, err, "attr \"deps\": public aspect attrs must be of type bool, int or string, not label_list")

		_, err = exec(t, `ASPECT = aspect(implementation = _impl, attrs = {"_tool": attr.label(mandatory = True)})`)
		require.ErrorContains(t, err, "attr \"_tool\": private aspect attrs must have a default value")

		_, err = exec(t, `
def _transition_impl(settings, attr):
    return {}
_transition = transition(implementation = _transition_impl, inputs = [], outputs = [])
ASPECT = aspect(implementation = _impl, attrs = {"_tool": attr.label(cfg = _transition)})`)
		require.ErrorContains(t, err, "attr \"_tool\": aspect attrs cannot use user-defined transitions")

		_, err = exec(t, `ASPECT = aspect(implementation = _impl, attrs = {"__configuration": attr.label()})`)
		require.ErrorContains(t, err, "attr \"__configuration\" cannot be declared explicitly")
	})

	t.Run("LabelAttrAspects", func(t *testing.T) {
		// Aspects provided to attr.label() are stored by
		// identifier, preserving their order.
		globals, err := exec(t, `
_a = aspect(implementation = _impl)
_b = aspect(implementation = _impl)
ATTR = attr.label_list(aspects = [_b, _a, _b])`)
		require.NoError(t, err)
		encodedAttr, err := encodeValueView(globals["ATTR"].(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(newTestThread(t), nil, nil, valueEncodingOptions))
		require.NoError(t, err)
		require.Equal(
			t,
			[]string{"@@rules+//:defs.bzl%_b", "@@rules+//:defs.bzl%_a"},
			encodedAttr.Message.GetAttr().GetLabelList().GetListValueOptions().GetAspects().ToSlice(),
		)
	})
}
