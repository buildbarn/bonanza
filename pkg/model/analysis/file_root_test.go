package analysis_test

import (
	"sort"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_analysis "bonanza.build/pkg/model/analysis"
	model_core "bonanza.build/pkg/model/core"
	model_format "bonanza.build/pkg/model/format"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

// testFileNode is a regular file that can be added to a directory
// using testLeaves.
type testFileNode struct {
	Name       string
	Properties *model_filesystem_pb.FilePropertiesBuilder
}

// testSymlinkNode is a symbolic link that can be added to a directory
// using testLeaves.
type testSymlinkNode struct {
	Name   string
	Target string
}

// testLeaves contains the files and symbolic links of a directory
// that is constructed using newTestDirectory().
type testLeaves struct {
	Files    []*testFileNode
	Symlinks []*testSymlinkNode
}

// emptyLeaves can be provided to newTestDirectory() to indicate that a
// directory contains no files or symlinks.
var emptyLeaves = &testLeaves{}

// newTestDirectory creates the entries of a directory containing files and
// symbolic links. Subdirectories can be added using withDirectories().
func newTestDirectory(leaves *testLeaves) []*model_filesystem_pb.DirectoryEntryBuilder {
	var entries []*model_filesystem_pb.DirectoryEntryBuilder
	for _, file := range leaves.Files {
		entries = append(entries, newTestDirectoryEntry(file.Name, false, (&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
			SetFile(file.Properties.Build())))
	}
	for _, symlink := range leaves.Symlinks {
		entries = append(entries, newTestDirectoryEntry(symlink.Name, false, (&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
			SetSymlink((&model_filesystem_pb.SymlinkPropertiesBuilder{}).
				SetTarget(symlink.Target).Build())))
	}
	return sortTestDirectory(entries, nil)
}

// sortTestDirectory constructs the entries of a directory from a list of
// nodes and the contents of the subdirectories, keyed by name. Nodes
// are sorted by name, and are preceded by the contents of the
// subdirectories in the same order.
func sortTestDirectory(nodes []*model_filesystem_pb.DirectoryEntryBuilder, contents map[string][]*model_filesystem_pb.DirectoryEntryBuilder) []*model_filesystem_pb.DirectoryEntryBuilder {
	sort.Slice(nodes, func(i, j int) bool {
		return testDirectoryEntryNodes[nodes[i]].name < testDirectoryEntryNodes[nodes[j]].name
	})
	var entries []*model_filesystem_pb.DirectoryEntryBuilder
	for _, node := range nodes {
		if info := testDirectoryEntryNodes[node]; info.isDirectory {
			children := contents[info.name]
			entry := (&model_filesystem_pb.DirectoryEntryBuilder{}).
				SetLeaf((&model_filesystem_pb.DirectoryLeafBuilder{}).
					SetDirectoryContents((&list_pb.ListBuilder[model_filesystem_pb.DirectoryEntryView]{}).
						SetElements(protorecord.BuildAll(children)).Build()).Build())
			testDirectoryContentsChildren[entry] = children
			entries = append(entries, entry)
		}
	}
	return append(entries, nodes...)
}

// testDirectoryContentsChildren keeps track of the children of
// DirectoryEntry messages created by sortTestDirectory() that hold the
// contents of a subdirectory. These cannot be extracted from the
// builders, as these don't provide access to message fields.
var testDirectoryContentsChildren = map[*model_filesystem_pb.DirectoryEntryBuilder][]*model_filesystem_pb.DirectoryEntryBuilder{}

// testDirectoryEntryNodeInfo contains the properties of the node
// contained in a DirectoryEntry message constructed by a test that are
// needed to construct directories.
type testDirectoryEntryNodeInfo struct {
	name        string
	isDirectory bool
}

// testDirectoryEntryNodes keeps track of the properties of the nodes
// contained in DirectoryEntry messages created by
// newTestDirectoryEntry(). These cannot be obtained by marshaling the
// messages, as the indices of the references contained in them are
// not assigned yet.
var testDirectoryEntryNodes = map[*model_filesystem_pb.DirectoryEntryBuilder]testDirectoryEntryNodeInfo{}

// newTestDirectoryEntry creates a DirectoryEntry message containing a
// node, setting its name.
func newTestDirectoryEntry(name string, isDirectory bool, node *model_filesystem_pb.DirectoryLeaf_NodeBuilder) *model_filesystem_pb.DirectoryEntryBuilder {
	entry := (&model_filesystem_pb.DirectoryEntryBuilder{}).
		SetLeaf((&model_filesystem_pb.DirectoryLeafBuilder{}).
			SetNode(node.SetName(name).Build()).Build())
	testDirectoryEntryNodes[entry] = testDirectoryEntryNodeInfo{
		name:        name,
		isDirectory: isDirectory,
	}
	return entry
}

// testDirectoryDirectoriesCount returns the number of subdirectories
// of a directory constructed using newTestDirectory().
func testDirectoryDirectoriesCount(directory []*model_filesystem_pb.DirectoryEntryBuilder) uint32 {
	count := uint32(0)
	for _, entry := range directory {
		if testDirectoryEntryNodes[entry].isDirectory {
			count++
		}
	}
	return count
}

// testDirectoryMarshaler marshals a directory into an object that can
// be referenced by a DirectoryReference.
func testDirectoryMarshaler(directory []*model_filesystem_pb.DirectoryEntryBuilder) protorecord.PayloadBuilder {
	return model_format.MessageListMarshaler[*model_filesystem_pb.DirectoryEntryBuilder]{}.NewMarshaler(directory)
}

// testDirectoryNode is a child directory that can be added to a
// directory using withDirectories().
type testDirectoryNode struct {
	name      string
	directory []*model_filesystem_pb.DirectoryEntryBuilder
}

func directoryNode(name string, directory []*model_filesystem_pb.DirectoryEntryBuilder) testDirectoryNode {
	return testDirectoryNode{
		name:      name,
		directory: directory,
	}
}

// withDirectories adds child directories to a directory. The
// contents of all child directories are stored inline.
func withDirectories(directory []*model_filesystem_pb.DirectoryEntryBuilder, children ...testDirectoryNode) []*model_filesystem_pb.DirectoryEntryBuilder {
	var nodes []*model_filesystem_pb.DirectoryEntryBuilder
	var existingContents [][]*model_filesystem_pb.DirectoryEntryBuilder
	for _, entry := range directory {
		if _, ok := testDirectoryEntryNodes[entry]; ok {
			nodes = append(nodes, entry)
		} else {
			existingContents = append(existingContents, testDirectoryContentsChildren[entry])
		}
	}
	contents := map[string][]*model_filesystem_pb.DirectoryEntryBuilder{}
	directoryIndex := 0
	for _, node := range nodes {
		if info := testDirectoryEntryNodes[node]; info.isDirectory {
			contents[info.name] = existingContents[directoryIndex]
			directoryIndex++
		}
	}
	for _, child := range children {
		nodes = append(nodes, newTestDirectoryEntry(child.name, true, (&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
			SetDirectory((&model_filesystem_pb.DirectoryPropertiesBuilder{}).
				SetDirectoriesCount(testDirectoryDirectoriesCount(child.directory)).Build())))
		contents[child.name] = child.directory
	}
	return sortTestDirectory(nodes, contents)
}

// singleChildDirectoryContents can be used to construct a directory
// that only contains a single child that is also a directory.
func singleChildDirectoryContents(name string, childContents []*model_filesystem_pb.DirectoryEntryBuilder) []*model_filesystem_pb.DirectoryEntryBuilder {
	return withDirectories(newTestDirectory(emptyLeaves), directoryNode(name, childContents))
}

func TestFileRoot(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	exampleConfiguration := newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
		return model_format.MessageListMarshaler[*model_starlark_pb.BuildSettingOverrideListBuilder]{}.NewMarshaler([]*model_starlark_pb.BuildSettingOverrideListBuilder{
			(&model_starlark_pb.BuildSettingOverrideListBuilder{}).
				SetLeaf((&model_starlark_pb.BuildSettingOverrideBuilder{}).
					SetLabel("@@bazel_tools+//command_line_option:platforms").
					SetValue((&model_starlark_pb.ValueBuilder{}).
						SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
							SetElements(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
								SetLeaf((&model_starlark_pb.ValueBuilder{}).
									SetLabel("@@platforms+//host").Build()).Build())).Build()).Build()).Build()),
		})
	})

	t.Run("MissingFile", func(t *testing.T) {
		// Request needs to contain a Starlark File object.
		e := NewMockFileRootEnvironmentForTesting(ctrl)

		_, err := bct.computer.ComputeFileRootValue(
			ctx,
			testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](
				(&model_analysis_pb.FileRoot_KeyBuilder{}).
					SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT),
			)),
			e,
		)
		require.EqualError(t, err, "no file provided")
	})

	t.Run("BadLabel", func(t *testing.T) {
		// Label in Starlark File object needs to be well formed.
		e := NewMockFileRootEnvironmentForTesting(ctrl)

		_, err := bct.computer.ComputeFileRootValue(
			ctx,
			testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](
				(&model_analysis_pb.FileRoot_KeyBuilder{}).
					SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT).
					SetFile((&model_starlark_pb.FileBuilder{}).
						SetLabel("this is not a valid label").Build()),
			)),
			e,
		)
		require.ErrorContains(t, err, "invalid file label: ")
	})

	t.Run("SourceFile", func(t *testing.T) {
		t.Run("NonExistent", func(t *testing.T) {
			// Labels that refer to non-existent files
			// should cause the creation of a file root to
			// fail.
			e := NewMockFileRootEnvironmentForTesting(ctrl)
			bct.expectGetDirectoryCreationParametersObject(t, e)
			bct.expectGetDirectoryAccessParametersObject(t, e)
			e.EXPECT().GetRepoValue(
				eqKey((&model_analysis_pb.Repo_KeyBuilder{}).SetCanonicalRepo("myrepo+")),
			).Return(testMessageBuilderView[model_analysis_pb.Repo_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Repo_ValueBuilder {
				return (&model_analysis_pb.Repo_ValueBuilder{}).
					SetRootDirectoryReference((&model_filesystem_pb.DirectoryReferenceBuilder{}).
						SetReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
							return testDirectoryMarshaler(newTestDirectory(&testLeaves{
								Files: []*testFileNode{{
									Name:       "bar",
									Properties: &model_filesystem_pb.FilePropertiesBuilder{},
								}},
							}))
						})).Build()).
						SetDirectoriesCount(0).
						SetMaximumSymlinkEscapementLevels(0).Build())
			})))

			_, err := bct.computer.ComputeFileRootValue(
				ctx,
				testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](
					(&model_analysis_pb.FileRoot_KeyBuilder{}).
						SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT).
						SetFile((&model_starlark_pb.FileBuilder{}).
							SetLabel("@@myrepo+//:foo").Build()),
				)),
				e,
			)
			require.ErrorContains(t, err, "Path does not exist")
		})

		t.Run("SuccessSimple", func(t *testing.T) {
			// Simple scenario in which the path resolves to
			// a regular file. The resulting root should
			// only contain the specified file. Any
			// unrelated files should be removed.
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				bct.expectGetDirectoryAccessParametersObject(t, e)
				e.EXPECT().GetRepoValue(
					eqKey((&model_analysis_pb.Repo_KeyBuilder{}).SetCanonicalRepo("myrepo+")),
				).Return(testMessageBuilderView[model_analysis_pb.Repo_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Repo_ValueBuilder {
					return (&model_analysis_pb.Repo_ValueBuilder{}).
						SetRootDirectoryReference((&model_filesystem_pb.DirectoryReferenceBuilder{}).
							SetReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
								return testDirectoryMarshaler(newTestDirectory(&testLeaves{
									Files: []*testFileNode{
										{
											Name:       "bar",
											Properties: &model_filesystem_pb.FilePropertiesBuilder{},
										},
										{
											Name:       "foo",
											Properties: &model_filesystem_pb.FilePropertiesBuilder{},
										},
									},
								}))
							})).Build()).
							SetDirectoriesCount(0).
							SetMaximumSymlinkEscapementLevels(0).Build())
				})))

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](
						(&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:bar").Build()),
					)),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				// When source files are placed in input
				// roots, they should be named
				// "external/${repo}/${file}".
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_INPUT_ROOT)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"external",
						singleChildDirectoryContents(
							"myrepo+",
							newTestDirectory(&testLeaves{
								Files: []*testFileNode{
									{
										Name:       "bar",
										Properties: &model_filesystem_pb.FilePropertiesBuilder{},
									},
								},
							}),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				// When source files are placed in
				// runfiles directories, they should be
				// named "${repo}/${file}".
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_RUNFILES)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{
									Name:       "bar",
									Properties: &model_filesystem_pb.FilePropertiesBuilder{},
								},
							},
						}),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})

		t.Run("SuccessComplexDirectory", func(t *testing.T) {
			// Bazel also allows source files to refer to
			// directories. In older versions of Bazel this
			// was unsound, but in recent versions they have
			// made various improvements.
			//
			// These directories may contain symbolic links,
			// which may escape the containing directory or
			// even repository root directory. Referencing
			// files in other repos should cause them to be
			// loaded as well.
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				bct.expectGetDirectoryAccessParametersObject(t, e)
				e.EXPECT().GetRepoValue(
					eqKey((&model_analysis_pb.Repo_KeyBuilder{}).SetCanonicalRepo("myrepo+")),
				).Return(testMessageBuilderView[model_analysis_pb.Repo_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Repo_ValueBuilder {
					return (&model_analysis_pb.Repo_ValueBuilder{}).
						SetRootDirectoryReference((&model_filesystem_pb.DirectoryReferenceBuilder{}).
							SetReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
								return testDirectoryMarshaler(withDirectories(newTestDirectory(&testLeaves{
									Files: []*testFileNode{
										{Name: "file1", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
										{Name: "file2", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
										{Name: "file3", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
										{Name: "file4", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
									},
								}), directoryNode("dir1", withDirectories(newTestDirectory(&testLeaves{
									Symlinks: []*testSymlinkNode{
										{Name: "dir2", Target: "../dir2"},
										{Name: "file1", Target: "../file1"},
										{Name: "file5", Target: "../../otherrepo+/file5"},
									},
								}), directoryNode("nested", newTestDirectory(&testLeaves{
									Symlinks: []*testSymlinkNode{
										{Name: "file3", Target: "../../file3"},
									},
								})),
								// TODO: Directories belonging to other packages should
								// likely be removed.
								/*
									directoryNode("other_package", newTestDirectory(&testLeaves{
												Files: []*testFileNode{
													{Name: "BUILD.bazel", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
													{Name: "foo", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
												},
											})),
								*/)),
									directoryNode("dir2", newTestDirectory(&testLeaves{
										Symlinks: []*testSymlinkNode{
											{Name: "file2", Target: "../file2"},
											{Name: "self", Target: "."},
										},
									}))))
							})).Build()).
							SetDirectoriesCount(0).
							SetMaximumSymlinkEscapementLevels(0).Build())
				})))
				e.EXPECT().GetRepoValue(
					eqKey((&model_analysis_pb.Repo_KeyBuilder{}).SetCanonicalRepo("otherrepo+")),
				).Return(testMessageBuilderView[model_analysis_pb.Repo_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Repo_ValueBuilder {
					return (&model_analysis_pb.Repo_ValueBuilder{}).
						SetRootDirectoryReference((&model_filesystem_pb.DirectoryReferenceBuilder{}).
							SetReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
								return testDirectoryMarshaler(newTestDirectory(&testLeaves{
									Files: []*testFileNode{
										{Name: "file5", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
										{Name: "file6", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
									},
								}))
							})).Build()).
							SetDirectoriesCount(0).
							SetMaximumSymlinkEscapementLevels(0).Build())
				})))

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](
						(&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:dir1").Build()),
					)),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_INPUT_ROOT)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"external",
						withDirectories(newTestDirectory(emptyLeaves), directoryNode("myrepo+", withDirectories(newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{Name: "file1", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
								{Name: "file2", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
								{Name: "file3", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
							},
						}), directoryNode("dir1", withDirectories(newTestDirectory(&testLeaves{
							Symlinks: []*testSymlinkNode{
								{Name: "dir2", Target: "../dir2"},
								{Name: "file1", Target: "../file1"},
								{Name: "file5", Target: "../../otherrepo+/file5"},
							},
						}), directoryNode("nested", newTestDirectory(&testLeaves{
							Symlinks: []*testSymlinkNode{
								{Name: "file3", Target: "../../file3"},
							},
						})))),
							directoryNode("dir2", newTestDirectory(&testLeaves{
								Symlinks: []*testSymlinkNode{
									{Name: "file2", Target: "../file2"},
									{Name: "self", Target: "."},
								},
							})))),
							directoryNode("otherrepo+", newTestDirectory(&testLeaves{
								Files: []*testFileNode{
									{Name: "file5", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
								},
							}))),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_RUNFILES)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, withDirectories(newTestDirectory(emptyLeaves), directoryNode("myrepo+", withDirectories(newTestDirectory(&testLeaves{
						Files: []*testFileNode{
							{Name: "file1", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
							{Name: "file2", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
							{Name: "file3", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
						},
					}), directoryNode("dir1", withDirectories(newTestDirectory(&testLeaves{
						Symlinks: []*testSymlinkNode{
							{Name: "dir2", Target: "../dir2"},
							{Name: "file1", Target: "../file1"},
							{Name: "file5", Target: "../../otherrepo+/file5"},
						},
					}), directoryNode("nested", newTestDirectory(&testLeaves{
						Symlinks: []*testSymlinkNode{
							{Name: "file3", Target: "../../file3"},
						},
					})))),
						directoryNode("dir2", newTestDirectory(&testLeaves{
							Symlinks: []*testSymlinkNode{
								{Name: "file2", Target: "../file2"},
								{Name: "self", Target: "."},
							},
						})))),
						directoryNode("otherrepo+", newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{Name: "file5", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
							},
						}))), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})
	})

	t.Run("Action", func(t *testing.T) {
		// TODO: Test error cases.

		t.Run("SuccessSimpleFile", func(t *testing.T) {
			// Request an output file belonging to an action
			// that yields multiple outputs. The resulting
			// file root should only contain the file that's
			// requested.
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectCaptureExistingObject(e).Times(3)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				bct.expectGetDirectoryAccessParametersObject(t, e)
				e.EXPECT().GetTargetOutputValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
						return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
							SetLabel("@@myrepo+//:foo").
							SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
								SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
							SetPackageRelativePath("foo.o")
					}),
				).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
					return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
						SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
							SetActionId([]byte{
								0x7a, 0xb1, 0x08, 0xae, 0x94, 0x2d, 0x7d, 0xab,
								0x16, 0x25, 0xd8, 0xbd, 0xc6, 0xd8, 0xdf, 0x27,
							}).Build())
				})))
				e.EXPECT().GetTargetActionResultValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_KeyBuilder {
						return (&model_analysis_pb.TargetActionResult_KeyBuilder{}).
							SetId((&model_analysis_pb.TargetActionIdBuilder{}).
								SetLabel("@@myrepo+//:foo").
								SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
									SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
								SetActionId([]byte{
									0x7a, 0xb1, 0x08, 0xae, 0x94, 0x2d, 0x7d, 0xab,
									0x16, 0x25, 0xd8, 0xbd, 0xc6, 0xd8, 0xdf, 0x27,
								}).Build())
					}),
				).Return(newBuilderView[model_analysis_pb.TargetActionResult_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_ValueBuilder {
					return setTestMessages(&model_analysis_pb.TargetActionResult_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external", singleChildDirectoryContents(
										"myrepo+",
										newTestDirectory(&testLeaves{
											Files: []*testFileNode{
												{
													Name:       "foo.d",
													Properties: &model_filesystem_pb.FilePropertiesBuilder{},
												},
												{
													Name: "foo.o",
													Properties: (&model_filesystem_pb.FilePropertiesBuilder{}).
														SetContents((&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
															return model_format.Raw{}.NewMarshaler([]byte("File contents go here"))
														})).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(21).SetUtf8Stat(1).Build()).Build()).Build()),
												},
											},
										}),
									),
								),
							),
						),
					), (*model_analysis_pb.TargetActionResult_ValueBuilder).SetOutputRoot)
				}))

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:foo.o").
								SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
									SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
										SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
									SetTargetName("foo").
									SetType(model_starlark_pb.File_Owner_FILE).Build()).Build())
					})),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_INPUT_ROOT)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external",
									singleChildDirectoryContents(
										"myrepo+",
										newTestDirectory(&testLeaves{
											Files: []*testFileNode{{
												Name: "foo.o",
												Properties: (&model_filesystem_pb.FilePropertiesBuilder{}).
													SetContents((&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
														return model_format.Raw{}.NewMarshaler([]byte("File contents go here"))
													})).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(21).SetUtf8Stat(1).Build()).Build()).Build()),
											}},
										}),
									),
								),
							),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_RUNFILES)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{
									Name: "foo.o",
									Properties: (&model_filesystem_pb.FilePropertiesBuilder{}).
										SetContents((&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
											return model_format.Raw{}.NewMarshaler([]byte("File contents go here"))
										})).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(21).SetUtf8Stat(1).Build()).Build()).Build()),
								},
							},
						}),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})

		t.Run("SuccessSimpleDirectory", func(t *testing.T) {
			// Similarly, request an output directory
			// belonging to an action that yields multiple
			// outputs. The resulting file root should only
			// contain the directory that's requested.
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectCaptureExistingObject(e).Times(2)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				bct.expectGetDirectoryAccessParametersObject(t, e)
				e.EXPECT().GetTargetOutputValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
						return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
							SetLabel("@@myrepo+//:generate_dir").
							SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
								SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
							SetPackageRelativePath("mydir")
					}),
				).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
					return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
						SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
							SetActionId([]byte{
								0x50, 0x6f, 0x44, 0xb5, 0x80, 0xf9, 0xc0, 0xcc,
								0x53, 0xd4, 0x08, 0xe0, 0x6a, 0x32, 0xde, 0x87,
							}).Build())
				})))
				e.EXPECT().GetTargetActionResultValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_KeyBuilder {
						return (&model_analysis_pb.TargetActionResult_KeyBuilder{}).
							SetId((&model_analysis_pb.TargetActionIdBuilder{}).
								SetLabel("@@myrepo+//:generate_dir").
								SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
									SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
								SetActionId([]byte{
									0x50, 0x6f, 0x44, 0xb5, 0x80, 0xf9, 0xc0, 0xcc,
									0x53, 0xd4, 0x08, 0xe0, 0x6a, 0x32, 0xde, 0x87,
								}).Build())
					}),
				).Return(newBuilderView[model_analysis_pb.TargetActionResult_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_ValueBuilder {
					return setTestMessages(&model_analysis_pb.TargetActionResult_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external", singleChildDirectoryContents(
										"myrepo+",
										withDirectories(newTestDirectory(&testLeaves{
											Files: []*testFileNode{
												{
													Name:       "unrelated_file",
													Properties: &model_filesystem_pb.FilePropertiesBuilder{},
												},
											},
										}), directoryNode(
											"mydir", newTestDirectory(&testLeaves{
												Files: []*testFileNode{
													{
														Name:       "myfile",
														Properties: &model_filesystem_pb.FilePropertiesBuilder{},
													},
												},
											}),
										)),
									),
								),
							),
						),
					), (*model_analysis_pb.TargetActionResult_ValueBuilder).SetOutputRoot)
				}))

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:mydir").
								SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
									SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
										SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
									SetTargetName("generate_dir").
									SetType(model_starlark_pb.File_Owner_DIRECTORY).Build()).Build())
					})),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_INPUT_ROOT)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external",
									singleChildDirectoryContents(
										"myrepo+",
										singleChildDirectoryContents(
											"mydir",
											newTestDirectory(&testLeaves{
												Files: []*testFileNode{{
													Name:       "myfile",
													Properties: &model_filesystem_pb.FilePropertiesBuilder{},
												}},
											}),
										),
									),
								),
							),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_RUNFILES)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"myrepo+",
						singleChildDirectoryContents(
							"mydir",
							newTestDirectory(&testLeaves{
								Files: []*testFileNode{
									{
										Name:       "myfile",
										Properties: &model_filesystem_pb.FilePropertiesBuilder{},
									},
								},
							}),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})

		t.Run("SymlinkToOtherOutputFile", func(t *testing.T) {
			// If the path corresponds to a symlink pointing
			// to another output file, then the resulting
			// file root should contain both the symlink and
			// the file.
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectCaptureExistingObject(e).Times(2)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				bct.expectGetDirectoryAccessParametersObject(t, e)
				e.EXPECT().GetTargetOutputValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
						return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
							SetLabel("@@myrepo+//:foo").
							SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
								SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
							SetPackageRelativePath("bar")
					}),
				).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
					return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
						SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
							SetActionId([]byte{
								0xbd, 0x2a, 0x68, 0x4f, 0x61, 0xf0, 0xa6, 0xd3,
								0x86, 0xae, 0xf0, 0x7a, 0xb1, 0x05, 0x6c, 0x61,
							}).Build())
				})))
				e.EXPECT().GetTargetActionResultValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_KeyBuilder {
						return (&model_analysis_pb.TargetActionResult_KeyBuilder{}).
							SetId((&model_analysis_pb.TargetActionIdBuilder{}).
								SetLabel("@@myrepo+//:foo").
								SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
									SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
								SetActionId([]byte{
									0xbd, 0x2a, 0x68, 0x4f, 0x61, 0xf0, 0xa6, 0xd3,
									0x86, 0xae, 0xf0, 0x7a, 0xb1, 0x05, 0x6c, 0x61,
								}).Build())
					}),
				).Return(newBuilderView[model_analysis_pb.TargetActionResult_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_ValueBuilder {
					return setTestMessages(&model_analysis_pb.TargetActionResult_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external", singleChildDirectoryContents(
										"myrepo+",
										newTestDirectory(&testLeaves{
											Files: []*testFileNode{{
												Name:       "qux",
												Properties: &model_filesystem_pb.FilePropertiesBuilder{},
											}},
											Symlinks: []*testSymlinkNode{
												{Name: "bar", Target: "baz"},
												{Name: "baz", Target: "qux"},
												{Name: "unrelated", Target: "qux"},
											},
										}),
									),
								),
							),
						),
					), (*model_analysis_pb.TargetActionResult_ValueBuilder).SetOutputRoot)
				}))

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:bar").
								SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
									SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
										SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
									SetTargetName("foo").
									SetType(model_starlark_pb.File_Owner_FILE).Build()).Build())
					})),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_INPUT_ROOT)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external",
									singleChildDirectoryContents(
										"myrepo+",
										newTestDirectory(&testLeaves{
											Files: []*testFileNode{{
												Name:       "qux",
												Properties: &model_filesystem_pb.FilePropertiesBuilder{},
											}},
											Symlinks: []*testSymlinkNode{
												{Name: "bar", Target: "baz"},
												{Name: "baz", Target: "qux"},
											},
										}),
									),
								),
							),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_RUNFILES)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Files: []*testFileNode{{
								Name:       "qux",
								Properties: &model_filesystem_pb.FilePropertiesBuilder{},
							}},
							Symlinks: []*testSymlinkNode{
								{Name: "bar", Target: "baz"},
								{Name: "baz", Target: "qux"},
							},
						}),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})

		t.Run("SymlinkToOtherOutputToInputToOtherInput", func(t *testing.T) {
			// Actions are permitted to yield symlinks that
			// point to files that were part of their input.
			// This means that if the path resolves to a
			// dangling symlink in the TargetActionResult,
			// resolution should continue inside the
			// TargetActionInputRoot.
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectCaptureExistingObject(e).Times(3)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				bct.expectGetDirectoryAccessParametersObject(t, e)
				e.EXPECT().GetTargetOutputValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
						return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
							SetLabel("@@myrepo+//:foo").
							SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
								SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
							SetPackageRelativePath("bar")
					}),
				).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
					return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
						SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
							SetActionId([]byte{
								0xbd, 0x2a, 0x68, 0x4f, 0x61, 0xf0, 0xa6, 0xd3,
								0x86, 0xae, 0xf0, 0x7a, 0xb1, 0x05, 0x6c, 0x61,
							}).Build())
				})))
				e.EXPECT().GetTargetActionResultValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_KeyBuilder {
						return (&model_analysis_pb.TargetActionResult_KeyBuilder{}).
							SetId((&model_analysis_pb.TargetActionIdBuilder{}).
								SetLabel("@@myrepo+//:foo").
								SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
									SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
								SetActionId([]byte{
									0xbd, 0x2a, 0x68, 0x4f, 0x61, 0xf0, 0xa6, 0xd3,
									0x86, 0xae, 0xf0, 0x7a, 0xb1, 0x05, 0x6c, 0x61,
								}).Build())
					}),
				).Return(newBuilderView[model_analysis_pb.TargetActionResult_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_ValueBuilder {
					return setTestMessages(&model_analysis_pb.TargetActionResult_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external", singleChildDirectoryContents(
										"myrepo+",
										newTestDirectory(&testLeaves{
											Symlinks: []*testSymlinkNode{
												{Name: "bar", Target: "baz"},
												{Name: "baz", Target: "qux"},
											},
										}),
									),
								),
							),
						),
					), (*model_analysis_pb.TargetActionResult_ValueBuilder).SetOutputRoot)
				}))
				e.EXPECT().GetTargetActionInputRootValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionInputRoot_KeyBuilder {
						return (&model_analysis_pb.TargetActionInputRoot_KeyBuilder{}).
							SetId((&model_analysis_pb.TargetActionIdBuilder{}).
								SetLabel("@@myrepo+//:foo").
								SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
									SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
								SetActionId([]byte{
									0xbd, 0x2a, 0x68, 0x4f, 0x61, 0xf0, 0xa6, 0xd3,
									0x86, 0xae, 0xf0, 0x7a, 0xb1, 0x05, 0x6c, 0x61,
								}).Build())
					}),
				).Return(testMessageBuilderView[model_analysis_pb.TargetActionInputRoot_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionInputRoot_ValueBuilder {
					return (&model_analysis_pb.TargetActionInputRoot_ValueBuilder{}).
						SetInputRootReference((&model_filesystem_pb.DirectoryReferenceBuilder{}).
							SetReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
								return testDirectoryMarshaler(singleChildDirectoryContents(
									"bazel-out",
									singleChildDirectoryContents(
										"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
										singleChildDirectoryContents(
											"bin",
											singleChildDirectoryContents(
												"external", singleChildDirectoryContents(
													"myrepo+",
													newTestDirectory(&testLeaves{
														Files: []*testFileNode{{
															Name:       "quux",
															Properties: &model_filesystem_pb.FilePropertiesBuilder{},
														}},
														Symlinks: []*testSymlinkNode{
															{Name: "qux", Target: "quux"},
														},
													}),
												),
											),
										),
									),
								))
							})).Build()).
							SetDirectoriesCount(1).
							SetMaximumSymlinkEscapementLevels(0).Build())
				})))

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:bar").
								SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
									SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
										SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
									SetTargetName("foo").
									SetType(model_starlark_pb.File_Owner_FILE).Build()).Build())
					})),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_INPUT_ROOT)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external",
									singleChildDirectoryContents(
										"myrepo+",
										newTestDirectory(&testLeaves{
											Files: []*testFileNode{{
												Name:       "quux",
												Properties: &model_filesystem_pb.FilePropertiesBuilder{},
											}},
											Symlinks: []*testSymlinkNode{
												{Name: "bar", Target: "baz"},
												{Name: "baz", Target: "qux"},
												{Name: "qux", Target: "quux"},
											},
										}),
									),
								),
							),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_RUNFILES)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Files: []*testFileNode{{
								Name:       "quux",
								Properties: &model_filesystem_pb.FilePropertiesBuilder{},
							}},
							Symlinks: []*testSymlinkNode{
								{Name: "bar", Target: "baz"},
								{Name: "baz", Target: "qux"},
								{Name: "qux", Target: "quux"},
							},
						}),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})

		t.Run("SymlinkOutOfDirectory", func(t *testing.T) {
			// Output directories may contain symbolic links
			// that point to locations outside the
			// directory. Any files or directories that are
			// referenced should be part of the resulting
			// file root as well.
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectCaptureExistingObject(e).Times(2)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				bct.expectGetDirectoryAccessParametersObject(t, e)
				e.EXPECT().GetTargetOutputValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
						return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
							SetLabel("@@myrepo+//:foo").
							SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
								SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
							SetPackageRelativePath("dir1")
					}),
				).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
					return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
						SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
							SetActionId([]byte{
								0xe6, 0x95, 0x9c, 0xa9, 0xe5, 0x33, 0x68, 0xff,
								0x95, 0xbd, 0x21, 0x56, 0xdb, 0xcc, 0xfd, 0x9a,
							}).Build())
				})))
				e.EXPECT().GetTargetActionResultValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_KeyBuilder {
						return (&model_analysis_pb.TargetActionResult_KeyBuilder{}).
							SetId((&model_analysis_pb.TargetActionIdBuilder{}).
								SetLabel("@@myrepo+//:foo").
								SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
									SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
								SetActionId([]byte{
									0xe6, 0x95, 0x9c, 0xa9, 0xe5, 0x33, 0x68, 0xff,
									0x95, 0xbd, 0x21, 0x56, 0xdb, 0xcc, 0xfd, 0x9a,
								}).Build())
					}),
				).Return(newBuilderView[model_analysis_pb.TargetActionResult_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetActionResult_ValueBuilder {
					return setTestMessages(&model_analysis_pb.TargetActionResult_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external", singleChildDirectoryContents(
										"myrepo+",
										withDirectories(newTestDirectory(&testLeaves{
											Files: []*testFileNode{
												{Name: "file1", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
												{Name: "file2", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
												{Name: "file3", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
												{Name: "file4", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
											},
										}), directoryNode("dir1", withDirectories(newTestDirectory(&testLeaves{
											Symlinks: []*testSymlinkNode{
												{Name: "dir2", Target: "../dir2"},
												{Name: "file1", Target: "../file1"},
											},
										}), directoryNode("nested", newTestDirectory(&testLeaves{
											Symlinks: []*testSymlinkNode{
												{Name: "file3", Target: "../../file3"},
											},
										})))),
											directoryNode("dir2", newTestDirectory(&testLeaves{
												Symlinks: []*testSymlinkNode{
													{Name: "file2", Target: "../file2"},
													{Name: "self", Target: "."},
												},
											}))),
									),
								),
							),
						),
					), (*model_analysis_pb.TargetActionResult_ValueBuilder).SetOutputRoot)
				}))

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:dir1").
								SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
									SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
										SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
									SetTargetName("foo").
									SetType(model_starlark_pb.File_Owner_DIRECTORY).Build()).Build())
					})),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_INPUT_ROOT)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external", singleChildDirectoryContents(
										"myrepo+",
										withDirectories(newTestDirectory(&testLeaves{
											Files: []*testFileNode{
												{Name: "file1", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
												{Name: "file2", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
												{Name: "file3", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
											},
										}), directoryNode("dir1", withDirectories(newTestDirectory(&testLeaves{
											Symlinks: []*testSymlinkNode{
												{Name: "dir2", Target: "../dir2"},
												{Name: "file1", Target: "../file1"},
											},
										}), directoryNode("nested", newTestDirectory(&testLeaves{
											Symlinks: []*testSymlinkNode{
												{Name: "file3", Target: "../../file3"},
											},
										})))),
											directoryNode("dir2", newTestDirectory(&testLeaves{
												Symlinks: []*testSymlinkNode{
													{Name: "file2", Target: "../file2"},
													{Name: "self", Target: "."},
												},
											}))),
									),
								),
							),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_RUNFILES)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"myrepo+",
						withDirectories(newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{Name: "file1", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
								{Name: "file2", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
								{Name: "file3", Properties: &model_filesystem_pb.FilePropertiesBuilder{}},
							},
						}), directoryNode("dir1", withDirectories(newTestDirectory(&testLeaves{
							Symlinks: []*testSymlinkNode{
								{Name: "dir2", Target: "../dir2"},
								{Name: "file1", Target: "../file1"},
							},
						}), directoryNode("nested", newTestDirectory(&testLeaves{
							Symlinks: []*testSymlinkNode{
								{Name: "file3", Target: "../../file3"},
							},
						})))),
							directoryNode("dir2", newTestDirectory(&testLeaves{
								Symlinks: []*testSymlinkNode{
									{Name: "file2", Target: "../file2"},
									{Name: "self", Target: "."},
								},
							}))),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})
	})

	t.Run("ExpandTemplate", func(t *testing.T) {
		// TODO: Test error cases.

		t.Run("Success", func(t *testing.T) {
			// Simulate the computation of the output of:
			//
			//     output = ctx.actions.declare_file("output")
			//     ctx.actions.expand_template(
			//         template = File("@@myrepo+//:template"),
			//         output = output,
			//         substitutions = {
			//             "{{first_name}}": "Albert",
			//             "{{last_name}}": "Einstein",
			//         },
			//         is_executable = True,
			//     )
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectCaptureExistingObject(e)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				bct.expectGetDirectoryAccessParametersObject(t, e)
				bct.expectGetFileCreationParametersObject(t, e)
				bct.expectGetFileAccessParametersObject(t, e)
				e.EXPECT().GetTargetOutputValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
						return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
							SetLabel("@@myrepo+//:generate").
							SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
								SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
							SetPackageRelativePath("output")
					}),
				).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
					return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
						SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
							SetExpandTemplate((&model_analysis_pb.TargetOutputDefinition_ExpandTemplateBuilder{}).
								SetTemplate((&model_starlark_pb.FileBuilder{}).
									SetLabel("@@myrepo+//:template").Build()).
								SetIsExecutable(true).
								SetSubstitutions(protorecord.BuildRepeatedMessage((&model_analysis_pb.TargetOutputDefinition_ExpandTemplate_SubstitutionBuilder{}).
									SetNeedle([]byte("{{first_name}}")).
									SetReplacement([]byte("Albert")).Build(), (&model_analysis_pb.TargetOutputDefinition_ExpandTemplate_SubstitutionBuilder{}).
									SetNeedle([]byte("{{last_name}}")).
									SetReplacement([]byte("Einstein")).Build())).Build()).Build())
				})))
				e.EXPECT().GetFileRootValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:template").Build())
					}),
				).Return(newBuilderView[model_analysis_pb.FileRoot_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"external",
						singleChildDirectoryContents(
							"myrepo+",
							newTestDirectory(&testLeaves{
								Files: []*testFileNode{
									{
										Name: "template",
										Properties: (&model_filesystem_pb.FilePropertiesBuilder{}).
											SetContents((&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
												return model_format.Raw{}.NewMarshaler([]byte("{{first_name}} {{last_name}}"))
											})).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(28).SetUtf8Stat(1).Build()).Build()).Build()),
									},
								},
							}),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}))
				bct.expectCaptureCreatedObject(e)

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:output").
								SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
									SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
										SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
									SetTargetName("generate").
									SetType(model_starlark_pb.File_Owner_FILE).Build()).Build())
					})),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_INPUT_ROOT)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external",
									singleChildDirectoryContents(
										"myrepo+",
										newTestDirectory(&testLeaves{
											Files: []*testFileNode{
												{
													Name: "output",
													Properties: (&model_filesystem_pb.FilePropertiesBuilder{}).
														SetContents((&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
															return model_format.Raw{}.NewMarshaler([]byte("Albert Einstein"))
														})).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(15).SetUtf8Stat(1).Build()).Build()).Build()).
														SetIsExecutable(true),
												},
											},
										}),
									),
								),
							),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_RUNFILES)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{
									Name: "output",
									Properties: (&model_filesystem_pb.FilePropertiesBuilder{}).
										SetContents((&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference(attachObject(patcher, newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
											return model_format.Raw{}.NewMarshaler([]byte("Albert Einstein"))
										})).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(15).SetUtf8Stat(1).Build()).Build()).Build()).
										SetIsExecutable(true),
								},
							},
						}),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})
	})

	t.Run("StaticPackageDirectory", func(t *testing.T) {
		// TODO: Test error cases.

		t.Run("Success", func(t *testing.T) {
			// Simulate the computation of the output of:
			//
			//     output = ctx.actions.declare_symlink("passwd")
			//     ctx.actions.symlink(
			//         output = output,
			//         target_path = "/etc/passwd",
			//     )
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectCaptureExistingObject(e)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				e.EXPECT().GetTargetOutputValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
						return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
							SetLabel("@@myrepo+//:create_symlink").
							SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
								SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
							SetPackageRelativePath("passwd")
					}),
				).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
					return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
						SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
							SetStaticPackageDirectory(setTestMessages(&list_pb.ListBuilder[model_filesystem_pb.DirectoryEntryView]{}, newTestDirectory(&testLeaves{
								Symlinks: []*testSymlinkNode{
									{
										Name:   "passwd",
										Target: "/etc/passwd",
									},
								},
							}), (*list_pb.ListBuilder[model_filesystem_pb.DirectoryEntryView]).SetElements).Build()).Build())
				})))

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:passwd").
								SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
									SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
										SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
									SetTargetName("create_symlink").
									SetType(model_starlark_pb.File_Owner_FILE).Build()).Build())
					})),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_INPUT_ROOT)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"bazel-out",
						singleChildDirectoryContents(
							"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
							singleChildDirectoryContents(
								"bin",
								singleChildDirectoryContents(
									"external",
									singleChildDirectoryContents(
										"myrepo+",
										newTestDirectory(&testLeaves{
											Symlinks: []*testSymlinkNode{
												{
													Name:   "passwd",
													Target: "/etc/passwd",
												},
											},
										}),
									),
								),
							),
						),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				fileRoot := run(t, model_analysis_pb.DirectoryLayout_RUNFILES)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Symlinks: []*testSymlinkNode{
								{
									Name:   "passwd",
									Target: "/etc/passwd",
								},
							},
						}),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})
	})

	t.Run("Symlink", func(t *testing.T) {
		// TODO: Test error cases.

		t.Run("FileWhileDirectoryWasExpected", func(t *testing.T) {
			// If ctx.actions.symlink() is provided an
			// output of type directory, then the target
			// should resolve to a directory as well.
			e := NewMockFileRootEnvironmentForTesting(ctrl)
			bct.expectCaptureExistingObject(e)
			bct.expectGetDirectoryCreationParametersObject(t, e)
			bct.expectGetDirectoryAccessParametersObject(t, e)
			e.EXPECT().GetTargetOutputValue(
				eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
					return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
						SetLabel("@@myrepo+//:create_symlink").
						SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
							SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
						SetPackageRelativePath("b")
				}),
			).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
				return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
					SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
						SetSymlink((&model_analysis_pb.TargetOutputDefinition_SymlinkBuilder{}).
							SetTarget((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:a").Build()).Build()).Build())
			})))
			e.EXPECT().GetFileRootValue(
				eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
					return (&model_analysis_pb.FileRoot_KeyBuilder{}).
						SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT).
						SetFile((&model_starlark_pb.FileBuilder{}).
							SetLabel("@@myrepo+//:a").Build())
				}),
			).Return(newBuilderView[model_analysis_pb.FileRoot_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
				return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
					"external",
					singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{
									Name:       "a",
									Properties: &model_filesystem_pb.FilePropertiesBuilder{},
								},
							},
						}),
					),
				), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
			}))

			_, err := bct.computer.ComputeFileRootValue(
				ctx,
				testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
					return (&model_analysis_pb.FileRoot_KeyBuilder{}).
						SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT).
						SetFile((&model_starlark_pb.FileBuilder{}).
							SetLabel("@@myrepo+//:b").
							SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
								SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
									SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
								SetTargetName("create_symlink").
								SetType(model_starlark_pb.File_Owner_DIRECTORY).Build()).Build())
				})),
				e,
			)
			require.EqualError(t, err, "path \"external/myrepo+/a\" resolves to a file, while a directory was expected")
		})

		t.Run("DirectoryWhileFileWasExpected", func(t *testing.T) {
			// If ctx.actions.symlink() is provided an
			// output of type file, then the target should
			// resolve to a file as well.
			e := NewMockFileRootEnvironmentForTesting(ctrl)
			bct.expectCaptureExistingObject(e)
			bct.expectGetDirectoryCreationParametersObject(t, e)
			bct.expectGetDirectoryAccessParametersObject(t, e)
			e.EXPECT().GetTargetOutputValue(
				eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
					return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
						SetLabel("@@myrepo+//:create_symlink").
						SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
							SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
						SetPackageRelativePath("b")
				}),
			).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
				return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
					SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
						SetSymlink((&model_analysis_pb.TargetOutputDefinition_SymlinkBuilder{}).
							SetTarget((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:a").Build()).Build()).Build())
			})))
			e.EXPECT().GetFileRootValue(
				eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
					return (&model_analysis_pb.FileRoot_KeyBuilder{}).
						SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT).
						SetFile((&model_starlark_pb.FileBuilder{}).
							SetLabel("@@myrepo+//:a").Build())
				}),
			).Return(newBuilderView[model_analysis_pb.FileRoot_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
				return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
					"external",
					singleChildDirectoryContents(
						"myrepo+",
						singleChildDirectoryContents(
							"a",
							newTestDirectory(emptyLeaves),
						),
					),
				), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
			}))

			_, err := bct.computer.ComputeFileRootValue(
				ctx,
				testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
					return (&model_analysis_pb.FileRoot_KeyBuilder{}).
						SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT).
						SetFile((&model_starlark_pb.FileBuilder{}).
							SetLabel("@@myrepo+//:b").
							SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
								SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
									SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
								SetTargetName("create_symlink").
								SetType(model_starlark_pb.File_Owner_FILE).Build()).Build())
				})),
				e,
			)
			require.EqualError(t, err, "path \"external/myrepo+/a\" resolves to a directory, while a file was expected")
		})

		t.Run("FileMissingIsExecutable", func(t *testing.T) {
			// If ctx.actions.symlink() is called with
			// is_executable=True, then the target should
			// resolve to a file that is executable as well.
			e := NewMockFileRootEnvironmentForTesting(ctrl)
			bct.expectCaptureExistingObject(e)
			bct.expectGetDirectoryCreationParametersObject(t, e)
			bct.expectGetDirectoryAccessParametersObject(t, e)
			e.EXPECT().GetTargetOutputValue(
				eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
					return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
						SetLabel("@@myrepo+//:create_symlink").
						SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
							SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
						SetPackageRelativePath("b")
				}),
			).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
				return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
					SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
						SetSymlink((&model_analysis_pb.TargetOutputDefinition_SymlinkBuilder{}).
							SetTarget((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:a").Build()).
							SetIsExecutable(true).Build()).Build())
			})))
			e.EXPECT().GetFileRootValue(
				eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
					return (&model_analysis_pb.FileRoot_KeyBuilder{}).
						SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT).
						SetFile((&model_starlark_pb.FileBuilder{}).
							SetLabel("@@myrepo+//:a").Build())
				}),
			).Return(newBuilderView[model_analysis_pb.FileRoot_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
				return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
					"external",
					singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{
									Name:       "a",
									Properties: &model_filesystem_pb.FilePropertiesBuilder{},
								},
							},
						}),
					),
				), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
			}))

			_, err := bct.computer.ComputeFileRootValue(
				ctx,
				testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
					return (&model_analysis_pb.FileRoot_KeyBuilder{}).
						SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT).
						SetFile((&model_starlark_pb.FileBuilder{}).
							SetLabel("@@myrepo+//:b").
							SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
								SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
									SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
								SetTargetName("create_symlink").
								SetType(model_starlark_pb.File_Owner_FILE).Build()).Build())
				})),
				e,
			)
			require.EqualError(t, err, "file at path \"external/myrepo+/a\" is not executable, even though it should be")
		})

		t.Run("Success", func(t *testing.T) {
			// Simulate the computation of the output of:
			//
			//     output = ctx.actions.declare_file("b")
			//     ctx.actions.symlink(
			//         output = output,
			//         target_file = File("@@myrepo+//:a"),
			//     )
			run := func(t *testing.T, directoryLayout model_analysis_pb.DirectoryLayout, target []*model_filesystem_pb.DirectoryEntryBuilder) model_analysis.PatchedFileRootValue[model_core.CreatedObjectTree] {
				e := NewMockFileRootEnvironmentForTesting(ctrl)
				bct.expectCaptureExistingObject(e)
				bct.expectGetDirectoryCreationParametersObject(t, e)
				bct.expectGetDirectoryAccessParametersObject(t, e)
				e.EXPECT().GetTargetOutputValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_KeyBuilder {
						return (&model_analysis_pb.TargetOutput_KeyBuilder{}).
							SetLabel("@@myrepo+//:create_symlink").
							SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
								SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
							SetPackageRelativePath("b")
					}),
				).Return(testMessageBuilderView[model_analysis_pb.TargetOutput_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetOutput_ValueBuilder {
					return (&model_analysis_pb.TargetOutput_ValueBuilder{}).
						SetDefinition((&model_analysis_pb.TargetOutputDefinitionBuilder{}).
							SetSymlink((&model_analysis_pb.TargetOutputDefinition_SymlinkBuilder{}).
								SetTarget((&model_starlark_pb.FileBuilder{}).
									SetLabel("@@myrepo+//:a").Build()).Build()).Build())
				})))
				e.EXPECT().GetFileRootValue(
					eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:a").Build())
					}),
				).Return(newBuilderView[model_analysis_pb.FileRoot_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, target, (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}))

				fileRoot, err := bct.computer.ComputeFileRootValue(
					ctx,
					testMessageBuilderView[model_analysis_pb.FileRoot_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_KeyBuilder {
						return (&model_analysis_pb.FileRoot_KeyBuilder{}).
							SetDirectoryLayout(directoryLayout).
							SetFile((&model_starlark_pb.FileBuilder{}).
								SetLabel("@@myrepo+//:b").
								SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
									SetVariant((&model_starlark_pb.TargetVariantBuilder{}).
										SetConfigurationReference(attachObject(patcher, exampleConfiguration).Build()).Build()).
									SetTargetName("create_symlink").
									SetType(model_starlark_pb.File_Owner_FILE).Build()).Build())
					})),
					e,
				)
				require.NoError(t, err)
				return fileRoot
			}

			t.Run("InputRoot", func(t *testing.T) {
				fileRoot := run(
					t,
					model_analysis_pb.DirectoryLayout_INPUT_ROOT,
					singleChildDirectoryContents(
						"external",
						singleChildDirectoryContents(
							"myrepo+",
							newTestDirectory(&testLeaves{
								Files: []*testFileNode{
									{
										Name:       "a",
										Properties: &model_filesystem_pb.FilePropertiesBuilder{},
									},
								},
							}),
						),
					),
				)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, withDirectories(newTestDirectory(emptyLeaves), directoryNode("bazel-out", singleChildDirectoryContents(
						"AZ4HjDaf0GZ-XxPIc1hGpf_ruGahowwVpWCIchZS_XRKAAAAAAAAAA.",
						singleChildDirectoryContents(
							"bin",
							singleChildDirectoryContents(
								"external",
								singleChildDirectoryContents(
									"myrepo+",
									newTestDirectory(&testLeaves{
										Symlinks: []*testSymlinkNode{
											{
												Name:   "b",
												Target: "../../../../../external/myrepo+/a",
											},
										},
									}),
								),
							),
						),
					)),
						directoryNode("external", singleChildDirectoryContents(
							"myrepo+",
							newTestDirectory(&testLeaves{
								Files: []*testFileNode{
									{
										Name:       "a",
										Properties: &model_filesystem_pb.FilePropertiesBuilder{},
									},
								},
							}),
						))), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})

			t.Run("Runfiles", func(t *testing.T) {
				fileRoot := run(
					t,
					model_analysis_pb.DirectoryLayout_RUNFILES,
					singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{
									Name:       "a",
									Properties: &model_filesystem_pb.FilePropertiesBuilder{},
								},
							},
						}),
					),
				)
				requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.FileRoot_ValueBuilder {
					return setTestMessages(&model_analysis_pb.FileRoot_ValueBuilder{}, singleChildDirectoryContents(
						"myrepo+",
						newTestDirectory(&testLeaves{
							Files: []*testFileNode{
								{
									Name:       "a",
									Properties: &model_filesystem_pb.FilePropertiesBuilder{},
								},
							},
							Symlinks: []*testSymlinkNode{
								{
									Name:   "b",
									Target: "a",
								},
							},
						}),
					), (*model_analysis_pb.FileRoot_ValueBuilder).SetRootDirectory)
				}, fileRoot)
				fileRoot.Discard()
			})
		})
	})
}
