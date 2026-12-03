package analysis

import (
	"testing"

	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestGetModuleExtensionRepoMappings(t *testing.T) {
	moduleExtension := util.Must(label.NewCanonicalStarlarkIdentifier("@@rules_foo+//:extensions.bzl%ext")).ToModuleExtension()
	requireMappings := func(t *testing.T, expected, actual []*model_analysis_pb.RepoMappingBuilder) {
		requireEqualBuilders(
			t,
			setTestMessages(&model_analysis_pb.ModuleRepoMapping_ValueBuilder{}, expected, (*model_analysis_pb.ModuleRepoMapping_ValueBuilder).SetMappings),
			setTestMessages(&model_analysis_pb.ModuleRepoMapping_ValueBuilder{}, actual, (*model_analysis_pb.ModuleRepoMapping_ValueBuilder).SetMappings),
		)
	}

	newOverrides := func(overrides ...*model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideBuilder) []model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideView {
		views := make([]model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideView, 0, len(overrides))
		for _, override := range overrides {
			views = append(views, model_core.MustBuildView[model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideView](override))
		}
		return views
	}

	t.Run("NoOverrides", func(t *testing.T) {
		// Repos declared by the module extension map to the
		// default canonical repo, meaning it can be omitted.
		mappings, err := getModuleExtensionRepoMappings(moduleExtension, []string{"a", "b"}, nil)
		require.NoError(t, err)
		requireMappings(t, []*model_analysis_pb.RepoMappingBuilder{
			(&model_analysis_pb.RepoMappingBuilder{}).
				SetFromApparentRepo("a"),
			(&model_analysis_pb.RepoMappingBuilder{}).
				SetFromApparentRepo("b"),
		}, mappings)
	})

	t.Run("Merged", func(t *testing.T) {
		// Injected repos may sort before, in between and
		// after declared repos. Overridden repos should
		// replace the declared ones. Overrides that map to the
		// default canonical repo should have it omitted.
		mappings, err := getModuleExtensionRepoMappings(
			moduleExtension,
			[]string{"b", "d", "f"},
			newOverrides(
				(&model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideBuilder{}).
					SetFromApparentRepo("a").
					SetToCanonicalRepo("inject_a+"),
				(&model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideBuilder{}).
					SetFromApparentRepo("c").
					SetToCanonicalRepo("inject_c+"),
				(&model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideBuilder{}).
					SetFromApparentRepo("d").
					SetToCanonicalRepo("override_d+").
					SetMustExist(true),
				(&model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideBuilder{}).
					SetFromApparentRepo("f").
					SetToCanonicalRepo(moduleExtension.String()+"+f").
					SetMustExist(true),
				(&model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideBuilder{}).
					SetFromApparentRepo("g").
					SetToCanonicalRepo("inject_g+"),
			),
		)
		require.NoError(t, err)
		requireMappings(t, []*model_analysis_pb.RepoMappingBuilder{
			(&model_analysis_pb.RepoMappingBuilder{}).
				SetFromApparentRepo("a").
				SetToCanonicalRepo("inject_a+"),
			(&model_analysis_pb.RepoMappingBuilder{}).
				SetFromApparentRepo("b"),
			(&model_analysis_pb.RepoMappingBuilder{}).
				SetFromApparentRepo("c").
				SetToCanonicalRepo("inject_c+"),
			(&model_analysis_pb.RepoMappingBuilder{}).
				SetFromApparentRepo("d").
				SetToCanonicalRepo("override_d+"),
			(&model_analysis_pb.RepoMappingBuilder{}).
				SetFromApparentRepo("f"),
			(&model_analysis_pb.RepoMappingBuilder{}).
				SetFromApparentRepo("g").
				SetToCanonicalRepo("inject_g+"),
		}, mappings)
	})

	t.Run("OverrideNonexistent", func(t *testing.T) {
		_, err := getModuleExtensionRepoMappings(
			moduleExtension,
			[]string{"a"},
			newOverrides(
				(&model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideBuilder{}).
					SetFromApparentRepo("b").
					SetToCanonicalRepo("override_b+").
					SetMustExist(true),
			),
		)
		require.EqualError(t, err, "module extension \""+moduleExtension.String()+"\" does not declare repo \"b\", yet it is overridden using override_repo(); use inject_repo() to inject a new repo")
	})

	t.Run("InjectExisting", func(t *testing.T) {
		_, err := getModuleExtensionRepoMappings(
			moduleExtension,
			[]string{"a"},
			newOverrides(
				(&model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideBuilder{}).
					SetFromApparentRepo("a").
					SetToCanonicalRepo("inject_a+"),
			),
		)
		require.EqualError(t, err, "module extension \""+moduleExtension.String()+"\" declares repo \"a\", yet it is injected using inject_repo(); use override_repo() to override an existing repo")
	})
}
