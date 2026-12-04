package analysis

import (
	"context"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeDirectoryCreationParametersValue(ctx context.Context, key model_analysis_pb.DirectoryCreationParameters_KeyView, e DirectoryCreationParametersEnvironment[TReference, TMetadata]) (PatchedDirectoryCreationParametersValue[TMetadata], error) {
	buildSpecification := e.GetBuildSpecificationValue(&model_analysis_pb.BuildSpecification_KeyBuilder{})
	if !buildSpecification.IsSet() {
		return PatchedDirectoryCreationParametersValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.DirectoryCreationParameters_ValueBuilder{}).SetDirectoryCreationParameters(
			model_core.Patch(e, model_core.Nested(buildSpecification, buildSpecification.Message.GetDirectoryCreationParameters())).Merge(patcher),
		),
		patcher,
	), nil
}

func (c *baseComputer[TReference, TMetadata]) ComputeDirectoryCreationParametersObject(directoryCreationParameters model_core.Message[model_analysis_pb.DirectoryCreationParameters_ValueView, TReference]) (*model_filesystem.DirectoryCreationParameters, error) {
	return model_filesystem.NewDirectoryCreationParameters(
		directoryCreationParameters.Message.GetDirectoryCreationParameters(),
		c.referenceFormat,
		c.binaryEncoderFactory,
	)
}
