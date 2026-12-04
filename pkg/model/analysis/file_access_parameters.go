package analysis

import (
	"context"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	"bonanza.build/pkg/storage/object"
)

func (baseComputer[TReference, TMetadata]) ComputeFileAccessParametersValue(ctx context.Context, key model_analysis_pb.FileAccessParameters_KeyView, e FileAccessParametersEnvironment[TReference, TMetadata]) (PatchedFileAccessParametersValue[TMetadata], error) {
	fileCreationParameters := e.GetFileCreationParametersValue(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
	if !fileCreationParameters.IsSet() {
		return PatchedFileAccessParametersValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.FileAccessParameters_ValueBuilder{}).SetFileAccessParameters(
			model_core.Patch(e, model_core.Nested(fileCreationParameters, fileCreationParameters.Message.GetFileCreationParameters().GetAccess())).Merge(patcher),
		),
		patcher,
	), nil
}

func (c *baseComputer[TReference, TMetadata]) ComputeFileAccessParametersObject(fileAccessParametersValue model_core.Message[model_analysis_pb.FileAccessParameters_ValueView, TReference]) (*model_filesystem.FileReader[TReference], error) {
	return model_filesystem.NewFileReaderFromView(
		fileAccessParametersValue.Message.GetFileAccessParameters(),
		c.referenceFormat,
		c.binaryEncoderFactory,
		c.parsedObjectPoolIngester,
		c.objectStoreSemaphore,
	)
}

// getFileReader returns the FileReader that can be used to read the
// contents of files, and strings that are too large to be stored
// inline. If it is not available yet, ok is set to false.
func getFileReader[TReference object.BasicReference](e FileAccessParametersObjectGetter[TReference]) (*model_filesystem.FileReader[TReference], bool) {
	return e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
}
