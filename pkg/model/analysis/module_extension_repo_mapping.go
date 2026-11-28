package analysis

import (
	"context"
	"errors"
	"fmt"

	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"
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
		func(entry model_core.Message[model_analysis_pb.ModuleExtensionRepos_Value_RepoView, TReference]) (model_core_pb.DecodableReferenceView, error) {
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
	treeBuilder := btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			c.chunkingParameters,
			/* isParent = */ func(node repoMappingNode) bool {
				return node.isParent
			},
		),
		btree.NewObjectCreatingNodeMerger(
			analysisEncoders.Encoder,
			c.referenceFormat,
			/* parentNodeComputer = */ btree.Capturing(ctx, e, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], childNodes model_core.Message[[]repoMappingNode, object.LocalReference]) model_core.PatchedMessage[repoMappingNode, TMetadata] {
				firstFromApparentRepo := childNodes.Message[0].firstFromApparentRepo
				patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
				return model_core.NewPatchedMessage(
					repoMappingNode{
						ModuleExtensionRepoMapping_Value_MappingBuilder: (&model_analysis_pb.ModuleExtensionRepoMapping_Value_MappingBuilder{}).SetParent(
							(&model_analysis_pb.ModuleExtensionRepoMapping_Value_Mapping_ParentBuilder{}).
								SetReference(patcher.AddDecodableReference(createdObject).Build()).
								SetFirstFromApparentRepo(firstFromApparentRepo).Build(),
						),
						firstFromApparentRepo: firstFromApparentRepo,
						isParent:              true,
					},
					patcher,
				)
			}),
		),
	)
	for _, mapping := range mappings {
		if err := treeBuilder.PushChild(model_core.NewSimplePatchedMessage[TMetadata](
			repoMappingNode{
				ModuleExtensionRepoMapping_Value_MappingBuilder: (&model_analysis_pb.ModuleExtensionRepoMapping_Value_MappingBuilder{}).SetLeaf(mapping.Build()),
				firstFromApparentRepo:                           mapping.GetFromApparentRepo(),
			},
		)); err != nil {
			return PatchedModuleExtensionRepoMappingValue[TMetadata]{}, err
		}
	}
	mappingsList, err := treeBuilder.FinalizeList()
	if err != nil {
		return PatchedModuleExtensionRepoMappingValue[TMetadata]{}, err
	}

	value := &model_analysis_pb.ModuleExtensionRepoMapping_ValueBuilder{}
	for _, node := range mappingsList.Message {
		value.AddMappings(node.ModuleExtensionRepoMapping_Value_MappingBuilder.Build())
	}
	return model_core.NewPatchedMessage(value, mappingsList.Patcher), nil
}

// repoMappingNode is a node of a B-tree of mappings of repos declared
// by a module extension that is under construction.
type repoMappingNode struct {
	*model_analysis_pb.ModuleExtensionRepoMapping_Value_MappingBuilder

	firstFromApparentRepo string
	isParent              bool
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
