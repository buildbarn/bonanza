package starlark_test

import (
	"testing"

	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"
)

func TestGetTargetKind(t *testing.T) {
	view := func(t *testing.T, definition *model_starlark_pb.Target_DefinitionBuilder) model_starlark_pb.Target_DefinitionView {
		t.Helper()
		return model_core.MustBuildView[model_starlark_pb.Target_DefinitionView](definition)
	}

	for kind, definition := range map[string]*model_starlark_pb.Target_DefinitionBuilder{
		"alias rule": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetAlias((&model_starlark_pb.AliasBuilder{}).Build()),
		"label_flag rule": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetLabelSetting((&model_starlark_pb.LabelSettingBuilder{}).
				SetFlag(true).Build()),
		"label_setting rule": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetLabelSetting((&model_starlark_pb.LabelSettingBuilder{}).Build()),
		"package group": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetPackageGroup((&model_starlark_pb.PackageGroupBuilder{}).Build()),
		"generated file": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetPredeclaredOutputFileTarget((&model_starlark_pb.PredeclaredOutputFileTargetBuilder{}).Build()),
		"cc_library rule": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
				SetRuleIdentifier("@@rules_cc+//cc:defs.bzl%cc_library").Build()),
		"source file": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetSourceFileTarget((&model_starlark_pb.SourceFileTargetBuilder{}).Build()),
		"test_suite rule": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetTestSuite((&model_starlark_pb.TestSuiteBuilder{}).Build()),
	} {
		t.Run(kind, func(t *testing.T) {
			got, err := model_starlark.GetTargetKind(view(t, definition))
			require.NoError(t, err)
			require.Equal(t, kind, got)
		})
	}

	t.Run("InvalidRuleIdentifier", func(t *testing.T) {
		_, err := model_starlark.GetTargetKind(view(t, (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
				SetRuleIdentifier("cc_library").Build())))
		require.ErrorContains(t, err, "invalid rule identifier \"cc_library\": ")
	})
}
