package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestLabelAttrAspects(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	const (
		aspect1 = "@@rules+//:defs.bzl%aspect1"
		aspect2 = "@@rules+//:defs.bzl%aspect2"
		aspect3 = "@@rules+//:defs.bzl%aspect3"
	)
	newEnvironment := func() *MockLabelAttrAspectsEnvironmentForTesting {
		e := NewMockLabelAttrAspectsEnvironmentForTesting(ctrl)
		e.EXPECT().CaptureExistingObject(gomock.Any()).
			DoAndReturn(func(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
				return reference
			}).
			AnyTimes()
		return e
	}
	expectAspect := func(e *MockLabelAttrAspectsEnvironmentForTesting, identifier string, definition *model_starlark_pb.Aspect_DefinitionBuilder) {
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier(identifier)),
		).Return(testMessageBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder{}).
			SetGlobal((&model_starlark_pb.ValueBuilder{}).
				SetAspect((&model_starlark_pb.AspectBuilder{}).
					SetDefinition(definition.Build()).Build()).Build())))).AnyTimes()
	}
	compute := func(e *MockLabelAttrAspectsEnvironmentForTesting, aspectIdentifiers ...string) (model_core.PatchedMessage[*model_analysis_pb.LabelAttrAspects_ValueBuilder, model_core.CreatedObjectTree], error) {
		return bct.computer.ComputeLabelAttrAspectsValue(ctx, testBuilderView[model_analysis_pb.LabelAttrAspects_KeyView]((&model_analysis_pb.LabelAttrAspects_KeyBuilder{}).SetAspectIdentifiers(protorecord.BuildRepeatedString(aspectIdentifiers...))), e)
	}
	boolAttr := (&model_starlark_pb.AttrBuilder{}).
		SetDefault((&model_starlark_pb.ValueBuilder{}).
			SetBool(false).Build()).
		SetBool((&wellknown.EmptyBuilder{}).Build())

	t.Run("Success", func(t *testing.T) {
		// aspect2 requires aspect1, and aspect3 requires
		// aspect2. Each aspect should be preceded by the aspects
		// it requires, and occur only once. Only public attrs are
		// returned.
		e := newEnvironment()
		expectAspect(e, aspect1, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetAttrs(protorecord.BuildRepeatedMessage((&model_starlark_pb.NamedAttrBuilder{}).
				SetName("_private").
				SetAttr(boolAttr.Build()).Build(), (&model_starlark_pb.NamedAttrBuilder{}).
				SetName("public").
				SetAttr(boolAttr.Build()).Build())))
		expectAspect(e, aspect2, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetRequires(protorecord.BuildRepeatedString(aspect1)))
		expectAspect(e, aspect3, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetRequires(protorecord.BuildRepeatedString(aspect2)))

		value, err := compute(e, aspect3, aspect1)
		require.NoError(t, err)
		requireEqualBuilders(t, (&model_analysis_pb.LabelAttrAspects_ValueBuilder{}).
			SetAspects(protorecord.BuildRepeatedMessage(setTestMessages((&model_analysis_pb.LabelAttrAspects_Value_AspectBuilder{}).
				SetIdentifier(aspect1), []*model_starlark_pb.NamedAttrBuilder{(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("public").
				SetAttr(boolAttr.Build())}, (*model_analysis_pb.LabelAttrAspects_Value_AspectBuilder).SetPublicAttrs).Build(), (&model_analysis_pb.LabelAttrAspects_Value_AspectBuilder{}).
				SetIdentifier(aspect2).Build(), (&model_analysis_pb.LabelAttrAspects_Value_AspectBuilder{}).
				SetIdentifier(aspect3).Build())), value.Message)
	})

	t.Run("MissingDefinition", func(t *testing.T) {
		e := newEnvironment()
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier(aspect1)),
		).Return(model_core.Message[model_analysis_pb.CompiledBzlFileGlobal_ValueView, model_core.CreatedObjectTree]{})
		expectAspect(e, aspect2, &model_starlark_pb.Aspect_DefinitionBuilder{})

		_, err := compute(e, aspect1, aspect2)
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})

	t.Run("Cycle", func(t *testing.T) {
		e := newEnvironment()
		expectAspect(e, aspect1, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetRequires(protorecord.BuildRepeatedString(aspect2)))
		expectAspect(e, aspect2, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetRequires(protorecord.BuildRepeatedString(aspect1)))

		_, err := compute(e, aspect1)
		require.EqualError(t, err, "aspect \"@@rules+//:defs.bzl%aspect1\" requires itself, either directly or indirectly")
	})
}
