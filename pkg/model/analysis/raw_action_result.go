package analysis

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"

	"bonanza.build/pkg/crypto"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_encoding "bonanza.build/pkg/model/encoding"
	"bonanza.build/pkg/model/evaluation"
	model_executewithstorage "bonanza.build/pkg/model/executewithstorage"
	model_format "bonanza.build/pkg/model/format"
	encryptedaction_pb "bonanza.build/pkg/proto/encryptedaction"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	"bonanza.build/pkg/remoteexecution"
	"bonanza.build/pkg/storage/object"
)

var commandActionObjectFormat = model_format.NewProto[model_command_pb.ActionView]().Format()

func (c *baseComputer[TReference, TMetadata]) ComputeRawActionResultValue(ctx context.Context, key model_core.Message[model_analysis_pb.RawActionResult_KeyView, TReference], e RawActionResultEnvironment[TReference, TMetadata]) (PatchedRawActionResultValue[TMetadata], error) {
	actionEncodersValue := e.GetActionEncodersValue(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	if !actionEncodersValue.IsSet() || !gotActionEncoders {
		return PatchedRawActionResultValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Obtain the public key of the target platform, which is used
	// to route the request to the right worker and to encrypt the
	// action.
	executeRequest := model_core.Nested(key, key.Message.GetExecuteRequest())
	if !executeRequest.Message.IsSet() {
		return PatchedRawActionResultValue[TMetadata]{}, errors.New("no execute request specified")
	}
	platformECDHPublicKey, err := crypto.ParsePKIXECDHPublicKey(executeRequest.Message.GetPlatformPkixPublicKey())
	if err != nil {
		return PatchedRawActionResultValue[TMetadata]{}, fmt.Errorf("invalid platform PKIX public key: %w", err)
	}

	// Use the reference of the Command message as the stable
	// fingerprint of the action, which the scheduler can use to
	// keep track of performance characteristics. Compute a hash to
	// masquerade the actual Command reference.
	actionReference, err := model_core.FlattenDecodableReference(model_core.Nested(executeRequest, executeRequest.Message.GetActionReference()))
	if err != nil {
		return PatchedRawActionResultValue[TMetadata]{}, fmt.Errorf("invalid action reference: %w", err)
	}
	action, err := actionEncoders.Readers.CommandAction.ReadObject(ctx, actionReference)
	if err != nil {
		return PatchedRawActionResultValue[TMetadata]{}, fmt.Errorf("failed to read action: %w", err)
	}
	commandReference, err := model_core.FlattenDecodableReference(model_core.Nested(action, action.Message.GetCommandReference()))
	if err != nil {
		return PatchedRawActionResultValue[TMetadata]{}, fmt.Errorf("invalid command reference: %w", err)
	}
	commandReferenceSHA256 := sha256.Sum256(commandReference.Value.GetRawReference())

	var resultReference *model_core.Decodable[TReference]
	var errExecution error
	for update := range c.executionClient.RunAction(
		ctx,
		platformECDHPublicKey,
		&model_executewithstorage.Action[TReference]{
			Reference: &actionReference,
			Encoders:  actionEncodersValue.Message.GetActionEncoders(),
			Format:    commandActionObjectFormat,
		},
		encryptedaction_pb.Action_AdditionalData_builder{
			StableFingerprint: commandReferenceSHA256[:],
			ExecutionTimeout:  executeRequest.Message.GetExecutionTimeout().ToProto(),
		}.Build(),
		&resultReference,
		&errExecution,
	) {
		stage := model_analysis_pb.RawActionResult_Progress_QUEUED
		if update.Stage == remoteexecution.ExecutionStageExecuting {
			stage = model_analysis_pb.RawActionResult_Progress_EXECUTING
		}
		e.ReportRawActionResultProgress((&model_analysis_pb.RawActionResult_ProgressBuilder{}).SetStage(stage))
	}
	if errExecution != nil {
		return PatchedRawActionResultValue[TMetadata]{}, errExecution
	}
	if resultReference == nil {
		return PatchedRawActionResultValue[TMetadata]{}, errors.New("worker did not return a result")
	}

	return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) *model_analysis_pb.RawActionResult_ValueBuilder {
		return (&model_analysis_pb.RawActionResult_ValueBuilder{}).SetResultReference(patcher.AddDecodableReference(
			model_core.CopyDecodable(
				*resultReference,
				model_core.CaptureExistingObject(e, resultReference.Value),
			),
		).Build())
	}), nil
}

func convertDictToEnvironmentVariableList[TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	environment map[string]string,
	actionEncoder model_encoding.DeterministicBinaryEncoder,
	referenceFormat object.ReferenceFormat,
	capturer model_core.CreatedObjectCapturer[TMetadata],
) (model_core.PatchedMessage[[]environmentVariableListNode, TMetadata], btree.ParentNodeComputer[environmentVariableListNode, TMetadata], error) {
	summarizer := btree.NoSummarizer[model_command_pb.EnvironmentVariableView]{}
	parentNodeComputer := btree.Capturing(
		ctx,
		capturer,
		btree.NewSummarizingParentNodeComputer[model_command_pb.EnvironmentVariableView, wellknown.EmptyView, struct{}, TMetadata](summarizer),
	)
	environmentVariablesBuilder := btree.NewSchemaBuilder(
		newActionBTreeContext(ctx, actionEncoder, referenceFormat, capturer),
		btree.Summarizer[model_command_pb.EnvironmentVariableView, wellknown.EmptyView, struct{}](summarizer),
	)
	defer environmentVariablesBuilder.Discard()
	for _, name := range slices.Sorted(maps.Keys(environment)) {
		if err := environmentVariablesBuilder.PushLeaf(
			model_core.NewSimplePatchedMessage[TMetadata](
				(&model_command_pb.EnvironmentVariableBuilder{}).
					SetName(name).
					SetValue(environment[name]).
					Build(),
			),
			struct{}{},
		); err != nil {
			return model_core.PatchedMessage[[]environmentVariableListNode, TMetadata]{}, nil, err
		}
	}
	envList, err := environmentVariablesBuilder.FinalizeList()
	return envList, parentNodeComputer, err
}
