package starlark_test

import (
	"context"
	"errors"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestNewPackageGroupFromVisibility(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)

	encoder := NewMockDeterministicBinaryEncoder(ctrl)
	encoder.EXPECT().GetDecodingParametersSizeBytes().Return(0).AnyTimes()

	t.Run("private", func(t *testing.T) {
		t.Run("Success", func(t *testing.T) {
			packageGroup, err := model_starlark.NewPackageGroupFromVisibility(
				ctx,
				[]label.ResolvedLabel{
					util.Must(label.NewResolvedLabel("@@foo+//visibility:private")),
				},
				encoder,
				util.Must(chunking.NewParameters(1024, 8*1024, util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
				NewMockObjectManagerForTesting(ctrl),
			)
			require.NoError(t, err)
			protorecordtest.RequireEqual(t, (&model_starlark_pb.PackageGroupBuilder{}).
				SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).Build()), packageGroup.Message)
		})

		t.Run("Duplicate", func(t *testing.T) {
			_, err := model_starlark.NewPackageGroupFromVisibility(
				ctx,
				[]label.ResolvedLabel{
					util.Must(label.NewResolvedLabel("@@foo+//visibility:private")),
					util.Must(label.NewResolvedLabel("@@foo+//visibility:private")),
				},
				encoder,
				util.Must(chunking.NewParameters(1024, 8*1024, util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
				NewMockObjectManagerForTesting(ctrl),
			)
			require.EqualError(t, err, "//visibility:private may not be combined with other labels")
		})
	})

	t.Run("public", func(t *testing.T) {
		t.Run("Success", func(t *testing.T) {
			packageGroup, err := model_starlark.NewPackageGroupFromVisibility(
				ctx,
				[]label.ResolvedLabel{
					util.Must(label.NewResolvedLabel("@@foo+//visibility:public")),
				},
				encoder,
				util.Must(chunking.NewParameters(1024, 8*1024, util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
				NewMockObjectManagerForTesting(ctrl),
			)
			require.NoError(t, err)
			protorecordtest.RequireEqual(t, (&model_starlark_pb.PackageGroupBuilder{}).
				SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).
					SetIncludeSubpackages(true).Build()), packageGroup.Message)
		})

		t.Run("Duplicate", func(t *testing.T) {
			_, err := model_starlark.NewPackageGroupFromVisibility(
				ctx,
				[]label.ResolvedLabel{
					util.Must(label.NewResolvedLabel("@@foo+//visibility:public")),
					util.Must(label.NewResolvedLabel("@@foo+//visibility:public")),
				},
				encoder,
				util.Must(chunking.NewParameters(1024, 8*1024, util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
				NewMockObjectManagerForTesting(ctrl),
			)
			require.EqualError(t, err, "//visibility:public may not be combined with other labels")
		})
	})

	t.Run("Mix", func(t *testing.T) {
		objectManager := NewMockObjectManagerForTesting(ctrl)
		objectManager.EXPECT().CaptureCreatedObject(gomock.Any(), gomock.Any()).AnyTimes()

		packageGroup, err := model_starlark.NewPackageGroupFromVisibility(
			ctx,
			[]label.ResolvedLabel{
				// Inclusion of the root package.
				util.Must(label.NewResolvedLabel("@@toplevel1+//:__pkg__")),
				util.Must(label.NewResolvedLabel("@@toplevel2+//:__subpackages__")),
				// If directories are nested, they should both
				// be represented in the resulting message.
				util.Must(label.NewResolvedLabel("@@nested+//foo:__pkg__")),
				util.Must(label.NewResolvedLabel("@@nested+//foo/bar:__pkg__")),
				// If a parent directory uses __subpackages__,
				// there is no need to preserve any children.
				util.Must(label.NewResolvedLabel("@@collapse1+//foo:__subpackages__")),
				util.Must(label.NewResolvedLabel("@@collapse1+//foo/bar:__pkg__")),
				util.Must(label.NewResolvedLabel("@@collapse1+//foo/bar/baz:__pkg__")),
				// If the children are created before the
				// parent, the children should be removed from
				// the resulting tree.
				util.Must(label.NewResolvedLabel("@@collapse2+//foo/bar/baz:__pkg__")),
				util.Must(label.NewResolvedLabel("@@collapse2+//foo/bar:__pkg__")),
				util.Must(label.NewResolvedLabel("@@collapse2+//foo:__subpackages__")),
				// If "foo" is not provided, it should still be
				// created, because "bar" should go inside it.
				util.Must(label.NewResolvedLabel("@@skip+//foo/bar:__pkg__")),
				// As the order of package groups is irrelevant,
				// they should be deduplicated and sorted.
				util.Must(label.NewResolvedLabel("@@packagegroups+//:group1")),
				util.Must(label.NewResolvedLabel("@@packagegroups+//:group3")),
				util.Must(label.NewResolvedLabel("@@packagegroups+//:group2")),
				util.Must(label.NewResolvedLabel("@@packagegroups+//:group4")),
				util.Must(label.NewResolvedLabel("@@packagegroups+//:group4")),
			},
			encoder,
			util.Must(chunking.NewParameters(1<<19, 8*(1<<19), util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
			objectManager,
		)
		require.NoError(t, err)
		protorecordtest.RequireEqual(t, (&model_starlark_pb.PackageGroupBuilder{}).
			SetTree(newSubpackages(
				false,
				newPackage("collapse1+", false, newSubpackages(
					false,
					newPackage("foo", true, newSubpackages(true)),
				)),
				newPackage("collapse2+", false, newSubpackages(
					false,
					newPackage("foo", true, newSubpackages(true)),
				)),
				newPackage("nested+", false, newSubpackages(
					false,
					newPackage("foo", true, newSubpackages(
						false,
						newPackage("bar", true, newSubpackages(false)),
					)),
				)),
				newPackage("skip+", false, newSubpackages(
					false,
					newPackage("foo", false, newSubpackages(
						false,
						newPackage("bar", true, newSubpackages(false)),
					)),
				)),
				newPackage("toplevel1+", true, newSubpackages(false)),
				newPackage("toplevel2+", true, newSubpackages(true)),
			)).
			AddIncludePackageGroups("@@packagegroups+//:group1").
			AddIncludePackageGroups("@@packagegroups+//:group2").
			AddIncludePackageGroups("@@packagegroups+//:group3").
			AddIncludePackageGroups("@@packagegroups+//:group4"), packageGroup.Message)
	})
}

// newSubpackages creates a PackageGroup.Subpackages message whose
// overrides are stored inline, as is the case for small package
// groups. The packages must be sorted by component.
func newSubpackages(includeSubpackages bool, packages ...protorecord.Built[model_starlark_pb.PackageGroup_PackageView]) protorecord.Built[model_starlark_pb.PackageGroup_SubpackagesView] {
	subpackages := (&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).SetIncludeSubpackages(includeSubpackages)
	if len(packages) > 0 {
		nodes := make([]protorecord.Built[model_starlark_pb.PackageGroup_PackageNodeView], 0, len(packages))
		for _, p := range packages {
			nodes = append(nodes, (&model_starlark_pb.PackageGroup_PackageNodeBuilder{}).SetLeaf(p).Build())
		}
		overrides := (&list_pb.ListBuilder[model_starlark_pb.PackageGroup_PackageNodeView]{}).SetElements(protorecord.BuildRepeatedMessage(nodes...))
		subpackages.SetOverrides(
			(&model_core_spill_pb.SpillableListBuilder[model_starlark_pb.PackageGroup_SubpackagesView, model_starlark_pb.PackageGroup_PackageNodeView]{}).
				SetInline(overrides.Build()).
				Build(),
		)
	}
	return subpackages.Build()
}

// newPackage creates a PackageGroup.Package message.
func newPackage(component string, includePackage bool, subpackages protorecord.Built[model_starlark_pb.PackageGroup_SubpackagesView]) protorecord.Built[model_starlark_pb.PackageGroup_PackageView] {
	return (&model_starlark_pb.PackageGroup_PackageBuilder{}).
		SetComponent(component).
		SetIncludePackage(includePackage).
		SetSubpackages(subpackages).
		Build()
}

// fakeSubpackagesReader is a reader of spill objects of type
// PackageGroup.Subpackages that always returns the same object.
type fakeSubpackagesReader struct {
	subpackages model_starlark_pb.PackageGroup_SubpackagesView
	err         error
}

func (r *fakeSubpackagesReader) ReadObject(ctx context.Context, reference model_core.Decodable[object.LocalReference]) (model_core.Message[model_starlark_pb.PackageGroup_SubpackagesView, object.LocalReference], error) {
	if r.err != nil {
		return model_core.Message[model_starlark_pb.PackageGroup_SubpackagesView, object.LocalReference]{}, r.err
	}
	return model_core.NewSimpleMessage[object.LocalReference](r.subpackages), nil
}

func (fakeSubpackagesReader) GetDecodingParametersSizeBytes() int {
	return 0
}

func TestAddPackageToPackageGroup(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)

	encoder := NewMockDeterministicBinaryEncoder(ctrl)
	encoder.EXPECT().GetDecodingParametersSizeBytes().Return(0).AnyTimes()
	chunkingParameters := util.Must(chunking.NewParameters(1<<19, 8*(1<<19), util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1))))
	newPackageGroup := func(labels ...string) *model_starlark_pb.PackageGroupBuilder {
		resolvedLabels := make([]label.ResolvedLabel, 0, len(labels))
		for _, l := range labels {
			resolvedLabels = append(resolvedLabels, util.Must(label.NewResolvedLabel(l)))
		}
		packageGroup, err := model_starlark.NewPackageGroupFromVisibility(ctx, resolvedLabels, encoder, chunkingParameters, NewMockObjectManagerForTesting(ctrl))
		require.NoError(t, err)
		return packageGroup.Message
	}

	t.Run("Inline", func(t *testing.T) {
		for name, testCase := range map[string]struct {
			labels           []string
			canonicalPackage string
			expectedLabels   []string
		}{
			"Added": {
				labels:           []string{"@@a+//x:__pkg__", "@@a+//:group"},
				canonicalPackage: "@@a+//y",
				expectedLabels:   []string{"@@a+//x:__pkg__", "@@a+//y:__pkg__", "@@a+//:group"},
			},
			"AddedToEmpty": {
				labels:           []string{"@@a+//visibility:private"},
				canonicalPackage: "@@a+//x/y",
				expectedLabels:   []string{"@@a+//x/y:__pkg__"},
			},
			"AddedToParent": {
				labels:           []string{"@@a+//x/y:__pkg__"},
				canonicalPackage: "@@a+//x",
				expectedLabels:   []string{"@@a+//x:__pkg__", "@@a+//x/y:__pkg__"},
			},
			"AlreadyIncluded": {
				labels:           []string{"@@a+//x:__pkg__"},
				canonicalPackage: "@@a+//x",
				expectedLabels:   []string{"@@a+//x:__pkg__"},
			},
			"CoveredBySubpackages": {
				labels:           []string{"@@a+//x:__subpackages__"},
				canonicalPackage: "@@a+//x/y",
				expectedLabels:   []string{"@@a+//x:__subpackages__"},
			},
			"Public": {
				labels:           []string{"@@a+//visibility:public"},
				canonicalPackage: "@@a+//x",
				expectedLabels:   []string{"@@a+//visibility:public"},
			},
		} {
			t.Run(name, func(t *testing.T) {
				packageGroup, err := model_starlark.AddPackageToPackageGroup(
					ctx,
					&model_starlark.ValueReaders[object.LocalReference]{},
					model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.PackageGroupView](newPackageGroup(testCase.labels...))),
					util.Must(label.NewCanonicalPackage(testCase.canonicalPackage)),
					encoder,
					chunkingParameters,
					NewMockObjectManagerForTesting(ctrl),
				)
				require.NoError(t, err)
				protorecordtest.RequireEqual(t, newPackageGroup(testCase.expectedLabels...), packageGroup.Message)
			})
		}
	})

	t.Run("SpilledOverrides", func(t *testing.T) {
		// Overrides that are stored in spill objects should be
		// loaded, so that the package can be added to them.
		packageGroup := model_core.NewMessage(
			model_core.MustBuildView[model_starlark_pb.PackageGroupView]((&model_starlark_pb.PackageGroupBuilder{}).
				SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).
					SetOverrides((&model_core_spill_pb.SpillableListBuilder[model_starlark_pb.PackageGroup_SubpackagesView, model_starlark_pb.PackageGroup_PackageNodeView]{}).
						SetSpilled((&model_core_pb.DecodableReferenceBuilder{}).
							SetReference((&model_core_pb.ReferenceBuilder{}).
								SetIndex(0).Build()).Build()).Build()).Build()).
				AddIncludePackageGroups("@@a+//:group")),
			object.OutgoingReferencesList[object.LocalReference]{
				object.MustNewSHA256V1LocalReference("629db2c2c2a8ae9445ffed22cbf2f3b5a89d7062a7eb4cbdf369217b10e99838", 1337, 0, 0, 0),
			},
		)
		spillObject := model_core.MustBuildView[model_starlark_pb.PackageGroupView](newPackageGroup("@@a+//x:__pkg__")).GetTree()
		require.Equal(t, model_core_spill_pb.Spillable_Inline_case, spillObject.GetOverrides().WhichLocation())

		t.Run("Success", func(t *testing.T) {
			result, err := model_starlark.AddPackageToPackageGroup(
				ctx,
				&model_starlark.ValueReaders[object.LocalReference]{
					PackageGroupSubpackages: &fakeSubpackagesReader{subpackages: spillObject},
				},
				packageGroup,
				util.Must(label.NewCanonicalPackage("@@a+//y")),
				encoder,
				chunkingParameters,
				NewMockObjectManagerForTesting(ctrl),
			)
			require.NoError(t, err)
			protorecordtest.RequireEqual(t, newPackageGroup("@@a+//x:__pkg__", "@@a+//y:__pkg__", "@@a+//:group"), result.Message)
		})

		t.Run("ReadFailure", func(t *testing.T) {
			_, err := model_starlark.AddPackageToPackageGroup(
				ctx,
				&model_starlark.ValueReaders[object.LocalReference]{
					PackageGroupSubpackages: &fakeSubpackagesReader{err: errors.New("server offline")},
				},
				packageGroup,
				util.Must(label.NewCanonicalPackage("@@a+//y")),
				encoder,
				chunkingParameters,
				NewMockObjectManagerForTesting(ctrl),
			)
			require.EqualError(t, err, "failed to load overrides: server offline")
		})
	})
}
