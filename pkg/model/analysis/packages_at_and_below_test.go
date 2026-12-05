package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/glob"
	"bonanza.build/pkg/model/analysis"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestPackagesAtAndBelow(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	// packageDirectory creates a directory that contains a BUILD
	// file, followed by a number of child directories.
	buildFileLeaves := &testLeaves{
		Files: []*testFileNode{{
			Name:       "BUILD.bazel",
			Properties: &model_filesystem_pb.FilePropertiesBuilder{},
		}},
	}
	packageDirectory := func(children ...testDirectoryNode) []*model_filesystem_pb.DirectoryEntryBuilder {
		return withDirectories(newTestDirectory(buildFileLeaves), children...)
	}
	plainDirectory := func(children ...testDirectoryNode) []*model_filesystem_pb.DirectoryEntryBuilder {
		return withDirectories(newTestDirectory(emptyLeaves), children...)
	}

	// compute computes the packages below "@@main+//foo" for a
	// directory hierarchy where "foo" has the provided children.
	compute := func(t *testing.T, fooChildren []testDirectoryNode, includes, excludes []string) (*model_analysis_pb.PackagesAtAndBelow_ValueBuilder, error) {
		e := NewMockPackagesAtAndBelowEnvironmentForTesting(ctrl)
		e.EXPECT().GetDirectoryAccessParametersObject(
			eqKey(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{}),
		).Return(&analysis.DirectoryReaders[model_core.CreatedObjectTree]{
			DirectoryEntries: model_parser.LookupParsedObjectReader(
				bct.parsedObjectPoolIngester,
				model_parser.NewProtoObjectParser[model_core.CreatedObjectTree, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]](),
			),
		}, true)
		e.EXPECT().GetRepoValue(
			eqKey((&model_analysis_pb.Repo_KeyBuilder{}).SetCanonicalRepo("main+")),
		).Return(testMessageBuilderView[model_analysis_pb.Repo_ValueView](newMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Repo_ValueBuilder {
			return (&model_analysis_pb.Repo_ValueBuilder{}).
				SetRootDirectoryReference((&model_filesystem_pb.DirectoryReferenceBuilder{}).
					SetReference(attachObject(patcher, newObject(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
						return testDirectoryMarshaler(plainDirectory(
							directoryNode("foo", packageDirectory(fooChildren...)),
						))
					})).Build()).Build())
		})))

		var pattern []byte
		if includes != nil {
			pattern = util.Must(glob.NewNFAFromPatterns(includes, excludes)).Bytes()
		}
		value, err := bct.computer.ComputePackagesAtAndBelowValue(ctx, testBuilderView[model_analysis_pb.PackagesAtAndBelow_KeyView]((&model_analysis_pb.PackagesAtAndBelow_KeyBuilder{}).SetBasePackage("@@main+//foo").SetPattern(pattern)), e)
		if err != nil {
			return nil, err
		}
		return value.Message, nil
	}

	// Directory hierarchy below "@@main+//foo" containing packages
	// "a", "b/c", "b/d/e" and "x". "a/nested" is a package as well,
	// but it should not be returned, as it is contained in "a".
	fooChildren := []testDirectoryNode{
		directoryNode("a", packageDirectory(
			directoryNode("nested", packageDirectory()),
		)),
		directoryNode("b", plainDirectory(
			directoryNode("c", packageDirectory()),
			directoryNode("d", plainDirectory(
				directoryNode("e", packageDirectory()),
			)),
		)),
		directoryNode("x", packageDirectory()),
	}

	t.Run("NoPattern", func(t *testing.T) {
		// Providing a pattern is mandatory.
		_, err := compute(t, fooChildren, nil, nil)
		require.ErrorContains(t, err, "invalid pattern")
	})

	for name, testCase := range map[string]struct {
		includes []string
		excludes []string
		expected []string
	}{
		"All":            {includes: []string{"**"}, expected: []string{"a", "b/c", "b/d/e", "x"}},
		"SingleLevel":    {includes: []string{"*"}, expected: []string{"a", "x"}},
		"Prefix":         {includes: []string{"b/*"}, expected: []string{"b/c"}},
		"Exclude":        {includes: []string{"**"}, excludes: []string{"b/d/**"}, expected: []string{"a", "b/c", "x"}},
		"NestedPackage":  {includes: []string{"a/nested"}, expected: nil},
		"NoMatches":      {includes: []string{"y"}, expected: nil},
		"ExactDirectory": {includes: []string{"b/d/e"}, expected: []string{"b/d/e"}},
	} {
		t.Run(name, func(t *testing.T) {
			value, err := compute(t, fooChildren, testCase.includes, testCase.excludes)
			require.NoError(t, err)
			requireEqualBuilders(t, setTestStrings((&model_analysis_pb.PackagesAtAndBelow_ValueBuilder{}).
				SetPackageAtBasePackage(true), testCase.expected, (*model_analysis_pb.PackagesAtAndBelow_ValueBuilder).SetPackagesBelowBasePackage), value)
		})
	}

	t.Run("Pruning", func(t *testing.T) {
		// Directories that cannot contain any matches should
		// not be inspected. Directory "broken" has invalid
		// contents, causing an error if it is inspected.
		children := append([]testDirectoryNode{
			directoryNode("broken", []*model_filesystem_pb.DirectoryEntryBuilder{{}}),
		}, fooChildren...)

		_, err := compute(t, children, []string{"**"}, nil)
		require.Error(t, err)

		value, err := compute(t, children, []string{"a", "b/**"}, nil)
		require.NoError(t, err)
		requireEqualBuilders(t, setTestStrings((&model_analysis_pb.PackagesAtAndBelow_ValueBuilder{}).
			SetPackageAtBasePackage(true), []string{"a", "b/c", "b/d/e"}, (*model_analysis_pb.PackagesAtAndBelow_ValueBuilder).SetPackagesBelowBasePackage), value)
	})
}
