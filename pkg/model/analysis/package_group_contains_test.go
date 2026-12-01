package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestPackageGroupContains(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	newOverridesObject := func(build func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_starlark_pb.PackageGroup_PackageBuilder) model_core.Decodable[model_core.CreatedObject[model_core.CreatedObjectTree]] {
		return newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.MessageBuilder {
			return (&list_pb.ListBuilder[model_starlark_pb.PackageGroup_PackageView]{}).
				SetElements(protorecord.BuildAll(build(patcher)))
		})
	}

	t.Run("ExternalOverrides", func(t *testing.T) {
		// Overrides that are too large to be stored inline are
		// stored in separate objects, which may be nested. This
		// package group contains @@main+//foo and everything
		// below it.
		// QueryExpansionEnvironment provides all of the
		// functions needed by PackageGroupContains.
		e := NewMockQueryExpansionEnvironmentForTesting(ctrl)
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//:group")),
		).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Target_ValueBuilder {
			return (&model_analysis_pb.Target_ValueBuilder{}).
				SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
					SetPackageGroup((&model_starlark_pb.PackageGroupBuilder{}).
						SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).
							SetOverridesExternal(attachObject(patcher, newOverridesObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_starlark_pb.PackageGroup_PackageBuilder {
								return []*model_starlark_pb.PackageGroup_PackageBuilder{(&model_starlark_pb.PackageGroup_PackageBuilder{}).
									SetComponent("main+").
									SetSubpackages((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).
										SetOverridesExternal(attachObject(patcher, newOverridesObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_starlark_pb.PackageGroup_PackageBuilder {
											return []*model_starlark_pb.PackageGroup_PackageBuilder{(&model_starlark_pb.PackageGroup_PackageBuilder{}).
												SetComponent("foo").
												SetIncludePackage(true).
												SetSubpackages((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).
													SetIncludeSubpackages(true).Build())}
										})).Build()).Build())}
							})).Build()).Build()).Build()).Build())
		}))).AnyTimes()

		for packageName, expected := range map[string]bool{
			"@@main+":            false,
			"@@main+//bar":       false,
			"@@main+//foo":       true,
			"@@main+//foo/bar":   true,
			"@@main+//foobar":    false,
			"@@other+//foo":      false,
			"@@other+//foo/test": false,
		} {
			value, err := bct.computer.ComputePackageGroupContainsValue(ctx, testBuilderView[model_analysis_pb.PackageGroupContains_KeyView]((&model_analysis_pb.PackageGroupContains_KeyBuilder{}).SetPackageGroupLabel("@@main+//:group").SetPackage(packageName)), e)
			require.NoError(t, err, packageName)
			require.Equal(t, expected, testBuilderView[model_analysis_pb.PackageGroupContains_ValueView](value.Message).GetContains(), packageName)
		}
	})
}
