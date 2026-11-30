package analysis

import (
	"context"
	"errors"
	"fmt"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"
)

// allTestSuiteTests returns the labels of the tests and test suites
// that are listed in the "tests" attribute of a test suite. As this
// list may be large, it is stored as a B-tree.
func allTestSuiteTests[TReference object.BasicReference](ctx context.Context, analysisReaders *Readers[TReference], tests model_core.Message[protorecord.Repeated[model_starlark_pb.StringListView], TReference], errOut *error) iter.Seq[string] {
	return func(yield func(string) bool) {
		for entry := range btree.AllLeaves(
			ctx,
			analysisReaders.TestSuiteTest,
			tests,
			func(entry model_core.Message[model_starlark_pb.StringListView, TReference]) (model_core_pb.DecodableReferenceView, error) {
				return entry.Message.GetParent().GetReference(), nil
			},
			errOut,
		) {
			level, ok := entry.Message.GetLeaf(), entry.Message.WhichLevel() == model_core_btree_pb.Node_Leaf_case
			if !ok {
				*errOut = errors.New("not a valid leaf entry")
				return
			}
			if !yield(level.GetValue()) {
				return
			}
		}
	}
}

func (c *baseComputer[TReference, TMetadata]) ComputeTestSuiteTestsValue(ctx context.Context, key model_analysis_pb.TestSuiteTests_KeyView, e TestSuiteTestsEnvironment[TReference, TMetadata]) (PatchedTestSuiteTestsValue[TMetadata], error) {
	analysisEncoders, gotAnalysisEncoders := getAnalysisEncoders(e)

	targetValue := e.GetTargetValue((&model_analysis_pb.Target_KeyBuilder{}).
		SetLabel(key.GetLabel()))
	if !targetValue.IsSet() || !gotAnalysisEncoders {
		return PatchedTestSuiteTestsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	analysisReaders := &analysisEncoders.Readers
	targetValueDefinition := targetValue.Message.GetDefinition()
	if !targetValueDefinition.IsSet() {
		return PatchedTestSuiteTestsValue[TMetadata]{}, fmt.Errorf("target %#v does not exist", key.GetLabel())
	}
	definition := targetValueDefinition.GetTestSuite()
	if !definition.IsSet() {
		return PatchedTestSuiteTestsValue[TMetadata]{}, fmt.Errorf("target %#v is not a test suite", key.GetLabel())
	}
	testSuite := targetValue.Message.GetDefinition().GetTestSuite()

	// Tests that are part of the test suite directly are only
	// included if they pass the test suite's filters. Tests that
	// are part of nested test suites are included without applying
	// these filters, as is the case for Bazel.
	tests := labelSet{}
	var nestedTestSuites []model_core.Message[protorecord.Repeated[model_analysis_pb.TargetLabelView], TReference]
	// Load the targets in batches, so that the number of
	// targets that is loaded into memory at once is
	// bounded. Request all targets before returning
	// ErrMissingDependency, so that they can be loaded
	// concurrently.
	missingDependencies := false
	batch := make([]label.CanonicalLabel, 0, queryStreamingBatchSize)
	flushBatch := func() error {
		for _, testLabel := range batch {
			testLabelStr := testLabel.String()
			testValue := e.GetTargetValue((&model_analysis_pb.Target_KeyBuilder{}).
				SetLabel(testLabelStr))
			if !testValue.IsSet() {
				missingDependencies = true
				continue
			}
			testValueDefinition := testValue.Message.GetDefinition()
			if !testValueDefinition.IsSet() {
				return fmt.Errorf("test %#v does not exist", testLabelStr)
			}
			// TODO: Decode definitions using views.
			testKind := testValue.Message.GetDefinition()
			switch testKind.WhichKind() {
			case model_starlark_pb.Target_Definition_RuleTarget_case:
				ruleTarget := testValueDefinition.GetRuleTarget()
				if test := ruleTarget.GetTest(); test.IsSet() {
					if model_starlark.TestSuiteMatchesTest(testSuite, ruleTarget.GetTags(), test.GetSize()) {
						tests[testLabel] = struct{}{}
					}
					continue
				}
			case model_starlark_pb.Target_Definition_TestSuite_case:
				nestedTestSuiteTests := e.GetTestSuiteTestsValue((&model_analysis_pb.TestSuiteTests_KeyBuilder{}).
					SetLabel(testLabelStr))
				if !nestedTestSuiteTests.IsSet() {
					missingDependencies = true
					continue
				}
				nestedTestSuites = append(nestedTestSuites, model_core.Nested(nestedTestSuiteTests, nestedTestSuiteTests.Message.GetTargetLabels()))
				continue
			}
			return fmt.Errorf("target %#v is neither a test nor a test suite", testLabelStr)
		}
		batch = batch[:0]
		return nil
	}
	var errIter error
	for testLabelStr := range allTestSuiteTests(ctx, analysisReaders, model_core.Nested(targetValue, testSuite.GetTests()), &errIter) {
		testLabel, err := canonicalizeQueryLabel(testLabelStr)
		if err != nil {
			return PatchedTestSuiteTestsValue[TMetadata]{}, err
		}
		batch = append(batch, testLabel)
		if len(batch) == queryStreamingBatchSize {
			if err := flushBatch(); err != nil {
				return PatchedTestSuiteTestsValue[TMetadata]{}, err
			}
		}
	}
	if errIter != nil {
		return PatchedTestSuiteTestsValue[TMetadata]{}, fmt.Errorf("failed to read tests: %w", errIter)
	}
	if err := flushBatch(); err != nil {
		return PatchedTestSuiteTestsValue[TMetadata]{}, err
	}
	if missingDependencies {
		return PatchedTestSuiteTestsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	targetLabels, err := c.mergeTargetLabels(ctx, e, analysisEncoders, append(nestedTestSuites, newTargetLabelLeafViews[TReference](tests.sorted())))
	if err != nil {
		return PatchedTestSuiteTestsValue[TMetadata]{}, err
	}
	value := &model_analysis_pb.TestSuiteTests_ValueBuilder{}
	addTargetLabelNodes(targetLabels.Message, value.AddTargetLabels)
	return model_core.NewPatchedMessage(value, targetLabels.Patcher), nil
}

// TestSuiteTestsEnvironmentForTesting is used to generate mocks for
// testing ComputeTestSuiteTestsValue().
type TestSuiteTestsEnvironmentForTesting TestSuiteTestsEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
