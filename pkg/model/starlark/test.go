package starlark

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

// ParseTestSize converts the value of the "size" attribute of a test
// to its enumeration value (e.g., "small" to SMALL).
func ParseTestSize(s string) (model_starlark_pb.TestSize, error) {
	if size, ok := model_starlark_pb.TestSize_value[strings.ToUpper(s)]; ok && s == strings.ToLower(s) {
		return model_starlark_pb.TestSize(size), nil
	}
	return 0, fmt.Errorf("invalid test size %#v", s)
}

// ParseTestTimeout converts the value of the "timeout" attribute of a
// test to its enumeration value (e.g., "short" to SHORT).
func ParseTestTimeout(s string) (model_starlark_pb.TestTimeout, error) {
	if timeout, ok := model_starlark_pb.TestTimeout_value[strings.ToUpper(s)]; ok && s == strings.ToLower(s) {
		return model_starlark_pb.TestTimeout(timeout), nil
	}
	return 0, fmt.Errorf("invalid test timeout %#v", s)
}

// FormatTestSize converts a test size to the value of the "size"
// attribute of a test (e.g., SMALL to "small").
func FormatTestSize(size model_starlark_pb.TestSize) string {
	return strings.ToLower(size.String())
}

// FormatTestTimeout converts a test timeout to the value of the
// "timeout" attribute of a test (e.g., SHORT to "short").
func FormatTestTimeout(timeout model_starlark_pb.TestTimeout) string {
	return strings.ToLower(timeout.String())
}

// GetDefaultTestTimeout returns the timeout of a test whose "timeout"
// attribute is not set, which is determined by its size.
func GetDefaultTestTimeout(size model_starlark_pb.TestSize) model_starlark_pb.TestTimeout {
	switch size {
	case model_starlark_pb.TestSize_SMALL:
		return model_starlark_pb.TestTimeout_SHORT
	case model_starlark_pb.TestSize_MEDIUM:
		return model_starlark_pb.TestTimeout_MODERATE
	case model_starlark_pb.TestSize_LARGE:
		return model_starlark_pb.TestTimeout_LONG
	case model_starlark_pb.TestSize_ENORMOUS:
		return model_starlark_pb.TestTimeout_ETERNAL
	default:
		panic("unknown test size")
	}
}

// newRuleTargetTest constructs the message containing the values of
// attributes that are specific to tests, validating them in the
// process. If no timeout is provided, the timeout corresponding to the
// size of the test is used.
func newRuleTargetTest(size, timeout string, flaky, local bool, shardCount, args []*model_starlark_pb.Select_GroupBuilder) (*model_starlark_pb.RuleTarget_TestBuilder, model_starlark_pb.TestSize, error) {
	parsedSize, err := ParseTestSize(size)
	if err != nil {
		return nil, 0, fmt.Errorf("attribute \"size\": %w", err)
	}
	parsedTimeout := GetDefaultTestTimeout(parsedSize)
	if timeout != "" {
		parsedTimeout, err = ParseTestTimeout(timeout)
		if err != nil {
			return nil, 0, fmt.Errorf("attribute \"timeout\": %w", err)
		}
	}
	test := (&model_starlark_pb.RuleTarget_TestBuilder{}).
		SetSize(parsedSize).
		SetTimeout(parsedTimeout).
		SetFlaky(flaky).
		SetLocal(local)
	test.SetShardCount(protorecord.BuildAll(shardCount))
	test.SetArgs(protorecord.BuildAll(args))
	return test, parsedSize, nil
}

// allTestSizes contains all test sizes, in sorted order.
var allTestSizes = []model_starlark_pb.TestSize{
	model_starlark_pb.TestSize_SMALL,
	model_starlark_pb.TestSize_MEDIUM,
	model_starlark_pb.TestSize_LARGE,
	model_starlark_pb.TestSize_ENORMOUS,
}

// testSizes is the type of the list of test sizes for which tests are
// eligible to be part of a test suite.
type testSizes = protorecord.RepeatedInt[model_starlark_pb.TestSize]

// containsTestSize returns whether a list of test sizes contains a given
// test size.
func containsTestSize(sizes testSizes, size model_starlark_pb.TestSize) bool {
	for s := range sizes.Values() {
		if s == size {
			return true
		}
	}
	return false
}

type testSuiteFilter struct {
	positiveTags protorecord.RepeatedString
	negativeTags protorecord.RepeatedString
	sizes        testSizes
}

func (f testSuiteFilter) GetPositiveTags() protorecord.RepeatedString {
	return f.positiveTags
}

func (f testSuiteFilter) GetNegativeTags() protorecord.RepeatedString {
	return f.negativeTags
}

func (f testSuiteFilter) GetSizes() testSizes {
	return f.sizes
}

// newTestSuite constructs the message containing the definition of a
// test suite, without its list of tests. Tags of the test suite are
// split up into positive and negative tags, test sizes, and the
// "manual" tag.
//
// Like Bazel, tags prefixed with "-" are negative, while tags prefixed
// with "+" are positive. The latter allows tests to be filtered by
// tags that would otherwise have a special meaning (e.g., "+manual").
func newTestSuite(tags []string) (*model_starlark_pb.TestSuiteBuilder, testSuiteFilter, error) {
	var positiveTags, negativeTags []string
	var manual bool

	// Like Bazel, the size of a test is treated as one of its tags.
	// Start with all sizes, and remove the ones that don't match
	// each of the tags corresponding to test sizes. As tests only
	// have a single size, providing multiple positive sizes causes
	// no sizes to remain.
	sizes := slices.Clone(allTestSizes)
	filterSizes := func(size model_starlark_pb.TestSize, isPositive bool) {
		newSizes := sizes[:0]
		for _, s := range sizes {
			if (s == size) == isPositive {
				newSizes = append(newSizes, s)
			}
		}
		sizes = newSizes
	}
	for _, tag := range tags {
		if negativeTag, ok := strings.CutPrefix(tag, "-"); ok {
			if size, err := ParseTestSize(negativeTag); err == nil {
				filterSizes(size, false)
			} else {
				negativeTags = append(negativeTags, negativeTag)
			}
		} else if positiveTag, ok := strings.CutPrefix(tag, "+"); ok {
			if size, err := ParseTestSize(positiveTag); err == nil {
				filterSizes(size, true)
			} else {
				positiveTags = append(positiveTags, positiveTag)
			}
		} else if tag == "manual" {
			manual = true
		} else if size, err := ParseTestSize(tag); err == nil {
			filterSizes(size, true)
		} else {
			positiveTags = append(positiveTags, tag)
		}
	}

	slices.Sort(positiveTags)
	positiveTags = slices.Compact(positiveTags)
	slices.Sort(negativeTags)
	negativeTags = slices.Compact(negativeTags)
	for _, tag := range negativeTags {
		if _, found := slices.BinarySearch(positiveTags, tag); found {
			return nil, testSuiteFilter{}, fmt.Errorf("attribute \"tags\": tag %#v is both positive and negative", tag)
		}
	}

	// Reject test suites for which no sizes are eligible, as these
	// are most likely the result of a mistake.
	if len(sizes) == 0 {
		return nil, testSuiteFilter{}, errors.New("attribute \"tags\": no eligible test sizes")
	}

	builtPositiveTags := protorecord.BuildRepeatedString(positiveTags...)
	builtNegativeTags := protorecord.BuildRepeatedString(negativeTags...)
	builtSizes := protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](sizes...)
	return (&model_starlark_pb.TestSuiteBuilder{}).
			SetManual(manual).
			SetPositiveTags(builtPositiveTags).
			SetNegativeTags(builtNegativeTags).
			SetSizes(builtSizes),
		testSuiteFilter{
			positiveTags: protorecord.ToView(builtPositiveTags),
			negativeTags: protorecord.ToView(builtNegativeTags),
			sizes:        protorecord.ToView(builtSizes),
		},
		nil
}

// isSpecialTestSuiteTag returns true if a tag of a test suite would not
// be interpreted as a positive tag if not prefixed with "+".
func isSpecialTestSuiteTag(tag string) bool {
	if tag == "manual" || strings.HasPrefix(tag, "-") || strings.HasPrefix(tag, "+") {
		return true
	}
	_, err := ParseTestSize(tag)
	return err == nil
}

// GetTestSuiteTags returns the tags of a test suite in a form that can
// be provided to test_suite(), which is equivalent to the tags that
// were originally provided. Tags are sorted alphabetically.
func GetTestSuiteTags(testSuite interface {
	GetPositiveTags() protorecord.RepeatedString
	GetNegativeTags() protorecord.RepeatedString
	GetSizes() testSizes
	GetManual() bool
},
) []string {
	positiveTags, negativeTags, sizes := testSuite.GetPositiveTags(), testSuite.GetNegativeTags(), testSuite.GetSizes()
	tags := make([]string, 0, positiveTags.Len()+negativeTags.Len()+len(allTestSizes)+1)
	for positiveTag := range positiveTags.Values() {
		tag := positiveTag
		if isSpecialTestSuiteTag(tag) {
			tag = "+" + tag
		}
		tags = append(tags, tag)
	}
	for negativeTag := range negativeTags.Values() {
		tags = append(tags, "-"+negativeTag)
	}
	if sizes.Len() == 1 {
		// Only tests of a single size are eligible.
		tags = append(tags, FormatTestSize(sizes.At(0)))
	} else {
		// Tests of multiple sizes are eligible. This can only
		// be expressed by excluding the other sizes.
		for _, size := range allTestSizes {
			if !containsTestSize(sizes, size) {
				tags = append(tags, "-"+FormatTestSize(size))
			}
		}
	}
	if testSuite.GetManual() {
		tags = append(tags, "manual")
	}
	slices.Sort(tags)
	return tags
}

// GetTestSuiteQueryTags returns the tags of a test suite that are
// matched by the tag() query function, and are reported by attr(),
// which are its positive tags and the "manual" tag. Tags are sorted
// alphabetically and deduplicated.
func GetTestSuiteQueryTags(testSuite interface {
	GetPositiveTags() protorecord.RepeatedString
	GetManual() bool
},
) []string {
	tags := testSuite.GetPositiveTags().ToSlice()
	if testSuite.GetManual() {
		if index, found := slices.BinarySearch(tags, "manual"); !found {
			tags = slices.Insert(tags, index, "manual")
		}
	}
	return tags
}

// TestSuiteMatchesTest returns true if a test, having a given set of
// tags and size, passes the filters on tags and sizes of a test suite.
// The tags of the test must be sorted alphabetically.
func TestSuiteMatchesTest[TTestSuite interface {
	GetSizes() testSizes
	GetPositiveTags() protorecord.RepeatedString
	GetNegativeTags() protorecord.RepeatedString
}](testSuite TTestSuite, testTags []string, testSize model_starlark_pb.TestSize) bool {
	if !containsTestSize(testSuite.GetSizes(), testSize) {
		return false
	}
	for tag := range testSuite.GetPositiveTags().Values() {
		if _, found := slices.BinarySearch(testTags, tag); !found {
			return false
		}
	}
	for tag := range testSuite.GetNegativeTags().Values() {
		if _, found := slices.BinarySearch(testTags, tag); found {
			return false
		}
	}
	return true
}

// StringListEntry is a node of a B-tree of type TestSuite.TestNode under
// construction.
type StringListEntry = btree.Node[wellknown.StringValueView, wellknown.EmptyView, struct{}]

// NewStringListBuilder creates a B-tree builder for lists of strings.
func NewStringListBuilder[TReference any, TMetadata model_core.ReferenceMetadata](options *ValueEncodingOptions[TReference, TMetadata]) btree.Builder[wellknown.StringValueView, wellknown.EmptyView, struct{}, TMetadata] {
	return btree.NewBuilder(
		options.Context,
		options.btreeOptions(),
		btree.Summarizer[wellknown.StringValueView, wellknown.EmptyView, struct{}](btree.NoSummarizer[wellknown.StringValueView]{}),
	)
}

// buildTestSuiteTests creates a B-tree containing the labels of the
// tests that are part of a test suite. As the list of tests may be
// large, it is spread out across multiple objects if needed. Labels
// are sorted alphabetically and deduplicated.
func buildTestSuiteTests[TReference any, TMetadata model_core.ReferenceMetadata](tests []string, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[[]StringListEntry, TMetadata], error) {
	sortedTests := slices.Clone(tests)
	slices.Sort(sortedTests)
	sortedTests = slices.Compact(sortedTests)

	treeBuilder := NewStringListBuilder(options)
	defer treeBuilder.Discard()
	for _, test := range sortedTests {
		if err := treeBuilder.PushLeaf(model_core.NewSimplePatchedMessage[TMetadata](wellknown.NewStringValue(test)), struct{}{}); err != nil {
			return model_core.PatchedMessage[[]StringListEntry, TMetadata]{}, err
		}
	}
	return treeBuilder.FinalizeList()
}
