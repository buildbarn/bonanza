package test

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"bonanza.build/pkg/bazelclient/arguments"
	"bonanza.build/pkg/bazelclient/commands"
	"bonanza.build/pkg/bazelclient/commands/build"
	"bonanza.build/pkg/bazelclient/formatted"
	"bonanza.build/pkg/bazelclient/logging"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
)

const (
	// Exit codes used by Bazel.
	exitCodeTestsFailed  = 3
	exitCodeNoTestsFound = 4
)

// DoTest implements the "bazel test" command, which builds the targets
// matching the provided target patterns, and executes the tests among
// them remotely.
func DoTest(args *arguments.TestCommand, workspacePath path.Parser) {
	logger := logging.NewLoggerFromFlags(&args.CommonFlags)
	commands.ValidateInsideWorkspace(logger, "test", workspacePath)

	evaluation := build.EvaluateBuildResult(logger, "test", &args.CommonFlags, &args.BuildFlags, args.Arguments, args.BuildSettingOverrides, workspacePath, true)
	if outcomesLink, ok := evaluation.GetOutcomesLink(); ok {
		logger.Info(formatted.Join(formatted.Text("Got build results "), outcomesLink))
	}

	ctx := context.Background()
	opaqueValue, err := evaluation.GetRequestedValue(ctx)
	if err != nil {
		logger.Fatal(formatted.Textf("Failed to obtain test results: %s", err))
	}
	buildResult, err := model_core.UnmarshalOpaque(opaqueValue, model_core.NewViewUnmarshaler[model_analysis_pb.BuildResult_ValueView]())
	if err != nil {
		logger.Fatal(formatted.Textf("Failed to unmarshal test results: %s", err))
	}

	// Objects containing parents of the B-tree of test results are
	// created by the analysis functions, using the encoder that was
	// provided in the BuildSpecification.
	testReader := model_parser.LookupParsedObjectReader(
		evaluation.GetParsedObjectPoolIngester(),
		model_parser.NewChainedObjectParser(
			model_parser.NewEncodedObjectParser[object.LocalReference](evaluation.GetAnalysisEncoder()),
			model_parser.NewProtoObjectParser[object.LocalReference, list_pb.ListView[model_analysis_pb.BuildResult_Value_TestNodeView]](),
		),
	)
	var tests []model_analysis_pb.BuildResult_Value_TestView
	var errIter error
	for test := range btree.AllLeaves(ctx, testReader, model_core.Nested(buildResult.Decay(), buildResult.Message.GetTests()), &errIter) {
		tests = append(tests, test.Message)
	}
	if errIter != nil {
		logger.Fatal(formatted.Textf("Failed to obtain test results: %s", errIter))
	}

	if exitCode := writeTestSummary(os.Stdout, tests, args.TestFlags.TestOutput); exitCode != 0 {
		os.Exit(exitCode)
	}
}

// writeTestSummary writes the results of the tests that were executed
// in a format similar to Bazel's, and returns the exit code with which
// the command should terminate.
func writeTestSummary(w io.Writer, tests []model_analysis_pb.BuildResult_Value_TestView, testOutput arguments.TestOutput) int {
	if len(tests) == 0 {
		fmt.Fprintln(w, "ERROR: No test targets were found, yet testing was requested")
		return exitCodeNoTestsFound
	}

	// Print logs of tests, depending on --test_output.
	passed := 0
	for _, test := range tests {
		result := test.GetResult()
		if result.GetStatus() == model_analysis_pb.TestResult_Value_PASSED {
			passed++
		}
		if testOutput == arguments.TestOutput_All ||
			testOutput == arguments.TestOutput_Streamed ||
			(testOutput == arguments.TestOutput_Errors && result.GetStatus() != model_analysis_pb.TestResult_Value_PASSED) {
			fmt.Fprintf(w, "==================== Test output for %s:\n", test.GetLabel())
			for _, log := range []model_analysis_pb.TestResult_Value_LogView{result.GetStdout(), result.GetStderr()} {
				if log.GetTruncated() {
					fmt.Fprintln(w, "(log truncated)")
				}
				tail := log.GetTail()
				fmt.Fprint(w, tail)
				if tail != "" && !strings.HasSuffix(tail, "\n") {
					fmt.Fprintln(w)
				}
			}
			fmt.Fprintln(w, strings.Repeat("=", 80))
		}
	}

	// Print the status of each test.
	for _, test := range tests {
		var status string
		result := test.GetResult()
		switch result.GetStatus() {
		case model_analysis_pb.TestResult_Value_PASSED:
			status = "PASSED"
		case model_analysis_pb.TestResult_Value_FAILED:
			status = fmt.Sprintf("FAILED (exit code %d)", result.GetExitCode())
		case model_analysis_pb.TestResult_Value_TIMEOUT:
			status = "TIMEOUT"
		default:
			status = "NO STATUS"
		}
		fmt.Fprintf(w, "%-70s %s\n", test.GetLabel(), status)
	}

	testsCount := len(tests)
	failed := testsCount - passed
	fmt.Fprintln(w)
	summary := fmt.Sprintf("Executed %d out of %d %s: %d %s", testsCount, testsCount, pluralize(testsCount, "test", "tests"), passed, pluralize(passed, "test passes", "tests pass"))
	if failed > 0 {
		summary += fmt.Sprintf(" and %d %s", failed, pluralize(failed, "fails", "fail"))
	}
	fmt.Fprintln(w, summary+".")
	if failed > 0 {
		return exitCodeTestsFailed
	}
	return 0
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
