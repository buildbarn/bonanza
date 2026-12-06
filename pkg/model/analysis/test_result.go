package analysis

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	model_command "bonanza.build/pkg/model/command"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"

	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var runEnvironmentInfoProviderIdentifier = util.Must(label.NewCanonicalStarlarkIdentifier("@@builtins_core+//:exports.bzl%RunEnvironmentInfo"))

// encodeTest extracts the properties that are needed to execute a
// test from the provider instances returned by a test rule.
func (tc *targetContext[TReference, TMetadata]) encodeTest(
	thread *eval.Thread,
	providerInstances []*model_starlark.Struct[TReference, TMetadata],
	test model_starlark_pb.RuleTarget_TestView,
	patcher *model_core.ReferencePatcher[TMetadata],
) (protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView], error) {
	encodedTest := (&model_analysis_pb.ConfiguredTarget_Value_TestBuilder{}).
		SetSize(test.GetSize()).
		SetTimeout(test.GetTimeout())
	for _, providerInstance := range providerInstances {
		providerIdentifier, err := providerInstance.GetProviderIdentifier()
		if err != nil {
			return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, err
		}
		switch providerIdentifier {
		case defaultInfoProviderIdentifier:
			filesToRun, err := providerInstance.Attr(thread, "files_to_run")
			if err != nil {
				return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, fmt.Errorf("failed to obtain files to run of test: %w", err)
			}
			filesToRunStruct, ok := filesToRun.(*model_starlark.Struct[TReference, TMetadata])
			if !ok {
				return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, errors.New("files_to_run of DefaultInfo is not a struct")
			}
			encodedFilesToRun, executable, err := tc.newFilesToRunProviderFromStruct(thread, filesToRunStruct)
			if err != nil {
				return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, fmt.Errorf("failed to encode files to run of test: %w", err)
			}
			// Leave files_to_run unset if the test has no
			// executable, so that it can still be built.
			// TestResult reports the error.
			if executable == nil {
				encodedFilesToRun.Discard()
			} else {
				encodedTest.SetFilesToRun(encodedFilesToRun.Merge(patcher).Build())
			}
		case runEnvironmentInfoProviderIdentifier:
			environment, err := providerInstance.Attr(thread, "environment")
			if err != nil {
				return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, fmt.Errorf("failed to obtain environment of RunEnvironmentInfo: %w", err)
			}
			environmentDict, ok := environment.(eval.Dict)
			if !ok {
				return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, errors.New("environment of RunEnvironmentInfo is not a dict")
			}
			variables := map[string]string{}
			var errIter error
			for name, value := range environmentDict.Items(thread, &errIter) {
				nameStr, ok1, err1 := eval.AsString(thread, name)
				valueStr, ok2, err2 := eval.AsString(thread, value)
				if err := errors.Join(err1, err2); err != nil {
					return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, err
				}
				if !ok1 || !ok2 {
					return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, errors.New("environment of RunEnvironmentInfo must map strings to strings")
				}
				variables[nameStr] = valueStr
			}
			if errIter != nil {
				return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, errIter
			}
			encodedVariables := make([]protorecord.Built[model_command_pb.EnvironmentVariableView], 0, len(variables))
			for _, name := range slices.Sorted(maps.Keys(variables)) {
				encodedVariables = append(encodedVariables, (&model_command_pb.EnvironmentVariableBuilder{}).
					SetName(name).
					SetValue(model_command.NewPlainStringTemplate(variables[name])).
					Build())
			}
			encodedTest.SetEnvironment(protorecord.BuildRepeatedMessage(encodedVariables...))
		}
	}

	execGroups := tc.namedExecGroups.Message
	execGroupIndex, ok := sort.Find(
		execGroups.Len(),
		func(i int) int { return strings.Compare("test", execGroups.At(i).GetName()) },
	)
	if !ok {
		return protorecord.Built[model_analysis_pb.ConfiguredTarget_Value_TestView]{}, errors.New("test rule does not have a \"test\" execution group")
	}
	encodedTest.SetPlatformPkixPublicKey(tc.execGroups[execGroupIndex].platformPkixPublicKey)
	return encodedTest.Build(), nil
}

// getTestTimeoutSeconds returns the number of seconds a test may run,
// using the same values as Bazel's default for --test_timeout.
func getTestTimeoutSeconds(timeout model_starlark_pb.TestTimeout) int64 {
	switch timeout {
	case model_starlark_pb.TestTimeout_SHORT:
		return 60
	case model_starlark_pb.TestTimeout_MODERATE:
		return 300
	case model_starlark_pb.TestTimeout_LONG:
		return 900
	default:
		return 3600
	}
}

var (
	// Names of the directories in the input root in which a test
	// may write files.
	testDirectoryComponent                  = path.MustNewComponent("_bonanza_test")
	testTemporaryDirectoryComponent         = path.MustNewComponent("tmp")
	testUndeclaredOutputsDirectoryComponent = path.MustNewComponent("outputs")
)

// maximumTestLogSizeBytes is the maximum number of bytes of a test's
// log that is returned as part of its result.
const maximumTestLogSizeBytes = 64 * 1024

func (c *baseComputer[TReference, TMetadata]) ComputeTestResultValue(ctx context.Context, key model_core.Message[model_analysis_pb.TestResult_KeyView, TReference], e TestResultEnvironment[TReference, TMetadata]) (PatchedTestResultValue[TMetadata], error) {
	// Like TargetProviders, analyze the test in the configuration
	// yielded by its incoming edge transition.
	incomingEdgeTransition := e.GetTargetIncomingEdgeTransitionValue(
		model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) *model_analysis_pb.TargetIncomingEdgeTransition_KeyBuilder {
			return (&model_analysis_pb.TargetIncomingEdgeTransition_KeyBuilder{}).
				SetLabel(key.Message.GetLabel()).
				SetConfigurationReference(model_core.Patch(e, model_core.Nested(key, key.Message.GetConfigurationReference())).Merge(patcher))
		}),
	)
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)
	directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	directoryCreationParametersValue := e.GetDirectoryCreationParametersValue(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
	fileCreationParametersValue := e.GetFileCreationParametersValue(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
	fileReader, gotFileReader := e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
	if !incomingEdgeTransition.IsSet() ||
		!gotActionEncoders ||
		!gotAnalysisReaders ||
		!gotDirectoryCreationParameters ||
		!directoryCreationParametersValue.IsSet() ||
		!gotDirectoryReaders ||
		!fileCreationParametersValue.IsSet() ||
		!gotFileReader {
		return PatchedTestResultValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	configurationReference := model_core.Nested(incomingEdgeTransition, incomingEdgeTransition.Message.GetOutputConfigurationReference())
	configuredTarget := e.GetConfiguredTargetValue(
		model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) *model_analysis_pb.ConfiguredTarget_KeyBuilder {
			return (&model_analysis_pb.ConfiguredTarget_KeyBuilder{}).
				SetLabel(key.Message.GetLabel()).
				SetVariant(newTargetVariant(patcher, e, model_core.Patch(e, configurationReference).Merge(patcher), model_core.Message[[]model_starlark_pb.AppliedAspectView, TReference]{}).Build())
		}),
	)
	if !configuredTarget.IsSet() {
		return PatchedTestResultValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	test := configuredTarget.Message.GetTest()
	if !test.IsSet() {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("target %#v is not a test", key.Message.GetLabel())
	}
	filesToRun := model_core.Nested(configuredTarget, test.GetFilesToRun())
	if !filesToRun.Message.IsSet() {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("test %#v did not provide an executable through DefaultInfo", key.Message.GetLabel())
	}

	// Create an input root containing the test's executable and
	// its runfiles.
	var rootDirectory model_filesystem.MergedDirectory[TReference]
	executablePath, err := addFilesToRunToMergedDirectory(ctx, e, analysisReaders, filesToRun, &rootDirectory)
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to add test executable to input root: %w", err)
	}
	executableRunfilesPath, err := model_starlark.FileGetRunfilesPath(model_core.Nested(filesToRun, filesToRun.Message.GetExecutable()))
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to get runfiles path of test executable: %w", err)
	}

	// The test is executed from the main repository's directory
	// in its runfiles directory, which the runfiles don't
	// necessarily contain. Also create directories in which the
	// test may write files.
	runfilesDirectoryPath := executablePath + ".runfiles"
	workingDirectoryPath := runfilesDirectoryPath + "/" + componentMainWorkspaceName.String()
	workingDirectoryResolver := mergedDirectoryResolver[TReference]{
		directory: &rootDirectory,
	}
	if err := path.Resolve(
		path.UNIXFormat.NewParser(workingDirectoryPath),
		path.NewRelativeScopeWalker(&workingDirectoryResolver),
	); err != nil {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to create working directory of test: %w", err)
	}
	if workingDirectoryResolver.terminalName != nil {
		workingDirectoryResolver.directory.GetOrCreateDirectory(*workingDirectoryResolver.terminalName)
	}
	testDirectory := rootDirectory.GetOrCreateDirectory(testDirectoryComponent)
	testDirectory.GetOrCreateDirectory(testTemporaryDirectoryComponent)
	testDirectory.GetOrCreateDirectory(testUndeclaredOutputsDirectoryComponent)

	createdRootDirectory, err := model_filesystem.CreateMergedDirectory(
		ctx,
		directoryReaders.DirectoryEntries,
		directoryCreationParameters,
		e,
		model_filesystem.MergeConflictPolicyError,
		&rootDirectory,
	)
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, err
	}

	// Create the command, which executes the test directly. Like
	// Bazel, let the environment variables that Bazel sets for tests
	// take precedence over the ones provided by the rule. Paths are
	// absolute, as tests may pass them on to processes that run in
	// other directories.
	//
	// TODO: Set PATH, and support RunEnvironmentInfo's
	// inherited_environment and --test_env.
	// TODO: Return undeclared outputs and the XML output file.
	timeoutSeconds := getTestTimeoutSeconds(test.GetTimeout())
	testBinary, ok := strings.CutPrefix(executableRunfilesPath, componentMainWorkspaceName.String()+"/")
	if !ok {
		testBinary = "../" + executableRunfilesPath
	}
	environment := map[string]protorecord.Built[model_command_pb.StringTemplateView]{}
	for variable := range test.GetEnvironment().Values() {
		environment[variable.GetName()] = protorecord.NewEmbedded(variable.GetValue(), noReferences)
	}
	for name, value := range map[string]string{
		"TEST_BINARY":    testBinary,
		"TEST_SIZE":      strings.ToLower(test.GetSize().String()),
		"TEST_TARGET":    key.Message.GetLabel(),
		"TEST_TIMEOUT":   strconv.FormatInt(timeoutSeconds, 10),
		"TEST_WORKSPACE": componentMainWorkspaceName.String(),
		"TZ":             "UTC",
	} {
		environment[name] = model_command.NewPlainStringTemplate(value)
	}
	testDirectoryPath := testDirectoryComponent.String()
	testTemporaryDirectoryPath := testDirectoryPath + "/" + testTemporaryDirectoryComponent.String()
	for name, inputRootPath := range map[string]string{
		"HOME":                        testTemporaryDirectoryPath,
		"JAVA_RUNFILES":               runfilesDirectoryPath,
		"PYTHON_RUNFILES":             runfilesDirectoryPath,
		"RUNFILES_DIR":                runfilesDirectoryPath,
		"TEST_SRCDIR":                 runfilesDirectoryPath,
		"TEST_TMPDIR":                 testTemporaryDirectoryPath,
		"TEST_UNDECLARED_OUTPUTS_DIR": testDirectoryPath + "/" + testUndeclaredOutputsDirectoryComponent.String(),
		"XML_OUTPUT_FILE":             testDirectoryPath + "/test.xml",
	} {
		environment[name] = (&model_command_pb.StringTemplateBuilder{}).
			SetParts(protorecord.BuildRepeatedMessage(
				(&model_command_pb.StringTemplate_PartBuilder{}).
					SetInputRootAbsolutePath((&wellknown.EmptyBuilder{}).Build()).
					SetSuffix("/" + inputRootPath).
					Build(),
			)).
			Build()
	}
	referenceFormat := c.referenceFormat
	environmentVariableList, err := convertTemplateDictToEnvironmentVariableList(ctx, environment, actionEncoders.Encoder, referenceFormat, e)
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, err
	}
	command, err := buildCommand(
		ctx,
		actionEncoders.Encoder,
		referenceFormat,
		e,
		(&model_command_pb.CommandBuilder{}).
			SetWorkingDirectory(workingDirectoryPath),
		model_core.Nested(directoryCreationParametersValue, directoryCreationParametersValue.Message.GetDirectoryCreationParameters()),
		model_core.Nested(fileCreationParametersValue, fileCreationParametersValue.Message.GetFileCreationParameters()),
		newPlainArgumentList[TMetadata]("./"+testBinary),
		environmentVariableList,
		model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]{},
	)
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, err
	}
	createdCommand, err := model_core.MarshalAndEncodeDeterministic(
		command,
		referenceFormat,
		actionEncoders.Encoder,
	)
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to create command: %w", err)
	}

	action, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (protorecord.PayloadBuilder, error) {
		commandReference, err := patcher.CaptureAndAddDecodableReference(ctx, createdCommand, e)
		if err != nil {
			return nil, err
		}
		inputRootReference, err := createdRootDirectory.CaptureDirectoryReference(ctx, directoryCreationParameters, e)
		if err != nil {
			return nil, err
		}
		return (&model_command_pb.ActionBuilder{}).
			SetCommandReference(commandReference.Build()).
			SetInputRootReference(inputRootReference.Merge(patcher).Build()), nil
	})
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to create action: %w", err)
	}
	createdAction, err := model_core.MarshalAndEncodeDeterministic(action, referenceFormat, actionEncoders.Encoder)
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to encode action: %w", err)
	}

	// Execute the test. Request the raw action result, so that
	// tests that time out can be reported as such, as opposed to
	// causing evaluation to fail.
	//
	// TODO: Results of tests that failed or timed out are cached
	// like those of tests that passed. Add a way to rerun them,
	// similar to Bazel's --cache_test_results=auto.
	rawActionResultKey, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (*model_analysis_pb.RawActionResult_KeyBuilder, error) {
		actionReference, err := patcher.CaptureAndAddDecodableReference(ctx, createdAction, e)
		if err != nil {
			return nil, err
		}
		return (&model_analysis_pb.RawActionResult_KeyBuilder{}).
			SetExecuteRequest((&model_analysis_pb.ExecuteRequestBuilder{}).
				SetPlatformPkixPublicKey(test.GetPlatformPkixPublicKey()).
				SetActionReference(actionReference.Build()).
				SetExecutionTimeout((&wellknown.DurationBuilder{}).SetSeconds(timeoutSeconds).Build()).Build()), nil
	})
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to create action result key: %w", err)
	}
	rawActionResult := e.GetRawActionResultValue(rawActionResultKey)
	if !rawActionResult.IsSet() {
		return PatchedTestResultValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	result, err := model_parser.Dereference(ctx, actionEncoders.Readers.CommandResult, model_core.Nested(rawActionResult, rawActionResult.Message.GetResultReference()))
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to read result of test: %w", err)
	}

	testResult := (&model_analysis_pb.TestResult_ValueBuilder{}).
		SetExitCode(result.Message.GetExitCode())
	if err := status.ErrorProto(result.Message.GetStatus().ToProto()); err != nil {
		if status.Code(err) != codes.DeadlineExceeded {
			return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to execute test: %w", err)
		}
		testResult.SetStatus(model_analysis_pb.TestResult_Value_TIMEOUT)
	} else if result.Message.GetExitCode() == 0 {
		testResult.SetStatus(model_analysis_pb.TestResult_Value_PASSED)
	} else {
		testResult.SetStatus(model_analysis_pb.TestResult_Value_FAILED)
	}

	// Return the tails of the test's logs.
	outputs, err := model_parser.MaybeDereference(ctx, directoryReaders.CommandOutputs, model_core.Nested(result, result.Message.GetOutputsReference()))
	if err != nil {
		return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to obtain outputs of test: %w", err)
	}
	for _, l := range []struct {
		name string
		set  func(protorecord.Built[model_analysis_pb.TestResult_Value_LogView]) *model_analysis_pb.TestResult_ValueBuilder
	}{
		{model_command.StdoutLogName, testResult.SetStdout},
		{model_command.StderrLogName, testResult.SetStderr},
	} {
		log := model_command.GetLog(outputs, l.name)
		if !log.IsSet() {
			continue
		}
		logContents, err := model_filesystem.NewFileContentsEntry(model_core.Nested(log, log.Message.GetContents()))
		if err != nil {
			return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("invalid contents of log %#v of test: %w", l.name, err)
		}
		logSizeBytes := logContents.GetEndBytes()
		offsetBytes := uint64(0)
		if logSizeBytes > maximumTestLogSizeBytes {
			offsetBytes = logSizeBytes - maximumTestLogSizeBytes
		}
		logTail := make([]byte, logSizeBytes-offsetBytes)
		if len(logTail) > 0 {
			if _, err := fileReader.FileReadAt(ctx, logContents, logTail, offsetBytes); err != nil {
				return PatchedTestResultValue[TMetadata]{}, fmt.Errorf("failed to read log %#v of test: %w", l.name, err)
			}
		}
		l.set((&model_analysis_pb.TestResult_Value_LogBuilder{}).
			SetTail(getLogTail(logTail, offsetBytes > 0)).
			SetTruncated(offsetBytes > 0).
			Build())
	}
	return model_core.NewSimplePatchedMessage[TMetadata](testResult), nil
}

// getLogTail converts the tail of a log to a string. If the log was
// truncated, any partial UTF-8 sequence at the start is removed.
// Invalid UTF-8 sequences are replaced.
func getLogTail(logTail []byte, truncated bool) string {
	if truncated {
		for len(logTail) > 0 && !utf8.RuneStart(logTail[0]) {
			logTail = logTail[1:]
		}
	}
	return strings.ToValidUTF8(string(logTail), "\uFFFD")
}
