package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestPackageGroupContains(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	t.Run("SpilledOverrides", func(t *testing.T) {
		// Overrides that are too large to be stored inline are
		// stored in spill objects, which may be nested. This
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
							SetOverrides(newSpilledPackageGroupOverrides(patcher, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_starlark_pb.PackageGroup_PackageBuilder {
								return []*model_starlark_pb.PackageGroup_PackageBuilder{(&model_starlark_pb.PackageGroup_PackageBuilder{}).
									SetComponent("main+").
									SetSubpackages((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).
										SetOverrides(newSpilledPackageGroupOverrides(patcher, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_starlark_pb.PackageGroup_PackageBuilder {
											return []*model_starlark_pb.PackageGroup_PackageBuilder{(&model_starlark_pb.PackageGroup_PackageBuilder{}).
												SetComponent("foo").
												SetIncludePackage(true).
												SetSubpackages((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).
													SetIncludeSubpackages(true).Build())}
										})).Build())}
							})).Build()).Build()).Build())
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

// newInlinePackageGroupOverrides creates the value of field
// PackageGroup.Subpackages.overrides, containing a list of packages
// that is stored inline. The packages must be sorted by component.
func newInlinePackageGroupOverrides(packages []*model_starlark_pb.PackageGroup_PackageBuilder) protorecord.Built[model_core_spill_pb.SpillableListView[model_starlark_pb.PackageGroup_SubpackagesView, model_starlark_pb.PackageGroup_PackageNodeView]] {
	nodes := make([]protorecord.Built[model_starlark_pb.PackageGroup_PackageNodeView], 0, len(packages))
	for _, p := range packages {
		nodes = append(nodes, (&model_starlark_pb.PackageGroup_PackageNodeBuilder{}).SetLeaf(p.Build()).Build())
	}
	return (&model_core_spill_pb.SpillableListBuilder[model_starlark_pb.PackageGroup_SubpackagesView, model_starlark_pb.PackageGroup_PackageNodeView]{}).
		SetInline((&list_pb.ListBuilder[model_starlark_pb.PackageGroup_PackageNodeView]{}).SetElements(protorecord.BuildRepeatedMessage(nodes...)).Build()).
		Build()
}

// newSpilledPackageGroupOverrides is identical to
// newInlinePackageGroupOverrides(), except that the list of packages is
// stored in a spill object.
func newSpilledPackageGroupOverrides(
	patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree],
	build func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_starlark_pb.PackageGroup_PackageBuilder,
) protorecord.Built[model_core_spill_pb.SpillableListView[model_starlark_pb.PackageGroup_SubpackagesView, model_starlark_pb.PackageGroup_PackageNodeView]] {
	return (&model_core_spill_pb.SpillableListBuilder[model_starlark_pb.PackageGroup_SubpackagesView, model_starlark_pb.PackageGroup_PackageNodeView]{}).
		SetSpilled(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
			return (&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).
				SetOverrides(newInlinePackageGroupOverrides(build(patcher)))
		})).Build()).
		Build()
}
