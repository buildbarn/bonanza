package analysis

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"

	"bonanza.build/pkg/crypto"
	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/model/chunking"
	model_command "bonanza.build/pkg/model/command"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/spill"
	model_encoding "bonanza.build/pkg/model/encoding"
	"bonanza.build/pkg/model/evaluation"
	model_executewithstorage "bonanza.build/pkg/model/executewithstorage"
	encryptedaction_pb "bonanza.build/pkg/proto/encryptedaction"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/remoteexecution"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

var commandActionObjectType = util.Must(protorecord.NewKey(model_command_pb.ActionView{}.Type()))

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
			Type:      commandActionObjectType,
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

	return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) *model_analysis_pb.RawActionResult_ValueBuilder {
		return (&model_analysis_pb.RawActionResult_ValueBuilder{}).SetResultReference(patcher.AddDecodableReference(
			model_core.CopyDecodable(
				*resultReference,
				model_core.CaptureExistingObject(e, resultReference.Value),
			),
		).Build())
	}), nil
}

// convertDictToEnvironmentVariableList converts a map of environment
// variables to a B-tree that can be embedded into a Command.
func convertDictToEnvironmentVariableList[TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	environment map[string]string,
	actionEncoder model_encoding.DeterministicBinaryEncoder,
	referenceFormat object.ReferenceFormat,
	capturer model_core.CreatedObjectCapturer[TMetadata],
) (model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_command_pb.EnvironmentVariableListView]], TMetadata], error) {
	templates := make(map[string]protorecord.Built[model_command_pb.StringTemplateView], len(environment))
	for name, value := range environment {
		templates[name] = model_command.NewPlainStringTemplate(value)
	}
	return convertTemplateDictToEnvironmentVariableList(ctx, templates, actionEncoder, referenceFormat, capturer)
}

// convertTemplateDictToEnvironmentVariableList is identical to
// convertDictToEnvironmentVariableList, except that the values of the
// environment variables are StringTemplates.
func convertTemplateDictToEnvironmentVariableList[TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	environment map[string]protorecord.Built[model_command_pb.StringTemplateView],
	actionEncoder model_encoding.DeterministicBinaryEncoder,
	referenceFormat object.ReferenceFormat,
	capturer model_core.CreatedObjectCapturer[TMetadata],
) (model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_command_pb.EnvironmentVariableListView]], TMetadata], error) {
	environmentVariablesBuilder := btree.NewBuilder(
		ctx,
		newActionBTreeOptions(actionEncoder, referenceFormat, capturer),
		btree.Summarizer[model_command_pb.EnvironmentVariableView, wellknown.EmptyView, struct{}](btree.NoSummarizer[model_command_pb.EnvironmentVariableView]{}),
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
			return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_command_pb.EnvironmentVariableListView]], TMetadata]{}, err
		}
	}
	envList, err := environmentVariablesBuilder.FinalizeList()
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_command_pb.EnvironmentVariableListView]], TMetadata]{}, err
	}
	return buildAllPatched(envList), nil
}

// newActionBTreeOptions returns the options that are needed to
// construct B-trees that are stored in commands of actions. These use
// fixed chunking parameters.
func newActionBTreeOptions[TMetadata model_core.ReferenceMetadata](actionEncoder model_encoding.DeterministicBinaryEncoder, referenceFormat object.ReferenceFormat, capturer model_core.CreatedObjectCapturer[TMetadata]) btree.Options[TMetadata] {
	return btree.Options[TMetadata]{
		Capturer:           capturer,
		Encoder:            actionEncoder,
		ChunkingParameters: newActionChunkingParameters(referenceFormat),
	}
}

// newActionChunkingParameters returns the chunking parameters of
// objects belonging to commands of actions.
func newActionChunkingParameters(referenceFormat object.ReferenceFormat) chunking.Parameters {
	return util.Must(chunking.NewParameters(1<<16, 8<<16, referenceFormat))
}

// newActionSpillOptions returns the options that are needed to
// construct messages containing Spillable fields that are stored in
// commands of actions.
func newActionSpillOptions[TMetadata model_core.ReferenceMetadata](actionEncoder model_encoding.DeterministicBinaryEncoder, referenceFormat object.ReferenceFormat, capturer model_core.CreatedObjectCapturer[TMetadata]) spill.Options[TMetadata] {
	return spill.Options[TMetadata]{
		Capturer:         capturer,
		Encoder:          actionEncoder,
		ReferenceFormat:  referenceFormat,
		MinimumSizeBytes: newActionChunkingParameters(referenceFormat).GetMinimumSizeBytes(),
	}
}

// newPlainArgumentList creates the root of a B-tree of type
// Command.ArgumentNode containing a small number of arguments, which
// are stored as leaves.
func newPlainArgumentList[TMetadata model_core.ReferenceMetadata](arguments ...string) model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_command_pb.Command_ArgumentNodeView]], TMetadata] {
	elements := make([]protorecord.Built[model_command_pb.Command_ArgumentNodeView], 0, len(arguments))
	for _, argument := range arguments {
		elements = append(elements, newArgumentListLeaf(argument).Built)
	}
	return model_core.NewSimplePatchedMessage[TMetadata](protorecord.BuildRepeatedMessage(elements...))
}

// buildCommand builds a Command message, given a builder that has all
// fields set that are not spillable, other than the directory and file
// creation parameters. The arguments, environment variables and output
// path pattern are spilled into a separate object if the command is
// large. Ownership of the values is transferred to buildCommand().
func buildCommand[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	actionEncoder model_encoding.DeterministicBinaryEncoder,
	referenceFormat object.ReferenceFormat,
	capturer model_core.ObjectCapturer[TReference, TMetadata],
	command *model_command_pb.CommandBuilder,
	directoryCreationParameters model_core.Message[model_filesystem_pb.DirectoryCreationParametersView, TReference],
	fileCreationParameters model_core.Message[model_filesystem_pb.FileCreationParametersView, TReference],
	arguments model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_command_pb.Command_ArgumentNodeView]], TMetadata],
	environmentVariables model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_command_pb.EnvironmentVariableListView]], TMetadata],
	outputPathPattern model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata],
) (model_core.PatchedMessage[*model_command_pb.CommandBuilder, TMetadata], error) {
	patcher := model_core.NewReferencePatcher[TMetadata]()
	command.
		SetDirectoryCreationParameters(model_core.Patch(capturer, directoryCreationParameters).Merge(patcher)).
		SetFileCreationParameters(model_core.Patch(capturer, fileCreationParameters).Merge(patcher))
	return spill.Build(
		ctx,
		newActionSpillOptions(actionEncoder, referenceFormat, capturer),
		model_core.NewPatchedMessage(command, patcher),
		spill.NewListField((*model_command_pb.CommandBuilder).SetArguments, arguments),
		spill.NewListField((*model_command_pb.CommandBuilder).SetEnvironmentVariables, environmentVariables),
		spill.NewField((*model_command_pb.CommandBuilder).SetOutputPathPattern, outputPathPattern),
	)
}
