package analysis

import (
	"context"
	"errors"
	"fmt"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_parser "bonanza.build/pkg/model/parser"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
)

func (c *baseComputer[TReference, TMetadata]) ComputeTargetActionResultValue(ctx context.Context, key model_core.Message[model_analysis_pb.TargetActionResult_KeyView, TReference], e TargetActionResultEnvironment[TReference, TMetadata]) (PatchedTargetActionResultValue[TMetadata], error) {
	id := model_core.Nested(key, key.Message.GetId())
	if !id.Message.IsSet() {
		return PatchedTargetActionResultValue[TMetadata]{}, errors.New("no target action identifier specified")
	}
	patchedID1 := model_core.Patch(e, id)
	action := e.GetTargetActionValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.TargetAction_KeyBuilder{}).
				SetId(patchedID1.Message),
			patchedID1.Patcher,
		),
	)
	patchedID2 := model_core.Patch(e, id)
	command := e.GetTargetActionCommandValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.TargetActionCommand_KeyBuilder{}).
				SetId(patchedID2.Message),
			patchedID2.Patcher,
		),
	)
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
	patchedID3 := model_core.Patch(e, id)
	inputRoot := e.GetTargetActionInputRootValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.TargetActionInputRoot_KeyBuilder{}).
				SetId(patchedID3.Message),
			patchedID3.Patcher,
		),
	)
	if !action.IsSet() || !command.IsSet() || !gotActionEncoders || !gotDirectoryReaders || !inputRoot.IsSet() {
		return PatchedTargetActionResultValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	actionDefinition := action.Message.GetDefinition()
	if !actionDefinition.IsSet() {
		return PatchedTargetActionResultValue[TMetadata]{}, errors.New("action definition missing")
	}

	referenceFormat := c.referenceFormat
	createdAction, err := model_core.MarshalAndEncodeDeterministic(
		model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) protorecord.PayloadBuilder {
			return (&model_command_pb.ActionBuilder{}).
				SetCommandReference(model_core.Patch(e, model_core.Nested(command, command.Message.GetCommandReference())).Merge(patcher)).
				SetInputRootReference(model_core.Patch(e, model_core.Nested(inputRoot, inputRoot.Message.GetInputRootReference())).Merge(patcher))
		}),
		referenceFormat,
		actionEncoders.Encoder,
	)
	if err != nil {
		return PatchedTargetActionResultValue[TMetadata]{}, fmt.Errorf("failed to create action: %w", err)
	}

	actionResultKey, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (*model_analysis_pb.SuccessfulActionResult_KeyBuilder, error) {
		actionReference, err := patcher.CaptureAndAddDecodableReference(ctx, createdAction, e)
		if err != nil {
			return nil, err
		}
		// TODO: Should we make the execution
		// timeout on build actions configurable?
		// Bazel with REv2 does not set this field
		// for build actions, relying on the cluster
		// to pick a default.
		return (&model_analysis_pb.SuccessfulActionResult_KeyBuilder{}).
			SetExecuteRequest((&model_analysis_pb.ExecuteRequestBuilder{}).
				SetExecutionTimeout((&wellknown.DurationBuilder{}).SetSeconds(3600).Build()).
				SetActionReference(actionReference.Build()).
				SetPlatformPkixPublicKey(actionDefinition.GetPlatformPkixPublicKey()).Build()), nil
	})
	if err != nil {
		return PatchedTargetActionResultValue[TMetadata]{}, fmt.Errorf("failed to create action result key: %w", err)
	}
	actionResult := e.GetSuccessfulActionResultValue(actionResultKey)
	if !actionResult.IsSet() {
		return PatchedTargetActionResultValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	outputs, err := model_parser.MaybeDereference(
		ctx,
		directoryReaders.CommandOutputs,
		model_core.Nested(actionResult, actionResult.Message.GetOutputsReference()),
	)
	if err != nil {
		return PatchedTargetActionResultValue[TMetadata]{}, fmt.Errorf("failed to obtain outputs from action result: %w", err)
	}
	// Copy the output root into the value as is, without
	// unmarshaling it.
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	value := &model_analysis_pb.TargetActionResult_ValueBuilder{}
	createMetadata := model_core.NewExistingObjectMetadataCreator(outputs.OutgoingReferences, e)
	for entry := range outputs.Message.GetOutputRoot().Values() {
		value.AddOutputRoot(model_core.EmbedView(patcher, model_core.Nested(outputs, entry), createMetadata))
	}
	return model_core.NewPatchedMessage(value, patcher), nil
}
