package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestQueryResult(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	// Apparent repo names should be resolved from the perspective
	// of the root module. The resulting canonical query should be
	// requested in normal form.
	e := NewMockQueryResultEnvironmentForTesting(ctrl)
	e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
	e.EXPECT().GetRootModuleValue(
		eqKey(&model_analysis_pb.RootModule_KeyBuilder{}),
	).Return(testMessageBuilderView[model_analysis_pb.RootModule_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.RootModule_ValueBuilder{}).
		SetRootModuleName("main")))).AnyTimes()
	e.EXPECT().GetCanonicalRepoNameValue(
		eqKey((&model_analysis_pb.CanonicalRepoName_KeyBuilder{}).SetFromCanonicalRepo("main+").SetToApparentRepo("foo")),
	).Return(testMessageBuilderView[model_analysis_pb.CanonicalRepoName_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.CanonicalRepoName_ValueBuilder{}).
		SetToCanonicalRepo("foo+")))).AnyTimes()
	e.EXPECT().GetQueryExpansionValue(
		eqKey((&model_analysis_pb.QueryExpansion_KeyBuilder{}).SetQuery("let v0 = deps(@@foo+//:x) in $v0 - $v0").SetIncludeImplicitDeps(true)),
	).Return(testMessageBuilderView[model_analysis_pb.QueryExpansion_ValueView](newQueryExpansionValue("@@foo+//:x")))
	e.EXPECT().GetTargetValue(
		eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@foo+//:x")),
	).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](newSourceFileTargetValue()))

	value, err := bct.computer.ComputeQueryResultValue(ctx, testMessageBuilderView[model_analysis_pb.QueryResult_KeyView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.QueryResult_KeyBuilder{}).
		SetQuery("deps(@foo//:x) - deps(@@foo+//:x)").
		SetIncludeImplicitDeps(true).
		SetDefinitionDetail(model_analysis_pb.QueryTarget_FULL))).Message, e)
	require.NoError(t, err)
	requireEqualBuilders(t, (&model_analysis_pb.QueryResult_ValueBuilder{}).
		SetTargets(protorecord.BuildRepeatedMessage((&model_analysis_pb.QueryTargetListBuilder{}).
			SetLeaf((&model_analysis_pb.QueryTargetBuilder{}).
				SetLabel("@@foo+//:x").
				SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
					SetSourceFileTarget((&model_starlark_pb.SourceFileTargetBuilder{}).Build()).Build()).Build()).Build())), value.Message)
}
