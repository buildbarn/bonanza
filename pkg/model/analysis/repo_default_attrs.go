package analysis

import (
	"context"
	"fmt"

	"bonanza.build/pkg/dotbazel"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
)

func (c *baseComputer[TReference, TMetadata]) ComputeRepoDefaultAttrsValue(ctx context.Context, key model_analysis_pb.RepoDefaultAttrs_KeyView, e RepoDefaultAttrsEnvironment[TReference, TMetadata]) (PatchedRepoDefaultAttrsValue[TMetadata], error) {
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)

	canonicalRepo, err := label.NewCanonicalRepo(key.GetCanonicalRepo())
	if err != nil {
		return PatchedRepoDefaultAttrsValue[TMetadata]{}, fmt.Errorf("invalid canonical repo: %w", err)
	}

	repoFileProperties := e.GetFilePropertiesValue((&model_analysis_pb.FileProperties_KeyBuilder{}).
		SetCanonicalRepo(canonicalRepo.String()).
		SetPath(dotbazel.RepoFilename))

	fileReader, gotFileReader := e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
	if !repoFileProperties.IsSet() || !gotFileReader || !gotStarlarkValueEncoders {
		return PatchedRepoDefaultAttrsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Read the contents of REPO.bazel.
	repoFileLabel := canonicalRepo.GetRootPackage().AppendTargetName(dotbazel.RepoTargetName)
	if !repoFileProperties.Message.GetExists().IsSet() {
		return model_core.NewSimplePatchedMessage[TMetadata]((&model_analysis_pb.RepoDefaultAttrs_ValueBuilder{}).
			SetInheritableAttrs(model_starlark.NewDefaultInheritableAttrsBuilder().Build())), nil
	}
	repoFileContentsEntry, err := model_filesystem.NewFileContentsEntry(
		model_core.Nested(repoFileProperties, repoFileProperties.Message.GetExists().GetContents()),
	)
	if err != nil {
		return PatchedRepoDefaultAttrsValue[TMetadata]{}, fmt.Errorf("invalid contents for file %#v: %w", repoFileLabel.String(), err)
	}
	repoFileData, err := fileReader.FileReadAll(ctx, repoFileContentsEntry, 1<<20)
	if err != nil {
		return PatchedRepoDefaultAttrsValue[TMetadata]{}, err
	}

	// Extract the default inheritable attrs from REPO.bazel.
	// Calls to ignore_directories() are discarded, as directories
	// are already ignored by the client when uploading sources.
	return model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (*model_analysis_pb.RepoDefaultAttrs_ValueBuilder, error) {
		thread := eval.NewThread(ctx, eval.Universe())
		thread.Print = func(_ *eval.Thread, msg string) error {
			// TODO: Provide logging sink.
			fmt.Println(msg)
			return nil
		}
		thread.SetLocal(model_starlark.LabelResolverKey, newLabelResolver(e))

		var defaultAttrs model_core.PatchedMessage[*model_starlark_pb.InheritableAttrsBuilder, TMetadata]
		if err := dotbazel.ParseRepo(
			thread,
			string(repoFileData),
			repoFileLabel,
			dotbazel.DiscardCall,
			model_starlark.NewRepoDotBazelRepoFunction[TReference](
				starlarkValueEncoders.Encoder,
				c.chunkingParameters.GetInlinedTreeOptions(),
				e,
				&defaultAttrs,
			),
		); err != nil {
			return nil, fmt.Errorf("failed to parse %#v: %w", repoFileLabel.String(), err)
		}
		if !defaultAttrs.IsSet() {
			defaultAttrs = model_core.NewSimplePatchedMessage[TMetadata](model_starlark.NewDefaultInheritableAttrsBuilder())
		}
		return (&model_analysis_pb.RepoDefaultAttrs_ValueBuilder{}).
			SetInheritableAttrs(defaultAttrs.Merge(patcher).Build()), nil
	})
}
