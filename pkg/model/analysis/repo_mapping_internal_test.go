package analysis

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestRepoMapping(t *testing.T) {
	t.Run("ModuleDefault", func(t *testing.T) {
		// Dependencies on modules without a version number
		// should have the canonical repo omitted.
		defaultRepo := getModuleRepoMappingDefault("rules_go")
		require.Equal(t, util.Must(label.NewModule("rules_go")).ToModuleInstance(nil).GetBareCanonicalRepo().String(), defaultRepo)
		mapping := newRepoMapping("rules_go", "rules_go+", defaultRepo)
		require.Empty(t, mapping.GetToCanonicalRepo())
		require.Equal(t, "rules_go+", getRepoMappingCanonicalRepo(util.Must(protorecord.Parse[model_analysis_pb.RepoMappingView](util.Must(protorecord.Marshal(mapping.Build())), protorecord.UnknownLinkTableSize)), defaultRepo))
	})

	t.Run("ModuleNonDefault", func(t *testing.T) {
		// Dependencies on modules with a version number, or
		// with a custom repo name, should be stored explicitly.
		for _, tc := range [][2]string{
			{"rules_go", "rules_go+1.0"},
			{"go", "rules_go+"},
		} {
			defaultRepo := getModuleRepoMappingDefault(tc[0])
			mapping := newRepoMapping(tc[0], tc[1], defaultRepo)
			require.Equal(t, tc[1], mapping.GetToCanonicalRepo())
			require.Equal(t, tc[1], getRepoMappingCanonicalRepo(util.Must(protorecord.Parse[model_analysis_pb.RepoMappingView](util.Must(protorecord.Marshal(mapping.Build())), protorecord.UnknownLinkTableSize)), defaultRepo))
		}
	})

	t.Run("ModuleExtensionDefault", func(t *testing.T) {
		// Repos declared by the module extension should have
		// the canonical repo omitted.
		moduleExtension := util.Must(label.NewCanonicalStarlarkIdentifier("@@rules_foo+//:extensions.bzl%ext")).ToModuleExtension()
		defaultRepo := getModuleExtensionRepoMappingDefault(moduleExtension, "repo")
		require.Equal(t, moduleExtension.GetCanonicalRepoWithModuleExtension(util.Must(label.NewApparentRepo("repo"))).String(), defaultRepo)
		mapping := newRepoMapping("repo", defaultRepo, defaultRepo)
		require.Empty(t, mapping.GetToCanonicalRepo())
		require.Equal(t, defaultRepo, getRepoMappingCanonicalRepo(util.Must(protorecord.Parse[model_analysis_pb.RepoMappingView](util.Must(protorecord.Marshal(mapping.Build())), protorecord.UnknownLinkTableSize)), defaultRepo))
	})
}
