package analysis

import (
	"context"
	"fmt"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_command "bonanza.build/pkg/model/command"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_format "bonanza.build/pkg/model/format"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"

	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
)

func (c *baseComputer[TReference, TMetadata]) ComputeStableInputRootPathValue(ctx context.Context, key model_analysis_pb.StableInputRootPath_KeyView, e StableInputRootPathEnvironment[TReference, TMetadata]) (PatchedStableInputRootPathValue[TMetadata], error) {
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	directoryCreationParametersValue := e.GetDirectoryCreationParametersValue(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
	fileCreationParametersValue := e.GetFileCreationParametersValue(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
	fileReader, gotFileReader := e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
	repoPlatform := e.GetRegisteredRepoPlatformValue(&model_analysis_pb.RegisteredRepoPlatform_KeyBuilder{})
	if !gotActionEncoders ||
		!directoryCreationParametersValue.IsSet() ||
		!gotDirectoryReaders ||
		!fileCreationParametersValue.IsSet() ||
		!gotFileReader ||
		!repoPlatform.IsSet() {
		return PatchedStableInputRootPathValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Construct a command that simply invokes "pwd" inside of the
	// stable input root path.
	environment := map[string]string{}
	for environmentVariable := range repoPlatform.Message.GetRepositoryOsEnviron().Values() {
		environment[environmentVariable.GetName()] = environmentVariable.GetValue()
	}
	referenceFormat := c.referenceFormat
	environmentVariableList, _, err := convertDictToEnvironmentVariableList(
		ctx,
		environment,
		actionEncoders.Encoder,
		referenceFormat,
		e,
	)
	if err != nil {
		return PatchedStableInputRootPathValue[TMetadata]{}, err
	}

	command, err := buildCommand(
		ctx,
		actionEncoders.Encoder,
		referenceFormat,
		e,
		(&model_command_pb.CommandBuilder{}).
			SetDirectoryCreationParameters(model_core.EmbedViewWithoutReferences(directoryCreationParametersValue.Message.GetDirectoryCreationParameters())).
			SetFileCreationParameters(model_core.EmbedViewWithoutReferences(fileCreationParametersValue.Message.GetFileCreationParameters())).
			SetWorkingDirectory(path.EmptyBuilder.GetUNIXString()).
			SetStableInputRootPathUuid(repoRuleStableInputRootPathUUID),
		newPlainArgumentList[TMetadata]("pwd"),
		model_core.NewPatchedMessage(btree.BuildAll(environmentVariableList.Message), environmentVariableList.Patcher),
		model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]{},
	)
	if err != nil {
		return PatchedStableInputRootPathValue[TMetadata]{}, err
	}
	createdCommand, err := model_core.MarshalAndEncodeDeterministic(
		command.ToMarshaler(model_format.Builder[*model_command_pb.CommandBuilder]{}),
		referenceFormat,
		actionEncoders.Encoder,
	)
	if err != nil {
		return PatchedStableInputRootPathValue[TMetadata]{}, fmt.Errorf("failed to create command: %w", err)
	}

	action, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (protorecord.MessageBuilder, error) {
		capturedCommand, err := createdCommand.Value.Capture(ctx, e)
		if err != nil {
			return nil, err
		}
		// The input root is empty, meaning it is not
		// backed by an object.
		return (&model_command_pb.ActionBuilder{}).
			SetCommandReference(patcher.AddDecodableReference(model_core.CopyDecodable(createdCommand, capturedCommand)).Build()).
			SetInputRootReference((&model_filesystem_pb.DirectoryReferenceBuilder{}).
				SetMaximumSymlinkEscapementLevels(0).Build()), nil
	})
	if err != nil {
		return PatchedStableInputRootPathValue[TMetadata]{}, fmt.Errorf("failed to create action: %w", err)
	}
	createdAction, err := model_core.MarshalAndEncodeDeterministic(action, referenceFormat, actionEncoders.Encoder)
	if err != nil {
		return PatchedStableInputRootPathValue[TMetadata]{}, fmt.Errorf("failed to encode action: %w", err)
	}

	// Invoke "pwd".
	actionResultKey, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (*model_analysis_pb.SuccessfulActionResult_KeyBuilder, error) {
		actionReference, err := patcher.CaptureAndAddDecodableReference(ctx, createdAction, e)
		if err != nil {
			return nil, err
		}
		return (&model_analysis_pb.SuccessfulActionResult_KeyBuilder{}).
			SetExecuteRequest((&model_analysis_pb.ExecuteRequestBuilder{}).
				SetPlatformPkixPublicKey(repoPlatform.Message.GetExecPkixPublicKey()).
				SetActionReference(actionReference.Build()).
				SetExecutionTimeout((&wellknown.DurationBuilder{}).SetSeconds(60).Build()).Build()), nil
	})
	if err != nil {
		return PatchedStableInputRootPathValue[TMetadata]{}, fmt.Errorf("failed to create action result key: %w", err)
	}
	actionResult := e.GetSuccessfulActionResultValue(actionResultKey)
	if !actionResult.IsSet() {
		return PatchedStableInputRootPathValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Capture the standard output of "pwd" and trim the trailing
	// newline character that it adds.
	outputs, err := model_parser.MaybeDereference(ctx, directoryReaders.CommandOutputs, model_core.Nested(actionResult, actionResult.Message.GetOutputsReference()))
	if err != nil {
		return PatchedStableInputRootPathValue[TMetadata]{}, fmt.Errorf("failed to obtain outputs from action result: %w", err)
	}

	stdout, err := model_command.ReadLogByName(ctx, fileReader, outputs, model_command.StdoutLogName, 1<<20)
	if err != nil {
		return PatchedStableInputRootPathValue[TMetadata]{}, fmt.Errorf("failed to read standard output: %w", err)
	}

	return model_core.NewSimplePatchedMessage[TMetadata](
		(&model_analysis_pb.StableInputRootPath_ValueBuilder{}).
			SetInputRootPath(strings.TrimSuffix(string(stdout), "\n")),
	), nil
}

func (baseComputer[TReference, TMetadata]) ComputeStableInputRootPathObject(stableInputRootPath model_core.Message[model_analysis_pb.StableInputRootPath_ValueView, TReference]) (*model_starlark.BarePath, error) {
	// TODO: This currently assumes UNIX-based paths. We should
	// likely add an option on the platform that controls the
	// pathname format.
	var resolver model_starlark.PathResolver
	if err := path.Resolve(path.UNIXFormat.NewParser(stableInputRootPath.Message.GetInputRootPath()), &resolver); err != nil {
		return nil, fmt.Errorf("failed to resolve stable input root path: %w", err)
	}
	return resolver.CurrentPath, nil
}
