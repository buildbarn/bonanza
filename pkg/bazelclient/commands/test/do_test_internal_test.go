package test

import (
	"bytes"
	"testing"

	"bonanza.build/pkg/bazelclient/arguments"
	"bonanza.build/pkg/encoding/protorecord"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"

	"github.com/stretchr/testify/require"
)

func TestWriteTestSummary(t *testing.T) {
	passedTest := (&model_analysis_pb.BuildResult_Value_TestBuilder{}).
		SetLabel("@@main+//foo:passing_test").
		SetResult((&model_analysis_pb.TestResult_ValueBuilder{}).
			SetStatus(model_analysis_pb.TestResult_Value_PASSED).
			SetStdout((&model_analysis_pb.TestResult_Value_LogBuilder{}).SetTail("all good\n").Build()).
			Build()).
		Build()
	failedTest := (&model_analysis_pb.BuildResult_Value_TestBuilder{}).
		SetLabel("@@main+//foo:failing_test").
		SetResult((&model_analysis_pb.TestResult_ValueBuilder{}).
			SetStatus(model_analysis_pb.TestResult_Value_FAILED).
			SetExitCode(1).
			SetStdout((&model_analysis_pb.TestResult_Value_LogBuilder{}).SetTail("running\n").Build()).
			SetStderr((&model_analysis_pb.TestResult_Value_LogBuilder{}).SetTail("assertion failed").SetTruncated(true).Build()).
			Build()).
		Build()
	newTests := func(tests ...protorecord.Built[model_analysis_pb.BuildResult_Value_TestView]) []model_analysis_pb.BuildResult_Value_TestView {
		views := make([]model_analysis_pb.BuildResult_Value_TestView, 0, len(tests))
		for _, test := range tests {
			views = append(views, protorecord.ToView(test))
		}
		return views
	}

	t.Run("NoTests", func(t *testing.T) {
		var b bytes.Buffer
		require.Equal(t, 4, writeTestSummary(&b, newTests(), arguments.TestOutput_Summary))
		require.Equal(t, "ERROR: No test targets were found, yet testing was requested\n", b.String())
	})

	t.Run("AllPassed", func(t *testing.T) {
		var b bytes.Buffer
		require.Equal(t, 0, writeTestSummary(&b, newTests(passedTest), arguments.TestOutput_Summary))
		require.Contains(t, b.String(), "@@main+//foo:passing_test")
		require.Contains(t, b.String(), " PASSED\n")
		require.Contains(t, b.String(), "Executed 1 out of 1 test: 1 test passes.\n")
		require.NotContains(t, b.String(), "all good")
	})

	t.Run("FailureWithErrorsOutput", func(t *testing.T) {
		// Only the logs of failed tests are printed.
		var b bytes.Buffer
		require.Equal(t, 3, writeTestSummary(&b, newTests(failedTest, passedTest), arguments.TestOutput_Errors))
		require.Contains(t, b.String(), "==================== Test output for @@main+//foo:failing_test:\nrunning\n(log truncated)\nassertion failed\n")
		require.NotContains(t, b.String(), "all good")
		require.Contains(t, b.String(), " FAILED (exit code 1)\n")
		require.Contains(t, b.String(), "Executed 2 out of 2 tests: 1 test passes and 1 fails.\n")
	})

	t.Run("AllOutput", func(t *testing.T) {
		var b bytes.Buffer
		require.Equal(t, 3, writeTestSummary(&b, newTests(failedTest, passedTest), arguments.TestOutput_All))
		require.Contains(t, b.String(), "all good\n")
		require.Contains(t, b.String(), "assertion failed\n")
	})
}
