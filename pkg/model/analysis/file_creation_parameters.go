package analysis

import (
	"context"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeFileCreationParametersValue(ctx context.Context, key model_analysis_pb.FileCreationParameters_KeyView, e FileCreationParametersEnvironment[TReference, TMetadata]) (PatchedFileCreationParametersValue[TMetadata], error) {
	buildSpecification := e.GetBuildSpecificationValue(&model_analysis_pb.BuildSpecification_KeyBuilder{})
	if !buildSpecification.IsSet() {
		return PatchedFileCreationParametersValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.FileCreationParameters_ValueBuilder{}).SetFileCreationParameters(
			model_core.Patch(e, model_core.Nested(buildSpecification, buildSpecification.Message.GetFileCreationParameters())).Merge(patcher),
		),
		patcher,
	), nil
}

func (c *baseComputer[TReference, TMetadata]) ComputeFileCreationParametersObject(fileCreationParameters model_core.Message[model_analysis_pb.FileCreationParameters_ValueView, TReference]) (*model_filesystem.FileCreationParameters, error) {
	return model_filesystem.NewFileCreationParameters(
		fileCreationParameters.Message.GetFileCreationParameters(),
		c.referenceFormat,
		c.binaryEncoderFactory,
	)
}
