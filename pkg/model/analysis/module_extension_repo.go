package analysis

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

func (*baseComputer[TReference, TMetadata]) ComputeModuleExtensionRepoValue(ctx context.Context, key model_analysis_pb.ModuleExtensionRepo_KeyView, e ModuleExtensionRepoEnvironment[TReference, TMetadata]) (PatchedModuleExtensionRepoValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)

	canonicalRepo, err := label.NewCanonicalRepo(key.GetCanonicalRepo())
	if err != nil {
		return PatchedModuleExtensionRepoValue[TMetadata]{}, fmt.Errorf("invalid repo: %w", err)
	}
	moduleExtension, apparentRepo, ok := canonicalRepo.GetModuleExtension()
	if !ok {
		return PatchedModuleExtensionRepoValue[TMetadata]{}, errors.New("repo does not include a module extension")
	}
	moduleExtensionReposValue := e.GetModuleExtensionReposValue((&model_analysis_pb.ModuleExtensionRepos_KeyBuilder{}).
		SetModuleExtension(moduleExtension.String()))
	if !moduleExtensionReposValue.IsSet() || !gotAnalysisReaders {
		return PatchedModuleExtensionRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	repoName := apparentRepo.String()
	repo, err := btree.FindBySummary(
		ctx,
		analysisReaders.ModuleExtensionReposValueRepo,
		model_core.Nested(moduleExtensionReposValue, moduleExtensionReposValue.Message.GetRepos()),
		repoListSummarizer,
		func(leaf model_starlark_pb.RepoView) int {
			return strings.Compare(repoName, leaf.GetName())
		},
		func(firstKey string) int {
			return strings.Compare(repoName, firstKey)
		},
	)
	if err != nil {
		return PatchedModuleExtensionRepoValue[TMetadata]{}, err
	}
	if !repo.IsSet() {
		return PatchedModuleExtensionRepoValue[TMetadata]{}, errors.New("repo does not exist")
	}

	level := repo.Message
	definition := level.GetDefinition()
	if !definition.IsSet() {
		return PatchedModuleExtensionRepoValue[TMetadata]{}, errors.New("repo does not have a definition")
	}
	patchedDefinition := model_core.Patch(e, model_core.Nested(repo, definition))
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.ModuleExtensionRepo_ValueBuilder{}).SetDefinition(patchedDefinition.Message),
		patchedDefinition.Patcher,
	), nil
}
