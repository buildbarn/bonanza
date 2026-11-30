package analysis

import (
	"context"
	"errors"
	"fmt"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
)

func (c *baseComputer[TReference, TMetadata]) ComputeModuleExtensionRepoMappingValue(ctx context.Context, key model_analysis_pb.ModuleExtensionRepoMapping_KeyView, e ModuleExtensionRepoMappingEnvironment[TReference, TMetadata]) (PatchedModuleExtensionRepoMappingValue[TMetadata], error) {
	moduleExtension, err := label.NewModuleExtension(key.GetModuleExtension())
	if err != nil {
		return PatchedModuleExtensionRepoMappingValue[TMetadata]{}, fmt.Errorf("invalid module extension %#v: %w", key.GetModuleExtension(), err)
	}

	analysisEncoders, gotAnalysisEncoders := getAnalysisEncoders(e)
	moduleExtensionReposValue := e.GetModuleExtensionReposValue((&model_analysis_pb.ModuleExtensionRepos_KeyBuilder{}).
		SetModuleExtension(key.GetModuleExtension()))

	// The root module may override repos declared by the module
	// extension, or inject additional ones, using override_repo()
	// and inject_repo(). Repos declared using use_repo_rule()
	// cannot be overridden.
	var overrides []model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideView
	gotOverrides := true
	if !moduleExtension.IsRepoRules() {
		moduleExtensionRepoOverridesValue := e.GetModuleExtensionRepoOverridesValue((&model_analysis_pb.ModuleExtensionRepoOverrides_KeyBuilder{}).
			SetModuleExtension(key.GetModuleExtension()))
		gotOverrides = moduleExtensionRepoOverridesValue.IsSet()
		if gotOverrides {
			overrides = moduleExtensionRepoOverridesValue.Message.GetOverrides().ToSlice()
		}
	}

	if !moduleExtensionReposValue.IsSet() || !gotAnalysisEncoders || !gotOverrides {
		return PatchedModuleExtensionRepoMappingValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	var repoNames []string
	var errIter error
	for entry := range btree.AllLeaves(
		ctx,
		analysisEncoders.Readers.ModuleExtensionReposValueRepo,
		model_core.Nested(moduleExtensionReposValue, moduleExtensionReposValue.Message.GetRepos()),
		func(entry model_core.Message[model_analysis_pb.RepoListView, TReference]) (model_core_pb.DecodableReferenceView, error) {
			return entry.Message.GetParent().GetReference(), nil
		},
		&errIter,
	) {
		leaf := entry.Message.GetLeaf()
		if !leaf.IsSet() {
			return PatchedModuleExtensionRepoMappingValue[TMetadata]{}, errors.New("not a valid leaf entry")
		}
		repoNames = append(repoNames, leaf.GetName())
	}
	if errIter != nil {
		return PatchedModuleExtensionRepoMappingValue[TMetadata]{}, errIter
	}

	mappings, err := getModuleExtensionRepoMappings(moduleExtension, repoNames, overrides)
	if err != nil {
		return PatchedModuleExtensionRepoMappingValue[TMetadata]{}, err
	}

	// Store all mappings in a B-tree, as module extensions may
	// declare many repos.
	treeBuilder := btree.NewSchemaBuilder(
		c.btreeContext(ctx, e, analysisEncoders),
		btree.Summarizer[model_analysis_pb.RepoMappingView, model_analysis_pb.RepoMappingListSummaryView, string](repoMappingListSummarizer),
	)
	defer treeBuilder.Discard()
	for _, mapping := range mappings {
		if err := treeBuilder.PushLeaf(
			model_core.NewSimplePatchedMessage[TMetadata](mapping.Build()),
			mapping.GetFromApparentRepo(),
		); err != nil {
			return PatchedModuleExtensionRepoMappingValue[TMetadata]{}, err
		}
	}
	mappingsList, err := treeBuilder.FinalizeList()
	if err != nil {
		return PatchedModuleExtensionRepoMappingValue[TMetadata]{}, err
	}

	value := (&model_analysis_pb.ModuleExtensionRepoMapping_ValueBuilder{}).SetMappings(btree.BuildAll(mappingsList.Message))
	return model_core.NewPatchedMessage(value, mappingsList.Patcher), nil
}

// repoMappingListSummarizer is the summarizer of B-trees of type
// RepoMappingList, whose parent nodes hold the apparent name of the
// first repo contained in them.
var repoMappingListSummarizer = btree.FirstKeySummarizer[model_analysis_pb.RepoMappingView, model_analysis_pb.RepoMappingListSummaryView, string]{
	LeafKey:   model_analysis_pb.RepoMappingView.GetFromApparentRepo,
	ParentKey: model_analysis_pb.RepoMappingListSummaryView.GetFirstFromApparentRepo,
	BuildKey: func(firstFromApparentRepo string) protorecord.Built[model_analysis_pb.RepoMappingListSummaryView] {
		return (&model_analysis_pb.RepoMappingListSummaryBuilder{}).SetFirstFromApparentRepo(firstFromApparentRepo).Build()
	},
}

// getModuleExtensionRepoMappings merges the names of the repos declared
// by a module extension with the overrides and injected repos provided
// by the root module. Both lists must be sorted by apparent repo name.
func getModuleExtensionRepoMappings(moduleExtension label.ModuleExtension, repoNames []string, overrides []model_analysis_pb.ModuleExtensionRepoOverrides_Value_OverrideView) ([]*model_analysis_pb.RepoMappingBuilder, error) {
	mappings := make([]*model_analysis_pb.RepoMappingBuilder, 0, len(repoNames)+len(overrides))
	for len(repoNames) > 0 || len(overrides) > 0 {
		if len(overrides) > 0 && (len(repoNames) == 0 || overrides[0].GetFromApparentRepo() <= repoNames[0]) {
			override := overrides[0]
			exists := len(repoNames) > 0 && override.GetFromApparentRepo() == repoNames[0]
			if override.GetMustExist() && !exists {
				return nil, fmt.Errorf("module extension %#v does not declare repo %#v, yet it is overridden using override_repo(); use inject_repo() to inject a new repo", moduleExtension.String(), override.GetFromApparentRepo())
			}
			if !override.GetMustExist() && exists {
				return nil, fmt.Errorf("module extension %#v declares repo %#v, yet it is injected using inject_repo(); use override_repo() to override an existing repo", moduleExtension.String(), override.GetFromApparentRepo())
			}
			mappings = append(mappings, newRepoMapping(
				override.GetFromApparentRepo(),
				override.GetToCanonicalRepo(),
				getModuleExtensionRepoMappingDefault(moduleExtension, override.GetFromApparentRepo()),
			))
			overrides = overrides[1:]
			if exists {
				repoNames = repoNames[1:]
			}
		} else {
			// Repo declared by the module extension, which
			// maps to the default canonical repo.
			mappings = append(mappings, (&model_analysis_pb.RepoMappingBuilder{}).SetFromApparentRepo(repoNames[0]))
			repoNames = repoNames[1:]
		}
	}
	return mappings, nil
}
