package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

// newTestSuiteTests creates a B-tree containing the labels of tests
// that are part of a test suite, consisting only of leaves.
func newTestSuiteTests(labels ...string) []*model_starlark_pb.TestSuite_TestNodeBuilder {
	tests := make([]*model_starlark_pb.TestSuite_TestNodeBuilder, 0, len(labels))
	for _, l := range labels {
		tests = append(tests, (&model_starlark_pb.TestSuite_TestNodeBuilder{}).
			SetLeaf(wellknown.NewStringValue(l)))
	}
	return tests
}

func TestTestSuiteTests(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	allSizes := []model_starlark_pb.TestSize{
		model_starlark_pb.TestSize_SMALL,
		model_starlark_pb.TestSize_MEDIUM,
		model_starlark_pb.TestSize_LARGE,
		model_starlark_pb.TestSize_ENORMOUS,
	}
	testSuiteDefinition := func(testSuite *model_starlark_pb.TestSuiteBuilder) *model_starlark_pb.Target_DefinitionBuilder {
		return (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetTestSuite(testSuite.Build())
	}
	ruleTargetDefinition := func(test *model_starlark_pb.RuleTarget_TestBuilder, tags ...string) *model_starlark_pb.Target_DefinitionBuilder {
		return (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
				SetRuleIdentifier("@@rules+//:defs.bzl%my_rule").
				SetTags(protorecord.BuildRepeatedString(tags...)).
				SetTest(test.Build()).Build())
	}
	testOfSize := func(size model_starlark_pb.TestSize) *model_starlark_pb.RuleTarget_TestBuilder {
		return (&model_starlark_pb.RuleTarget_TestBuilder{}).
			SetSize(size)
	}
	expectTarget := func(e *MockTestSuiteTestsEnvironmentForTesting, l string, definition *model_starlark_pb.Target_DefinitionBuilder) {
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel(l)),
		).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.Target_ValueBuilder{}).
			SetDefinition(definition.Build()))))
	}
	computeTestSuiteTests := func(e *MockTestSuiteTestsEnvironmentForTesting, l string) ([]string, error) {
		value, err := bct.computer.ComputeTestSuiteTestsValue(ctx, testBuilderView[model_analysis_pb.TestSuiteTests_KeyView]((&model_analysis_pb.TestSuiteTests_KeyBuilder{}).SetLabel(l)), e)
		if err != nil {
			return nil, err
		}
		return getTargetLabels(t, testBuilderView[model_analysis_pb.TestSuiteTests_ValueView](value.Message).GetTargetLabels()), nil
	}

	t.Run("NotATestSuite", func(t *testing.T) {
		e := NewMockTestSuiteTestsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//foo:t", ruleTargetDefinition(testOfSize(model_starlark_pb.TestSize_SMALL)))

		_, err := computeTestSuiteTests(e, "@@main+//foo:t")
		require.EqualError(t, err, "target \"@@main+//foo:t\" is not a test suite")
	})

	t.Run("DoesNotExist", func(t *testing.T) {
		// Both the test suite and the tests it contains need
		// to exist.
		e := NewMockTestSuiteTestsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//foo:suite", nil)

		_, err := computeTestSuiteTests(e, "@@main+//foo:suite")
		require.EqualError(t, err, "target \"@@main+//foo:suite\" does not exist")

		e = NewMockTestSuiteTestsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//foo:suite", testSuiteDefinition((&model_starlark_pb.TestSuiteBuilder{}).
			SetTests(protorecord.BuildAll(newTestSuiteTests("@@main+//foo:missing"))).
			SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](allSizes...))))
		expectTarget(e, "@@main+//foo:missing", nil)

		_, err = computeTestSuiteTests(e, "@@main+//foo:suite")
		require.EqualError(t, err, "test \"@@main+//foo:missing\" does not exist")
	})

	t.Run("NoTests", func(t *testing.T) {
		// Test suites that don't list any tests explicitly have
		// the tests in their package filled in when the package
		// is loaded. If no tests are present, the test suite is
		// empty. The package should not be inspected again.
		e := NewMockTestSuiteTestsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//foo:suite", testSuiteDefinition((&model_starlark_pb.TestSuiteBuilder{}).
			SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](allSizes...))))

		labels, err := computeTestSuiteTests(e, "@@main+//foo:suite")
		require.NoError(t, err)
		require.Empty(t, labels)
	})

	t.Run("ExplicitTests", func(t *testing.T) {
		// Tests listed explicitly are subject to the test
		// suite's filters, even if tagged "manual". Tests that
		// are part of nested test suites are included without
		// applying these filters.
		e := NewMockTestSuiteTestsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//foo:suite", testSuiteDefinition((&model_starlark_pb.TestSuiteBuilder{}).
			SetTests(protorecord.BuildAll(newTestSuiteTests(
				"@@main+//bar:nested",
				"@@main+//foo:manual",
				"@@main+//foo:unrelated",
			))).
			SetPositiveTags(protorecord.BuildRepeatedString("integration")).
			SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](allSizes...))))
		expectTarget(e, "@@main+//bar:nested", testSuiteDefinition((&model_starlark_pb.TestSuiteBuilder{}).
			SetTests(protorecord.BuildAll(newTestSuiteTests("@@main+//bar:a"))).
			SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](allSizes...))))
		e.EXPECT().GetTestSuiteTestsValue(
			eqKey((&model_analysis_pb.TestSuiteTests_KeyBuilder{}).SetLabel("@@main+//bar:nested")),
		).Return(testMessageBuilderView[model_analysis_pb.TestSuiteTests_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](setTestMessages(&model_analysis_pb.TestSuiteTests_ValueBuilder{}, newTargetLabels("@@main+//bar:a", "@@main+//qux:z"), (*model_analysis_pb.TestSuiteTests_ValueBuilder).SetTargetLabels))))
		expectTarget(e, "@@main+//foo:manual", ruleTargetDefinition(testOfSize(model_starlark_pb.TestSize_SMALL), "integration", "manual"))
		expectTarget(e, "@@main+//foo:unrelated", ruleTargetDefinition(testOfSize(model_starlark_pb.TestSize_SMALL)))

		labels, err := computeTestSuiteTests(e, "@@main+//foo:suite")
		require.NoError(t, err)
		require.Equal(t, []string{
			"@@main+//bar:a",
			"@@main+//foo:manual",
			"@@main+//qux:z",
		}, labels)
	})

	t.Run("TestsInOtherObjects", func(t *testing.T) {
		// Lists of tests that are too large to store in a
		// single object are stored as B-trees.
		e := NewMockTestSuiteTestsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//foo:suite")),
		).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](newMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Target_ValueBuilder {
			return (&model_analysis_pb.Target_ValueBuilder{}).
				SetDefinition(testSuiteDefinition((&model_starlark_pb.TestSuiteBuilder{}).
					SetTests(protorecord.BuildRepeatedMessage((&model_starlark_pb.TestSuite_TestNodeBuilder{}).
						SetParent((&model_starlark_pb.TestSuite_TestNode_ParentBuilder{}).
							SetReference(attachObject(patcher, newObject(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
								return (&list_pb.ListBuilder[model_starlark_pb.TestSuite_TestNodeView]{}).SetElements(protorecord.BuildAll[model_starlark_pb.TestSuite_TestNodeView](newTestSuiteTests("@@main+//foo:a", "@@main+//foo:b")))
							})).Build()).Build()).Build(), (&model_starlark_pb.TestSuite_TestNodeBuilder{}).
						SetLeaf(wellknown.NewStringValue("@@main+//foo:c")).Build())).
					SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](allSizes...))).Build())
		})))
		expectTarget(e, "@@main+//foo:a", ruleTargetDefinition(testOfSize(model_starlark_pb.TestSize_SMALL)))
		expectTarget(e, "@@main+//foo:b", ruleTargetDefinition(testOfSize(model_starlark_pb.TestSize_SMALL)))
		expectTarget(e, "@@main+//foo:c", ruleTargetDefinition(testOfSize(model_starlark_pb.TestSize_SMALL)))

		labels, err := computeTestSuiteTests(e, "@@main+//foo:suite")
		require.NoError(t, err)
		require.Equal(t, []string{"@@main+//foo:a", "@@main+//foo:b", "@@main+//foo:c"}, labels)
	})

	t.Run("UnresolvableLabel", func(t *testing.T) {
		// Test suites may refer to tests in repos that are not
		// visible (e.g., dev dependencies of modules that are
		// not the root module). This should only cause an error
		// when the test suite is expanded.
		e := NewMockTestSuiteTestsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//foo:suite", testSuiteDefinition((&model_starlark_pb.TestSuiteBuilder{}).
			SetTests(protorecord.BuildAll(newTestSuiteTests("@@[unknown repo 'dev' requested from main+]//:t"))).
			SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](allSizes...))))

		_, err := computeTestSuiteTests(e, "@@main+//foo:suite")
		require.ErrorContains(t, err, "unknown repo 'dev' requested from main+")
	})

	t.Run("MissingDependencies", func(t *testing.T) {
		// All targets should be requested before returning
		// ErrMissingDependency, so that they can be loaded in
		// parallel.
		e := NewMockTestSuiteTestsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//foo:suite", testSuiteDefinition((&model_starlark_pb.TestSuiteBuilder{}).
			SetTests(protorecord.BuildAll(newTestSuiteTests("@@main+//foo:a", "@@main+//foo:b", "@@main+//foo:nested"))).
			SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](allSizes...))))
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//foo:a")),
		).Return(model_core.Message[model_analysis_pb.Target_ValueView, model_core.CreatedObjectTree]{})
		expectTarget(e, "@@main+//foo:b", ruleTargetDefinition(testOfSize(model_starlark_pb.TestSize_SMALL)))
		expectTarget(e, "@@main+//foo:nested", testSuiteDefinition((&model_starlark_pb.TestSuiteBuilder{}).
			SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](allSizes...))))
		e.EXPECT().GetTestSuiteTestsValue(
			eqKey((&model_analysis_pb.TestSuiteTests_KeyBuilder{}).SetLabel("@@main+//foo:nested")),
		).Return(model_core.Message[model_analysis_pb.TestSuiteTests_ValueView, model_core.CreatedObjectTree]{})

		_, err := computeTestSuiteTests(e, "@@main+//foo:suite")
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})

	t.Run("NeitherTestNorTestSuite", func(t *testing.T) {
		e := NewMockTestSuiteTestsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//foo:suite", testSuiteDefinition((&model_starlark_pb.TestSuiteBuilder{}).
			SetTests(protorecord.BuildAll(newTestSuiteTests("@@main+//foo:lib"))).
			SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](allSizes...))))
		expectTarget(e, "@@main+//foo:lib", ruleTargetDefinition(nil))

		_, err := computeTestSuiteTests(e, "@@main+//foo:suite")
		require.EqualError(t, err, "target \"@@main+//foo:lib\" is neither a test nor a test suite")
	})
}
