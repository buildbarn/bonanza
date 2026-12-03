package analysis

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestRuleTargetAnalysisGetAspectParameters(t *testing.T) {
	referenceFormat := object.SHA256V1ReferenceFormat
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
	a := &ruleTargetAnalysis[object.LocalReference, model_core.CreatedObjectTree]{
		computer: &baseComputer[object.LocalReference, model_core.CreatedObjectTree]{
			referenceFormat: referenceFormat,
		},
		thread:           eval.NewThread(t.Context(), nil),
		analysisEncoders: &Encoders[object.LocalReference]{Encoder: encoder},
		ruleIdentifier:   util.Must(label.NewCanonicalStarlarkIdentifier("@@rules+//:defs.bzl%my_rule")),
		attrValues: map[string]any{
			"flag": eval.Bool(true),
			"mode": eval.String("fast"),
			"off":  eval.Bool(false),
		},
	}
	valueEncodingOptions := &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
		Context:                  t.Context(),
		ObjectEncoder:            encoder,
		ObjectChunkingParameters: util.Must(chunking.NewParameters(32*1024, 8*32*1024, referenceFormat)),
	}
	boolAttr := func(defaultValue bool) *model_starlark_pb.AttrBuilder {
		return (&model_starlark_pb.AttrBuilder{}).
			SetDefault((&model_starlark_pb.ValueBuilder{}).
				SetBool(defaultValue).Build()).
			SetBool((&wellknown.EmptyBuilder{}).Build())
	}
	stringAttr := func(values ...string) *model_starlark_pb.AttrBuilder {
		return (&model_starlark_pb.AttrBuilder{}).
			SetDefault((&model_starlark_pb.ValueBuilder{}).
				SetStr((&model_filesystem_pb.MaybeInlineFileContentsBuilder{}).Build()).Build()).
			SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).
				SetValues(protorecord.BuildRepeatedString(values...)).Build())
	}
	getAspectParameters := func(publicAttrs ...*model_starlark_pb.NamedAttrBuilder) (*model_core.Decodable[model_core.CreatedObject[model_core.CreatedObjectTree]], error) {
		return a.getAspectParameters(
			testMessageBuilderView[model_analysis_pb.LabelAttrAspects_Value_AspectView](model_core.NewSimpleMessage[object.LocalReference](setTestMessages((&model_analysis_pb.LabelAttrAspects_Value_AspectBuilder{}).
				SetIdentifier("@@rules+//:defs.bzl%my_aspect"), publicAttrs, (*model_analysis_pb.LabelAttrAspects_Value_AspectBuilder).SetPublicAttrs))),
			valueEncodingOptions,
		)
	}

	t.Run("NoPublicAttrs", func(t *testing.T) {
		parameters, err := getAspectParameters()
		require.NoError(t, err)
		require.Nil(t, parameters)
	})

	t.Run("DefaultValues", func(t *testing.T) {
		// Values equal to the default value are omitted. If no
		// values remain, no object is created.
		parameters, err := getAspectParameters(
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("flag").
				SetAttr(boolAttr(true).Build()),
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("off").
				SetAttr(boolAttr(false).Build()),
		)
		require.NoError(t, err)
		require.Nil(t, parameters)
	})

	t.Run("NonDefaultValues", func(t *testing.T) {
		parameters, err := getAspectParameters(
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("flag").
				SetAttr(boolAttr(false).Build()),
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("mode").
				SetAttr(stringAttr("fast", "slow").Build()),
		)
		require.NoError(t, err)
		require.NotNil(t, parameters)

		// Equal parameters should yield the same object.
		parameters2, err := getAspectParameters(
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("flag").
				SetAttr(boolAttr(false).Build()),
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("mode").
				SetAttr(stringAttr("fast", "slow").Build()),
		)
		require.NoError(t, err)
		require.Equal(t, parameters.Value.GetLocalReference(), parameters2.Value.GetLocalReference())
	})

	t.Run("MissingRuleAttr", func(t *testing.T) {
		_, err := getAspectParameters(
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("missing").
				SetAttr(boolAttr(false).Build()),
		)
		require.EqualError(t, err, "aspect \"@@rules+//:defs.bzl%my_aspect\" requires rule \"@@rules+//:defs.bzl%my_rule\" to have attr \"missing\"")
	})

	t.Run("DisallowedValue", func(t *testing.T) {
		_, err := getAspectParameters(
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("mode").
				SetAttr(stringAttr("slow").Build()),
		)
		require.EqualError(t, err, "attr \"mode\" of aspect \"@@rules+//:defs.bzl%my_aspect\" does not permit value \"fast\"")
	})

	t.Run("WrongType", func(t *testing.T) {
		_, err := getAspectParameters(
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("mode").
				SetAttr(boolAttr(false).Build()),
		)
		require.ErrorContains(t, err, "attr \"mode\" of aspect \"@@rules+//:defs.bzl%my_aspect\":")
	})
}
