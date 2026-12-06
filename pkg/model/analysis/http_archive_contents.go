package analysis

import (
	"context"
	"errors"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (*baseComputer[TReference, TMetadata]) ComputeHTTPArchiveContentsValue(ctx context.Context, key model_analysis_pb.HttpArchiveContents_KeyView, e HTTPArchiveContentsEnvironment[TReference, TMetadata]) (PatchedHTTPArchiveContentsValue[TMetadata], error) {
	httpFileContentsValue := e.GetHTTPFileContentsValue((&model_analysis_pb.HttpFileContents_KeyBuilder{}).
		SetFetchOptions(protorecord.NewEmbedded(key.GetFetchOptions(), noReferences)))
	if !httpFileContentsValue.IsSet() {
		return PatchedHTTPArchiveContentsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	exists := httpFileContentsValue.Message.GetExists()
	if !exists.IsSet() {
		return PatchedHTTPArchiveContentsValue[TMetadata]{}, errors.New("file does not exist")
	}

	archiveContentsValue := e.GetArchiveContentsValue(
		model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) *model_analysis_pb.ArchiveContents_KeyBuilder {
			return (&model_analysis_pb.ArchiveContents_KeyBuilder{}).
				SetArchive(model_core.Patch(e, model_core.Nested(httpFileContentsValue, exists.GetContents())).Merge(patcher)).
				SetFormat(key.GetFormat())
		}),
	)
	if !archiveContentsValue.IsSet() {
		return PatchedHTTPArchiveContentsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	contents := archiveContentsValue.Message.GetContents()
	if !contents.HasMaximumSymlinkEscapementLevels() || contents.GetMaximumSymlinkEscapementLevels() != 0 {
		return PatchedHTTPArchiveContentsValue[TMetadata]{}, errors.New("archive contains one or more symbolic links that potentially escape the archive's root directory")
	}

	return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) *model_analysis_pb.HttpArchiveContents_ValueBuilder {
		return (&model_analysis_pb.HttpArchiveContents_ValueBuilder{}).
			SetExists((&model_analysis_pb.HttpArchiveContents_Value_ExistsBuilder{}).
				SetContents(model_core.Patch(e, model_core.Nested(archiveContentsValue, contents)).Merge(patcher)).
				SetSha256(exists.GetSha256()).Build())
	}), nil
}

// HTTPArchiveContentsEnvironmentForTesting is used to generate mocks
// for unit testing BaseComputer.
type HTTPArchiveContentsEnvironmentForTesting HTTPArchiveContentsEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
