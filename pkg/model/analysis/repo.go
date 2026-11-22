package analysis

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"bonanza.build/pkg/diff"
	"bonanza.build/pkg/dotbazel"
	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	model_command "bonanza.build/pkg/model/command"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_encoding "bonanza.build/pkg/model/encoding"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_fetch_pb "bonanza.build/pkg/proto/model/fetch"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/search"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"

	"github.com/bluekeyes/go-gitdiff/gitdiff"
	"github.com/buildbarn/bb-remote-execution/pkg/filesystem/pool"
	"github.com/buildbarn/bb-storage/pkg/filesystem"
	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/kballard/go-shellquote"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
)

type jsonOrderedMapEntry[T any] struct {
	key   string
	value T
}

// jsonOrderedMap can be used instead of map[string]T to unmarshal JSON
// objects where the original order of fields is preserved.
//
// This is necessary to unmarshal patches declared in source.json files
// that are served by Bazel Central Registry (BCR), as those need to be
// applied in the same order as they are listed in the JSON object.
//
// More details: https://github.com/bazelbuild/bazel/issues/25369
type jsonOrderedMap[T any] []jsonOrderedMapEntry[T]

func (m *jsonOrderedMap[T]) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	t, err := decoder.Token()
	if err != nil {
		return err
	}
	if t != json.Delim('{') {
		return errors.New("expected start of ordered map")
	}
	for {
		keyToken, err := decoder.Token()
		if err != nil {
			return err
		}
		if keyToken == json.Delim('}') {
			return nil
		}
		key, ok := keyToken.(string)
		if !ok {
			return fmt.Errorf("unexpected token %s", keyToken)
		}

		var value T
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		*m = append(*m, jsonOrderedMapEntry[T]{
			key:   key,
			value: value,
		})
	}
}

// sourceJSON corresponds to the format of source.json files that are
// served by Bazel Central Registry (BCR).
type sourceJSON struct {
	Integrity   string                 `json:"integrity"`
	Overlay     jsonOrderedMap[string] `json:"overlay"`
	PatchStrip  int                    `json:"patch_strip"`
	Patches     jsonOrderedMap[string] `json:"patches"`
	StripPrefix string                 `json:"strip_prefix"`
	URL         string                 `json:"url"`
}

type changeTrackingDirectory[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	// If set, the directory has not been accessed, and its contents
	// are still identical to the original version. If not set, the
	// directory has been accessed and potentially modified,
	// requiring it to be recomputed and uploaded once again.
	unmodifiedDirectory unmodifiedDirectory[TReference]

	directories map[path.Component]*changeTrackingDirectory[TReference, TMetadata]
	files       map[path.Component]*changeTrackingFile[TReference, TMetadata]
	symlinks    map[path.Component]path.Parser
}

func (d *changeTrackingDirectory[TReference, TMetadata]) maximumSymlinkEscapementLevelsAtMost(maximumEscapementLevels uint32) bool {
	return d.unmodifiedDirectory.maximumSymlinkEscapementLevelsAtMost(maximumEscapementLevels)
}

// repoRuleStableInputRootPathUUID is a randomly generated UUID that is
// sent to workers for all actions that belong to repository rules and
// module extensions. This causes the working directory path of these
// actions to be stable.
const repoRuleStableInputRootPathUUID = "c6add83b-eeae-4755-9dde-68ad80fed342"

func (d *changeTrackingDirectory[TReference, TMetadata]) setContents(contents model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], options *changeTrackingDirectoryLoadOptions[TReference]) error {
	d.files = map[path.Component]*changeTrackingFile[TReference, TMetadata]{}
	d.symlinks = map[path.Component]path.Parser{}
	d.directories = map[path.Component]*changeTrackingDirectory[TReference, TMetadata]{}
	return forEachDirectoryNode(
		options.context,
		options.directoryEntriesReader,
		contents,
		func(name path.Component, node model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference], directoryIndex int) error {
			switch node.Message.WhichKind() {
			case model_filesystem_pb.DirectoryLeaf_Node_Directory_case:
				d.setDirectorySimple(name, &changeTrackingDirectory[TReference, TMetadata]{
					unmodifiedDirectory: newUnmodifiedDirectoryFromChild(contents, directoryIndex),
				})
			case model_filesystem_pb.DirectoryLeaf_Node_File_case:
				f, err := newChangeTrackingFileFromFileProperties[TReference, TMetadata](model_core.Nested(node, node.Message.GetFile()))
				if err != nil {
					return fmt.Errorf("file %#v: %w", name.String(), err)
				}
				d.files[name] = f
			case model_filesystem_pb.DirectoryLeaf_Node_Symlink_case:
				d.symlinks[name] = path.UNIXFormat.NewParser(node.Message.GetSymlink().GetTarget())
			default:
				return fmt.Errorf("node %#v has an unknown type", name.String())
			}
			return nil
		},
	)
}

// forEachDirectoryNode invokes a callback for each file, symbolic link
// and subdirectory contained in a directory. For subdirectories, the
// index of the subdirectory is provided, which may be used to obtain
// its contents.
func forEachDirectoryNode[TReference any](
	ctx context.Context,
	directoryEntriesReader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]],
	contents model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference],
	callback func(name path.Component, node model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference], directoryIndex int) error,
) error {
	var errIter error
	directoryIndex := 0
	for node := range model_filesystem.DirectoryAllNodes(ctx, directoryEntriesReader, contents, &errIter) {
		name, ok := path.NewComponent(node.Message.GetName())
		if !ok {
			return fmt.Errorf("node %#v has an invalid name", node.Message.GetName())
		}
		currentDirectoryIndex := -1
		if node.Message.GetDirectory().IsSet() {
			currentDirectoryIndex = directoryIndex
			directoryIndex++
		}
		if err := callback(name, node, currentDirectoryIndex); err != nil {
			return err
		}
	}
	return errIter
}

// mergeDirectoryMessage recursively merges the contents of a given
// directory message into an already existing changeTrackingDirectory.
// Files and symbolic links that exist in both directories must be
// identical. Any conflicts will cause merging to fail.
func (d *changeTrackingDirectory[TReference, TMetadata]) mergeDirectoryMessage(directoryMessage unmodifiedDirectory[TReference], options *changeTrackingDirectoryLoadOptions[TReference]) error {
	return d.mergeDirectoryMessageAtPath(nil, directoryMessage, options)
}

func (d *changeTrackingDirectory[TReference, TMetadata]) mergeDirectoryMessageAtPath(dPath *path.Trace, directoryMessage unmodifiedDirectory[TReference], options *changeTrackingDirectoryLoadOptions[TReference]) error {
	// There is no need to perform any merging if both directories
	// are backed by the same message.
	if !d.unmodifiedDirectory.IsSet() || !d.unmodifiedDirectory.isEqualTo(&directoryMessage) {
		directoryContents, err := directoryMessage.load(options.context, options.directoryEntriesReader)
		if err != nil {
			return err
		}
		if err := d.mergeContentsAtPath(dPath, directoryContents, options); err != nil {
			return err
		}
	}
	return nil
}

func (d *changeTrackingDirectory[TReference, TMetadata]) mergeContentsAtPath(dPath *path.Trace, contents model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], options *changeTrackingDirectoryLoadOptions[TReference]) error {
	if err := d.maybeLoadContents(options); err != nil {
		return err
	}

	return forEachDirectoryNode(
		options.context,
		options.directoryEntriesReader,
		contents,
		func(name path.Component, node model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference], directoryIndex int) error {
			childPath := dPath.Append(name)
			switch node.Message.WhichKind() {
			case model_filesystem_pb.DirectoryLeaf_Node_Directory_case:
				newDirectory := newUnmodifiedDirectoryFromChild(contents, directoryIndex)
				if _, ok := d.files[name]; ok {
					return fmt.Errorf("directory %#v conflicts with an existing file", childPath.GetUNIXString())
				} else if _, ok := d.symlinks[name]; ok {
					return fmt.Errorf("directory %#v conflicts with an existing symbolic link", childPath.GetUNIXString())
				} else if child, ok := d.directories[name]; ok {
					// Recurse into the already existing
					// directory to merge their contents.
					return child.mergeDirectoryMessageAtPath(childPath, newDirectory, options)
				}
				d.setDirectorySimple(name, &changeTrackingDirectory[TReference, TMetadata]{
					unmodifiedDirectory: newDirectory,
				})
				return nil
			case model_filesystem_pb.DirectoryLeaf_Node_File_case:
				f, err := newChangeTrackingFileFromFileProperties[TReference, TMetadata](model_core.Nested(node, node.Message.GetFile()))
				if err != nil {
					return fmt.Errorf("file %#v: %w", childPath.GetUNIXString(), err)
				}
				return d.mergeFile(dPath, name, f)
			case model_filesystem_pb.DirectoryLeaf_Node_Symlink_case:
				return d.mergeSymlink(dPath, name, path.UNIXFormat.NewParser(node.Message.GetSymlink().GetTarget()))
			default:
				return fmt.Errorf("node %#v has an unknown type", childPath.GetUNIXString())
			}
		},
	)
}

// mergeDirectory recursively merges the contents of a given
// changeTrackingDirectory into an already existing one. Files and
// symbolic links that exist in both directories must be identical. Any
// conflicts will cause merging to fail.
func (d *changeTrackingDirectory[TReference, TMetadata]) mergeDirectory(other *changeTrackingDirectory[TReference, TMetadata], options *changeTrackingDirectoryLoadOptions[TReference]) error {
	return d.mergeDirectoryAtPath(nil, other, options)
}

func (d *changeTrackingDirectory[TReference, TMetadata]) mergeDirectoryAtPath(dPath *path.Trace, other *changeTrackingDirectory[TReference, TMetadata], options *changeTrackingDirectoryLoadOptions[TReference]) error {
	if other.unmodifiedDirectory.IsSet() {
		return d.mergeDirectoryMessageAtPath(dPath, other.unmodifiedDirectory, options)
	}

	if err := d.maybeLoadContents(options); err != nil {
		return err
	}
	if err := other.maybeLoadContents(options); err != nil {
		return err
	}

	for name, f := range other.files {
		if err := d.mergeFile(dPath, name, f); err != nil {
			return err
		}
	}
	for name, target := range other.symlinks {
		if err := d.mergeSymlink(dPath, name, target); err != nil {
			return err
		}
	}
	for name, otherChild := range other.directories {
		childPath := dPath.Append(name)
		if _, ok := d.files[name]; ok {
			return fmt.Errorf("directory %#v conflicts with an existing file", childPath.GetUNIXString())
		} else if _, ok := d.symlinks[name]; ok {
			return fmt.Errorf("directory %#v conflicts with an existing symbolic link", childPath.GetUNIXString())
		} else if child, ok := d.directories[name]; ok {
			// Recurse into the already existing directory
			// to merge their contents.
			if err := child.mergeDirectoryAtPath(childPath, otherChild, options); err != nil {
				return err
			}
		} else {
			d.setDirectorySimple(name, otherChild)
		}
	}
	return nil
}

// mergeFile adds a file to a directory whose contents have already
// been loaded. If a file with the same name already exists, it must be
// identical.
func (d *changeTrackingDirectory[TReference, TMetadata]) mergeFile(dPath *path.Trace, name path.Component, f *changeTrackingFile[TReference, TMetadata]) error {
	if existingFile, ok := d.files[name]; ok {
		if !existingFile.isEqualTo(f) {
			return fmt.Errorf("file %#v conflicts with an existing file with different contents", dPath.Append(name).GetUNIXString())
		}
	} else if _, ok := d.symlinks[name]; ok {
		return fmt.Errorf("file %#v conflicts with an existing symbolic link", dPath.Append(name).GetUNIXString())
	} else if _, ok := d.directories[name]; ok {
		return fmt.Errorf("file %#v conflicts with an existing directory", dPath.Append(name).GetUNIXString())
	} else {
		d.setFileSimple(name, f)
	}
	return nil
}

// mergeSymlink adds a symbolic link to a directory whose contents have
// already been loaded. If a symbolic link with the same name already
// exists, it must have the same target.
func (d *changeTrackingDirectory[TReference, TMetadata]) mergeSymlink(dPath *path.Trace, name path.Component, target path.Parser) error {
	if _, ok := d.files[name]; ok {
		return fmt.Errorf("symbolic link %#v conflicts with an existing file", dPath.Append(name).GetUNIXString())
	} else if existingTarget, ok := d.symlinks[name]; ok {
		equal, err := symlinkTargetsEqual(existingTarget, target)
		if err != nil {
			return fmt.Errorf("symbolic link %#v: %w", dPath.Append(name).GetUNIXString(), err)
		}
		if !equal {
			return fmt.Errorf("symbolic link %#v conflicts with an existing symbolic link with a different target", dPath.Append(name).GetUNIXString())
		}
	} else if _, ok := d.directories[name]; ok {
		return fmt.Errorf("symbolic link %#v conflicts with an existing directory", dPath.Append(name).GetUNIXString())
	} else {
		d.setSymlinkSimple(name, target)
	}
	return nil
}

// getSymlinkTargetString converts the target of a symbolic link to a
// normalized string, so that targets can be compared.
func getSymlinkTargetString(target path.Parser) (string, error) {
	targetPath, scopeWalker := path.EmptyBuilder.Join(path.VoidScopeWalker)
	if err := path.Resolve(target, scopeWalker); err != nil {
		return "", fmt.Errorf("invalid target: %w", err)
	}
	return targetPath.GetUNIXString(), nil
}

// symlinkTargetsEqual returns whether the targets of two symbolic
// links are equal.
func symlinkTargetsEqual(target1, target2 path.Parser) (bool, error) {
	target1String, err := getSymlinkTargetString(target1)
	if err != nil {
		return false, err
	}
	target2String, err := getSymlinkTargetString(target2)
	if err != nil {
		return false, err
	}
	return target1String == target2String, nil
}

func (d *changeTrackingDirectory[TReference, TMetadata]) setDirectorySimple(name path.Component, child *changeTrackingDirectory[TReference, TMetadata]) {
	if d.directories == nil {
		d.directories = map[path.Component]*changeTrackingDirectory[TReference, TMetadata]{}
	}
	d.directories[name] = child
}

func (d *changeTrackingDirectory[TReference, TMetadata]) setDirectory(loadOptions *changeTrackingDirectoryLoadOptions[TReference], name path.Component, f *changeTrackingDirectory[TReference, TMetadata]) error {
	if err := d.maybeLoadContents(loadOptions); err != nil {
		return err
	}

	d.setDirectorySimple(name, f)
	delete(d.files, name)
	delete(d.symlinks, name)
	return nil
}

func (d *changeTrackingDirectory[TReference, TMetadata]) getOrCreateDirectory(name path.Component) (*changeTrackingDirectory[TReference, TMetadata], error) {
	dChild, ok := d.directories[name]
	if !ok {
		if _, ok := d.files[name]; ok {
			return nil, errors.New("a file with this name already exists")
		}
		if _, ok := d.symlinks[name]; ok {
			return nil, errors.New("a symbolic link with this name already exists")
		}
		dChild = &changeTrackingDirectory[TReference, TMetadata]{}
		d.setDirectorySimple(name, dChild)
	}
	return dChild, nil
}

func (d *changeTrackingDirectory[TReference, TMetadata]) setFileSimple(name path.Component, f *changeTrackingFile[TReference, TMetadata]) {
	if d.files == nil {
		d.files = map[path.Component]*changeTrackingFile[TReference, TMetadata]{}
	}
	d.files[name] = f
}

func (d *changeTrackingDirectory[TReference, TMetadata]) setFile(loadOptions *changeTrackingDirectoryLoadOptions[TReference], name path.Component, f *changeTrackingFile[TReference, TMetadata]) error {
	if err := d.maybeLoadContents(loadOptions); err != nil {
		return err
	}

	d.setFileSimple(name, f)
	delete(d.directories, name)
	delete(d.symlinks, name)
	return nil
}

func (d *changeTrackingDirectory[TReference, TMetadata]) setSymlinkSimple(name path.Component, target path.Parser) {
	if d.symlinks == nil {
		d.symlinks = map[path.Component]path.Parser{}
	}
	d.symlinks[name] = target
}

func (d *changeTrackingDirectory[TReference, TMetadata]) setSymlink(loadOptions *changeTrackingDirectoryLoadOptions[TReference], name path.Component, target path.Parser) error {
	if err := d.maybeLoadContents(loadOptions); err != nil {
		return err
	}

	d.setSymlinkSimple(name, target)
	delete(d.directories, name)
	delete(d.files, name)
	return nil
}

// overlayDirectory recursively copies the contents of a given
// changeTrackingDirectory into an already existing one. Unlike
// mergeDirectory(), files, symbolic links and directories that already
// exist are replaced, except if both sides are directories, in which
// case their contents are overlaid recursively. This matches the
// behavior of extracting an archive into an existing directory.
func (d *changeTrackingDirectory[TReference, TMetadata]) overlayDirectory(other *changeTrackingDirectory[TReference, TMetadata], options *changeTrackingDirectoryLoadOptions[TReference]) error {
	if err := d.maybeLoadContents(options); err != nil {
		return err
	}
	if err := other.maybeLoadContents(options); err != nil {
		return err
	}
	for name, f := range other.files {
		if err := d.setFile(options, name, f); err != nil {
			return err
		}
	}
	for name, target := range other.symlinks {
		if err := d.setSymlink(options, name, target); err != nil {
			return err
		}
	}
	for name, otherChild := range other.directories {
		if child, ok := d.directories[name]; ok {
			if err := child.overlayDirectory(otherChild, options); err != nil {
				return err
			}
		} else if err := d.setDirectory(options, name, otherChild); err != nil {
			return err
		}
	}
	return nil
}

// newChangeTrackingDirectoryFromArchive converts the in-memory
// representation of an extracted archive to a changeTrackingDirectory,
// so that it can be placed in the input root of a module extension or
// repository rule.
func newChangeTrackingDirectoryFromArchive[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](ad *archiveDirectory[TReference]) *changeTrackingDirectory[TReference, TMetadata] {
	d := &changeTrackingDirectory[TReference, TMetadata]{}
	for name, child := range ad.directories {
		d.setDirectorySimple(name, newChangeTrackingDirectoryFromArchive[TReference, TMetadata](child))
	}
	for name, f := range ad.files {
		d.setFileSimple(name, &changeTrackingFile[TReference, TMetadata]{
			isExecutable: f.isExecutable,
			contents: unmodifiedFileContents[TReference, TMetadata]{
				contents: f.contents,
			},
		})
	}
	for name, target := range ad.symlinks {
		d.setSymlinkSimple(name, target)
	}
	return d
}

type changeTrackingDirectoryLoadOptions[TReference any] struct {
	context                context.Context
	directoryEntriesReader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]]
}

func (d *changeTrackingDirectory[TReference, TMetadata]) maybeLoadContents(options *changeTrackingDirectoryLoadOptions[TReference]) error {
	if directory := d.unmodifiedDirectory; directory.IsSet() {
		// Directory has not been accessed before. Load it from
		// storage and ingest its contents.
		contents, err := directory.load(options.context, options.directoryEntriesReader)
		if err != nil {
			return err
		}
		d.unmodifiedDirectory.Clear()
		if err := d.setContents(contents, options); err != nil {
			return err
		}
	}
	return nil
}

type changeTrackingFile[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	isExecutable bool
	contents     changeTrackingFileContents[TReference, TMetadata]
}

func newChangeTrackingFileFromFileProperties[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](m model_core.Message[model_filesystem_pb.FilePropertiesView, TReference]) (*changeTrackingFile[TReference, TMetadata], error) {
	if !m.Message.IsSet() {
		return nil, errors.New("file has no properties")
	}
	return &changeTrackingFile[TReference, TMetadata]{
		isExecutable: m.Message.GetIsExecutable(),
		contents: unmodifiedFileContents[TReference, TMetadata]{
			contents: model_core.Nested(m, m.Message.GetContents()),
		},
	}, nil
}

// isEqualTo returns whether two files are identical, meaning that
// they can be merged into the same directory without conflicting.
//
// Files whose contents are stored in storage are compared by their
// contents' references. Files whose contents were modified locally
// (e.g., by applying patches) are only considered equal to themselves,
// as comparing them would require reading their contents.
func (f *changeTrackingFile[TReference, TMetadata]) isEqualTo(other *changeTrackingFile[TReference, TMetadata]) bool {
	if f == other {
		return true
	}
	if f.isExecutable != other.isExecutable {
		return false
	}
	switch contents := f.contents.(type) {
	case unmodifiedFileContents[TReference, TMetadata]:
		otherContents, ok := other.contents.(unmodifiedFileContents[TReference, TMetadata])
		if !ok {
			return false
		}
		if !contents.contents.Message.IsSet() || !otherContents.contents.Message.IsSet() {
			// Empty files don't have any contents.
			return !contents.contents.Message.IsSet() && !otherContents.contents.Message.IsSet()
		}
		return model_core.ViewsEqual(contents.contents, otherContents.contents)
	default:
		return false
	}
}

type changeTrackingFileContents[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] interface {
	createFileMerkleTree(ctx context.Context, options *capturableChangeTrackingDirectoryOptions[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TMetadata], error)
	openRead(ctx context.Context, fileReader *model_filesystem.FileReader[TReference], patchedFiles io.ReaderAt) (io.Reader, error)
	openReadAt(ctx context.Context, fileReader *model_filesystem.FileReader[TReference], patchedFiles io.ReaderAt) (io.ReaderAt, uint64, error)
}

type unmodifiedFileContents[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	contents model_core.Message[model_filesystem_pb.FileContentsView, TReference]
}

func (fc unmodifiedFileContents[TReference, TMetadata]) createFileMerkleTree(ctx context.Context, options *capturableChangeTrackingDirectoryOptions[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TMetadata], error) {
	return model_core.Patch(options.objectCapturer, fc.contents), nil
}

func (fc unmodifiedFileContents[TReference, TMetadata]) openRead(ctx context.Context, fileReader *model_filesystem.FileReader[TReference], patchedFiles io.ReaderAt) (io.Reader, error) {
	entry, err := model_filesystem.NewFileContentsEntry(fc.contents)
	if err != nil {
		return nil, err
	}
	return fileReader.FileOpenRead(ctx, entry, 0), nil
}

func (fc unmodifiedFileContents[TReference, TMetadata]) openReadAt(ctx context.Context, fileReader *model_filesystem.FileReader[TReference], patchedFiles io.ReaderAt) (io.ReaderAt, uint64, error) {
	entry, err := model_filesystem.NewFileContentsEntry(fc.contents)
	if err != nil {
		return nil, 0, err
	}
	return fileReader.FileOpenReadAt(ctx, entry), entry.GetEndBytes(), nil
}

type patchedFileContents[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	offsetBytes int64
	sizeBytes   int64
}

func (fc patchedFileContents[TReference, TMetadata]) createFileMerkleTree(ctx context.Context, options *capturableChangeTrackingDirectoryOptions[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TMetadata], error) {
	contents, err := model_filesystem.CreateFileMerkleTree(
		ctx,
		options.fileCreationParameters,
		options.fileCreationParameters.NewChunkingReader(io.NewSectionReader(options.patchedFiles, fc.offsetBytes, fc.sizeBytes)),
		options.fileMerkleTreeCapturer,
	)
	return contents, err
}

func (fc patchedFileContents[TReference, TMetadata]) openRead(ctx context.Context, fileReader *model_filesystem.FileReader[TReference], patchedFiles io.ReaderAt) (io.Reader, error) {
	return io.NewSectionReader(patchedFiles, fc.offsetBytes, fc.sizeBytes), nil
}

func (fc patchedFileContents[TReference, TMetadata]) openReadAt(ctx context.Context, fileReader *model_filesystem.FileReader[TReference], patchedFiles io.ReaderAt) (io.ReaderAt, uint64, error) {
	return io.NewSectionReader(patchedFiles, fc.offsetBytes, fc.sizeBytes), uint64(fc.sizeBytes), nil
}

type changeTrackingDirectoryResolver[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	loadOptions *changeTrackingDirectoryLoadOptions[TReference]

	stack    util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]]
	gotScope bool
}

func (r *changeTrackingDirectoryResolver[TReference, TMetadata]) OnAbsolute() (path.ComponentWalker, error) {
	r.stack.PopAll()
	r.gotScope = true
	return r, nil
}

func (r *changeTrackingDirectoryResolver[TReference, TMetadata]) OnRelative() (path.ComponentWalker, error) {
	r.gotScope = true
	return r, nil
}

func (changeTrackingDirectoryResolver[TReference, TMetadata]) OnDriveLetter(driveLetter rune) (path.ComponentWalker, error) {
	return nil, errors.New("drive letters are not supported")
}

func (changeTrackingDirectoryResolver[TReference, TMetadata]) OnShare(server, share string) (path.ComponentWalker, error) {
	return nil, errors.New("shares are not supported")
}

func (r *changeTrackingDirectoryResolver[TReference, TMetadata]) OnDirectory(name path.Component) (path.GotDirectoryOrSymlink, error) {
	d := r.stack.Peek()
	if err := d.maybeLoadContents(r.loadOptions); err != nil {
		return nil, err
	}
	if dChild, ok := d.directories[name]; ok {
		r.stack.Push(dChild)
		return path.GotDirectory{
			Child:        r,
			IsReversible: true,
		}, nil
	}
	return nil, errDirectoryDoesNotExist
}

func (r *changeTrackingDirectoryResolver[TReference, TMetadata]) OnTerminal(name path.Component) (*path.GotSymlink, error) {
	return path.OnTerminalViaOnDirectory(r, name)
}

func (r *changeTrackingDirectoryResolver[TReference, TMetadata]) OnUp() (path.ComponentWalker, error) {
	if _, ok := r.stack.PopSingle(); !ok {
		return nil, errors.New("path resolves to a location above the root directory")
	}
	return r, nil
}

type capturableChangeTrackingDirectoryOptions[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	context                context.Context
	directoryEntriesReader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]]
	fileCreationParameters *model_filesystem.FileCreationParameters
	fileMerkleTreeCapturer model_filesystem.FileMerkleTreeCapturer[TMetadata]
	patchedFiles           io.ReaderAt
	objectCapturer         model_core.ExistingObjectCapturer[TReference, TMetadata]
}

type capturableChangeTrackingDirectory[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	options   *capturableChangeTrackingDirectoryOptions[TReference, TMetadata]
	directory *changeTrackingDirectory[TReference, TMetadata]
}

func (capturableChangeTrackingDirectory[TReference, TMetadata]) Close() error {
	return nil
}

func (cd *capturableChangeTrackingDirectory[TReference, TMetadata]) EnterCapturableDirectory(name path.Component) (*model_filesystem.CreatedDirectory[TMetadata], model_filesystem.CapturableDirectory[TMetadata, TMetadata], error) {
	dChild, ok := cd.directory.directories[name]
	if !ok {
		panic("attempted to enter non-existent directory")
	}
	if directory := dChild.unmodifiedDirectory; directory.IsSet() {
		// Directory has not been modified. Load the copy from
		// storage, so that it may potentially be inlined into
		// the parent directory.
		contents, err := directory.load(cd.options.context, cd.options.directoryEntriesReader)
		if err != nil {
			return nil, nil, err
		}
		// TODO: This ends up recomputing
		// MaximumSymlinkEscapementLevels, which may be readily
		// available if this was a reference. Should we add a
		// utility function to model_filesystem to prevent this?
		createdDirectory, err := model_filesystem.NewCreatedDirectoryFromView(contents, cd.options.objectCapturer)
		return createdDirectory, nil, err
	}

	// Directory contains one or more changes. Recurse into it.
	return nil,
		&capturableChangeTrackingDirectory[TReference, TMetadata]{
			options:   cd.options,
			directory: dChild,
		},
		nil
}

func (cd *capturableChangeTrackingDirectory[TReference, TMetadata]) OpenForFileMerkleTreeCreation(name path.Component) (model_filesystem.CapturableFile[TMetadata], error) {
	file, ok := cd.directory.files[name]
	if !ok {
		panic("attempted to enter non-existent file")
	}
	return &capturableChangeTrackingFile[TReference, TMetadata]{
		options:  cd.options,
		contents: file.contents,
	}, nil
}

func (cd *capturableChangeTrackingDirectory[TReference, TMetadata]) ReadDir() ([]filesystem.FileInfo, error) {
	d := cd.directory
	if err := d.maybeLoadContents(&changeTrackingDirectoryLoadOptions[TReference]{
		context:                cd.options.context,
		directoryEntriesReader: cd.options.directoryEntriesReader,
	}); err != nil {
		return nil, err
	}

	infos := make(filesystem.FileInfoList, 0, len(d.directories)+len(d.files)+len(d.symlinks))
	for name := range d.directories {
		infos = append(infos, filesystem.NewFileInfo(name, filesystem.FileTypeDirectory, false))
	}
	for name, file := range d.files {
		infos = append(infos, filesystem.NewFileInfo(name, filesystem.FileTypeRegularFile, file.isExecutable))
	}
	for name := range d.symlinks {
		infos = append(infos, filesystem.NewFileInfo(name, filesystem.FileTypeSymlink, false))
	}
	sort.Sort(infos)
	return infos, nil
}

func (cd *capturableChangeTrackingDirectory[TReference, TMetadata]) Readlink(name path.Component) (path.Parser, error) {
	target, ok := cd.directory.symlinks[name]
	if !ok {
		panic("attempted to read non-existent symbolic link")
	}
	return target, nil
}

type capturableChangeTrackingFile[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	options  *capturableChangeTrackingDirectoryOptions[TReference, TMetadata]
	contents changeTrackingFileContents[TReference, TMetadata]
}

func (cf *capturableChangeTrackingFile[TReference, TMetadata]) CreateFileMerkleTree(ctx context.Context) (model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TMetadata], error) {
	return cf.contents.createFileMerkleTree(ctx, cf.options)
}

func (capturableChangeTrackingFile[TReference, TMetadata]) Discard() {}

type strippingComponentWalker struct {
	remainder            path.ComponentWalker
	additionalStripCount int
}

func newStrippingComponentWalker(remainder path.ComponentWalker, stripCount int) path.ComponentWalker {
	return strippingComponentWalker{
		remainder:            remainder,
		additionalStripCount: stripCount,
	}.stripComponent()
}

func (cw strippingComponentWalker) stripComponent() path.ComponentWalker {
	if cw.additionalStripCount > 0 {
		return strippingComponentWalker{
			remainder:            cw.remainder,
			additionalStripCount: cw.additionalStripCount - 1,
		}
	}
	return cw.remainder
}

func (cw strippingComponentWalker) OnDirectory(name path.Component) (path.GotDirectoryOrSymlink, error) {
	return path.GotDirectory{
		Child:        cw.stripComponent(),
		IsReversible: false,
	}, nil
}

func (strippingComponentWalker) OnTerminal(name path.Component) (*path.GotSymlink, error) {
	return nil, nil
}

func (cw strippingComponentWalker) OnUp() (path.ComponentWalker, error) {
	return cw.stripComponent(), nil
}

type changeTrackingDirectoryExistingFileResolver[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	path.TerminalNameTrackingComponentWalker

	loadOptions *changeTrackingDirectoryLoadOptions[TReference]
	stack       util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]]
	gotScope    bool
}

func (r *changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]) OnAbsolute() (path.ComponentWalker, error) {
	r.stack.PopAll()
	r.gotScope = true
	return r, nil
}

func (r *changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]) OnRelative() (path.ComponentWalker, error) {
	r.gotScope = true
	return r, nil
}

func (changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]) OnDriveLetter(driveLetter rune) (path.ComponentWalker, error) {
	return nil, errors.New("drive letters are not supported")
}

func (changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]) OnShare(server, share string) (path.ComponentWalker, error) {
	return nil, errors.New("shares are not supported")
}

var errDirectoryDoesNotExist = errors.New("directory does not exist")

func (r *changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]) OnDirectory(name path.Component) (path.GotDirectoryOrSymlink, error) {
	d := r.stack.Peek()
	if err := d.maybeLoadContents(r.loadOptions); err != nil {
		return nil, err
	}
	if dChild, ok := d.directories[name]; ok {
		r.stack.Push(dChild)
		return path.GotDirectory{
			Child:        r,
			IsReversible: true,
		}, nil
	}
	return nil, errDirectoryDoesNotExist
}

func (r *changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]) OnUp() (path.ComponentWalker, error) {
	if _, ok := r.stack.PopSingle(); !ok {
		return nil, errors.New("path resolves to a location above the root directory")
	}
	return r, nil
}

var errFileDoesNotExist = errors.New("file does not exist")

func (r *changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]) getFile() (*changeTrackingFile[TReference, TMetadata], error) {
	if r.TerminalName == nil {
		return nil, errors.New("path does not resolve to a file")
	}
	d := r.stack.Peek()
	if err := d.maybeLoadContents(r.loadOptions); err != nil {
		return nil, err
	}
	if f, ok := d.files[*r.TerminalName]; ok {
		return f, nil
	}
	return nil, errFileDoesNotExist
}

type changeTrackingDirectoryNewDirectoryResolver[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	loadOptions *changeTrackingDirectoryLoadOptions[TReference]
	stack       util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]]
}

func (r *changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]) OnAbsolute() (path.ComponentWalker, error) {
	r.stack.PopAll()
	return r, nil
}

func (r *changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]) OnRelative() (path.ComponentWalker, error) {
	return r, nil
}

func (changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]) OnDriveLetter(driveLetter rune) (path.ComponentWalker, error) {
	return nil, errors.New("drive letters are not supported")
}

func (changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]) OnShare(server, share string) (path.ComponentWalker, error) {
	return nil, errors.New("shares are not supported")
}

func (r *changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]) OnDirectory(name path.Component) (path.GotDirectoryOrSymlink, error) {
	d := r.stack.Peek()
	if err := d.maybeLoadContents(r.loadOptions); err != nil {
		return nil, err
	}

	dChild, err := d.getOrCreateDirectory(name)
	if err != nil {
		return nil, fmt.Errorf("failed to create directory %#v: %w", name.String(), err)
	}

	r.stack.Push(dChild)
	return path.GotDirectory{
		Child:        r,
		IsReversible: true,
	}, nil
}

func (r *changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]) OnTerminal(name path.Component) (*path.GotSymlink, error) {
	return path.OnTerminalViaOnDirectory(r, name)
}

func (r *changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]) OnUp() (path.ComponentWalker, error) {
	if _, ok := r.stack.PopSingle(); !ok {
		return nil, errors.New("path resolves to a location above the root directory")
	}
	return r, nil
}

type changeTrackingDirectoryNewFileResolver[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	path.TerminalNameTrackingComponentWalker

	loadOptions *changeTrackingDirectoryLoadOptions[TReference]
	stack       util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]]
}

func (r *changeTrackingDirectoryNewFileResolver[TReference, TMetadata]) OnAbsolute() (path.ComponentWalker, error) {
	r.stack.PopAll()
	return r, nil
}

func (r *changeTrackingDirectoryNewFileResolver[TReference, TMetadata]) OnRelative() (path.ComponentWalker, error) {
	return r, nil
}

func (changeTrackingDirectoryNewFileResolver[TReference, TMetadata]) OnDriveLetter(driveLetter rune) (path.ComponentWalker, error) {
	return nil, errors.New("drive letters are not supported")
}

func (changeTrackingDirectoryNewFileResolver[TReference, TMetadata]) OnShare(server, share string) (path.ComponentWalker, error) {
	return nil, errors.New("drive letters are not supported")
}

func (r *changeTrackingDirectoryNewFileResolver[TReference, TMetadata]) OnDirectory(name path.Component) (path.GotDirectoryOrSymlink, error) {
	d := r.stack.Peek()
	if err := d.maybeLoadContents(r.loadOptions); err != nil {
		return nil, err
	}

	dChild, err := d.getOrCreateDirectory(name)
	if err != nil {
		return nil, fmt.Errorf("failed to create directory %#v: %w", name.String(), err)
	}

	r.stack.Push(dChild)
	return path.GotDirectory{
		Child:        r,
		IsReversible: true,
	}, nil
}

func (r *changeTrackingDirectoryNewFileResolver[TReference, TMetadata]) OnUp() (path.ComponentWalker, error) {
	if _, ok := r.stack.PopSingle(); !ok {
		return nil, errors.New("path resolves to a location above the root directory")
	}
	return r, nil
}

func inferArchiveFormatFromURL(url string) (model_analysis_pb.HttpArchiveContents_Key_Format, bool) {
	// File extensions recognized by Bazel, in the order in which
	// they are matched.
	for _, format := range []struct {
		suffixes []string
		format   model_analysis_pb.HttpArchiveContents_Key_Format
	}{
		{[]string{".zip", ".jar", ".war", ".aar", ".nupkg", ".whl"}, model_analysis_pb.HttpArchiveContents_Key_ZIP},
		{[]string{".tar"}, model_analysis_pb.HttpArchiveContents_Key_TAR},
		{[]string{".tar.gz", ".tgz"}, model_analysis_pb.HttpArchiveContents_Key_TAR_GZ},
		{[]string{".tar.xz", ".txz"}, model_analysis_pb.HttpArchiveContents_Key_TAR_XZ},
		{[]string{".tar.zst", ".tzst"}, model_analysis_pb.HttpArchiveContents_Key_TAR_ZST},
		{[]string{".tar.bz2", ".tbz"}, model_analysis_pb.HttpArchiveContents_Key_TAR_BZ2},
	} {
		for _, suffix := range format.suffixes {
			if strings.HasSuffix(url, suffix) {
				return format.format, true
			}
		}
	}
	return 0, false
}

func parseSubresourceIntegrity(integrity string) (*model_fetch_pb.SubresourceIntegrityBuilder, error) {
	dash := strings.IndexByte(integrity, '-')
	if dash < 0 {
		return nil, errors.New("subresource integrity does not contain a dash")
	}

	hashAlgorithmStr := integrity[:dash]
	hashAlgorithmValue, ok := model_fetch_pb.SubresourceIntegrity_HashAlgorithm_value[strings.ToUpper(hashAlgorithmStr)]
	if !ok {
		return nil, fmt.Errorf("unknown hash algorithm %#v", hashAlgorithmStr)
	}
	hashAlgorithm := model_fetch_pb.SubresourceIntegrity_HashAlgorithm(hashAlgorithmValue)

	hashStr := integrity[dash+1:]
	hash, err := base64.StdEncoding.DecodeString(hashStr)
	if err != nil {
		return nil, fmt.Errorf("invalid hash %#v: %w", hashStr, err)
	}

	return (&model_fetch_pb.SubresourceIntegrityBuilder{}).
		SetHashAlgorithm(model_fetch_pb.SubresourceIntegrity_HashAlgorithm(hashAlgorithm)).
		SetHash(hash), nil
}

func parseSubresourceIntegrityOrSHA256(integrity, sha256 string) (*model_fetch_pb.SubresourceIntegrityBuilder, error) {
	if integrity != "" {
		return parseSubresourceIntegrity(integrity)
	}
	if sha256 != "" {
		sha256Bytes, err := hex.DecodeString(sha256)
		if err != nil {
			return nil, fmt.Errorf("invalid sha256: %w", err)
		}
		return (&model_fetch_pb.SubresourceIntegrityBuilder{}).
			SetHashAlgorithm(model_fetch_pb.SubresourceIntegrity_SHA256).
			SetHash(sha256Bytes), nil
	}
	return nil, nil
}

func (c *baseComputer[TReference, TMetadata]) fetchModuleFromRegistry(
	ctx context.Context,
	module label.Module,
	moduleDefinition model_analysis_pb.BuildListModule_DefinitionView,
	e RepoEnvironment[TReference, TMetadata],
	singleVersionOverridePatchLabels []string,
	singleVersionOverridePatchCommands []string,
	singleVersionOverridePatchStrip int,
) (PatchedRepoValue[TMetadata], error) {
	moduleName := module.String()
	fileReader, gotFileReader := e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
	if !gotFileReader {
		return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	sourceJSONURL, err := url.JoinPath(
		moduleDefinition.GetRegistryUrl(),
		"modules",
		moduleName,
		moduleDefinition.GetVersion(),
		"source.json",
	)
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("failed to construct URL for module %s with version %s in registry %#v: %w", moduleName, moduleDefinition.GetVersion(), moduleDefinition.GetRegistryUrl(), err)
	}

	sourceJSONContentsValue := e.GetHTTPFileContentsValue(
		(&model_analysis_pb.HttpFileContents_KeyBuilder{}).
			SetFetchOptions((&model_analysis_pb.HttpFetchOptionsBuilder{}).
				SetTarget((&model_fetch_pb.TargetBuilder{}).
					SetUrls(protorecord.BuildRepeatedString(sourceJSONURL)).Build()).Build()),
	)
	if !sourceJSONContentsValue.IsSet() {
		return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	sourceJSONContentsValueExists := sourceJSONContentsValue.Message.GetExists()
	if !sourceJSONContentsValueExists.IsSet() {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("file at URL %#v does not exist", sourceJSONURL)
	}
	sourceJSONContentsEntry, err := model_filesystem.NewFileContentsEntry(
		model_core.Nested(sourceJSONContentsValue, sourceJSONContentsValue.Message.GetExists().GetContents()),
	)
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("invalid file contents: %w", err)
	}

	sourceJSONData, err := fileReader.FileReadAll(ctx, sourceJSONContentsEntry, 1<<20)
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}
	var sourceJSON sourceJSON
	if err := json.Unmarshal(sourceJSONData, &sourceJSON); err != nil {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("invalid JSON contents for %#v: %w", sourceJSONURL, err)
	}

	archiveFormat, ok := inferArchiveFormatFromURL(sourceJSON.URL)
	if !ok {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("cannot derive archive format from file extension of URL %#v", sourceJSONURL)
	}

	integrity, err := parseSubresourceIntegrity(sourceJSON.Integrity)
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("invalid subresource integrity %#v in %#v: %w", sourceJSON.Integrity, sourceJSONURL, err)
	}

	// Download source archive and all patches that need to be
	// applied. Return all the errors at once - this way, anything
	// that needs downloading is done.
	missingDependencies := false
	archiveContentsValue := e.GetHTTPArchiveContentsValue((&model_analysis_pb.HttpArchiveContents_KeyBuilder{}).
		SetFetchOptions((&model_analysis_pb.HttpFetchOptionsBuilder{}).
			SetTarget((&model_fetch_pb.TargetBuilder{}).
				SetUrls(protorecord.BuildRepeatedString(sourceJSON.URL)).
				SetIntegrity(integrity.Build()).Build()).Build()).
		SetFormat(archiveFormat))
	if !archiveContentsValue.IsSet() {
		missingDependencies = true
	}

	// Process overlay files stored in source.json. These are files
	// that are added to the source archive, such as BUILD.bazel files
	// for projects that don't provide their own.
	overlayFiles := make([]overlayFile[TReference], 0, len(sourceJSON.Overlay)+1)
	for _, overlayEntry := range sourceJSON.Overlay {
		overlayURL, err := url.JoinPath(
			moduleDefinition.GetRegistryUrl(),
			"modules",
			moduleName,
			moduleDefinition.GetVersion(),
			"overlay",
			overlayEntry.key,
		)
		if err != nil {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("failed to construct URL for overlay file %s of module %s with version %s in registry %#v: %w", overlayEntry.key, moduleName, moduleDefinition.GetVersion(), moduleDefinition.GetRegistryUrl(), err)
		}

		integrity, err := parseSubresourceIntegrity(overlayEntry.value)
		if err != nil {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("invalid subresource integrity %#v for overlay file %#v: %w", overlayEntry.value, overlayURL, err)
		}

		overlayContentsValue := e.GetHTTPFileContentsValue((&model_analysis_pb.HttpFileContents_KeyBuilder{}).
			SetFetchOptions((&model_analysis_pb.HttpFetchOptionsBuilder{}).
				SetTarget((&model_fetch_pb.TargetBuilder{}).
					SetUrls(protorecord.BuildRepeatedString(overlayURL)).
					SetIntegrity(integrity.Build()).Build()).Build()))
		if !overlayContentsValue.IsSet() {
			missingDependencies = true
			continue
		}
		overlayContentsValueExists := overlayContentsValue.Message.GetExists()
		if !overlayContentsValueExists.IsSet() {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("overlay file at URL %#v does not exist", overlayURL)
		}

		overlayFiles = append(overlayFiles, overlayFile[TReference]{
			filename: overlayEntry.key,
			contents: model_core.Nested(overlayContentsValue, overlayContentsValue.Message.GetExists().GetContents()),
		})
	}

	// Obtain the MODULE.bazel file that was used to perform module
	// resolution, which is the one stored in the registry. It may
	// differ from the one contained in the source archive.
	moduleFileContentsValue := e.GetModuleDotBazelContentsValue((&model_analysis_pb.ModuleDotBazelContents_KeyBuilder{}).
		SetModuleInstance(module.ToModuleInstance(nil).String()))
	if !moduleFileContentsValue.IsSet() {
		missingDependencies = true
	}

	// Process patches stored in source.json.
	patchesToApply := make([]patchToApply[TReference], 0, len(sourceJSON.Patches)+len(singleVersionOverridePatchLabels))
	for _, patchEntry := range sourceJSON.Patches {
		patchURL, err := url.JoinPath(
			moduleDefinition.GetRegistryUrl(),
			"modules",
			moduleName,
			moduleDefinition.GetVersion(),
			"patches",
			patchEntry.key,
		)
		if err != nil {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("failed to construct URL for patch %s of module %s with version %s in registry %#v: %w", patchEntry.key, moduleName, moduleDefinition.GetVersion(), moduleDefinition.GetRegistryUrl(), err)
		}

		integrity, err := parseSubresourceIntegrity(patchEntry.value)
		if err != nil {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("invalid subresource integrity %#v for patch %#v: %w", patchEntry.value, patchURL, err)
		}

		patchContentsValue := e.GetHTTPFileContentsValue((&model_analysis_pb.HttpFileContents_KeyBuilder{}).
			SetFetchOptions((&model_analysis_pb.HttpFetchOptionsBuilder{}).
				SetTarget((&model_fetch_pb.TargetBuilder{}).
					SetUrls(protorecord.BuildRepeatedString(patchURL)).
					SetIntegrity(integrity.Build()).Build()).Build()))
		if !patchContentsValue.IsSet() {
			missingDependencies = true
			continue
		}
		patchContentsValueExists := patchContentsValue.Message.GetExists()
		if !patchContentsValueExists.IsSet() {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("patch at URL %#v does not exist", patchEntry.key)
		}

		patchContentsEntry, err := model_filesystem.NewFileContentsEntry(
			model_core.Nested(patchContentsValue, patchContentsValue.Message.GetExists().GetContents()),
		)
		if err != nil {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("invalid file contents for patch %#v: %w", patchEntry.key, err)
		}

		patchesToApply = append(patchesToApply, patchToApply[TReference]{
			filename:          patchEntry.key,
			strip:             sourceJSON.PatchStrip,
			fileContentsEntry: patchContentsEntry,
		})
	}

	// If a single_version_override() is present, we may need to
	// apply additional patches.
	for _, patchLabelStr := range singleVersionOverridePatchLabels {
		patchLabel, err := label.NewCanonicalLabel(patchLabelStr)
		if err != nil {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("invalid single version override patch label %#v: %w", patchLabelStr, err)
		}
		patchPropertiesValue := e.GetFilePropertiesValue((&model_analysis_pb.FileProperties_KeyBuilder{}).
			SetCanonicalRepo(patchLabel.GetCanonicalPackage().GetCanonicalRepo().String()).
			SetPath(patchLabel.GetRepoRelativePath()))
		if !patchPropertiesValue.IsSet() {
			missingDependencies = true
			continue
		}
		patchPropertiesValueExists := patchPropertiesValue.Message.GetExists()
		if !patchPropertiesValueExists.IsSet() {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("patch %#v does not exist", patchLabelStr)
		}

		patchContentsEntry, err := model_filesystem.NewFileContentsEntry(
			model_core.Nested(patchPropertiesValue, patchPropertiesValue.Message.GetExists().GetContents()),
		)
		if err != nil {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("invalid file contents for patch %#v: %s", patchLabelStr, err)
		}

		patchesToApply = append(patchesToApply, patchToApply[TReference]{
			filename:          patchLabelStr,
			strip:             singleVersionOverridePatchStrip,
			fileContentsEntry: patchContentsEntry,
		})
	}

	if missingDependencies {
		return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	archiveContentsValueExists := archiveContentsValue.Message.GetExists()
	if !archiveContentsValueExists.IsSet() {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("file at URL %#v does not exist", sourceJSON.URL)
	}

	// Replace MODULE.bazel with the one that was used to perform
	// module resolution. As patches to MODULE.bazel are ignored,
	// this ensures that the repo's MODULE.bazel file is identical
	// to what was used to perform module resolution.
	overlayFiles = append(overlayFiles, overlayFile[TReference]{
		filename: dotbazel.ModuleFilename,
		contents: model_core.Nested(moduleFileContentsValue, moduleFileContentsValue.Message.GetContents()),
	})

	// TODO: Process singleVersionOverridePatchCommands!

	return c.applyPatches(
		ctx,
		e,
		model_core.Nested(archiveContentsValue, archiveContentsValue.Message.GetExists().GetContents()),
		sourceJSON.StripPrefix,
		overlayFiles,
		patchesToApply,
	)
}

// overlayFile is a file that is added to a source archive of a module
// prior to applying any patches.
type overlayFile[TReference object.BasicReference] struct {
	filename string
	contents model_core.Message[model_filesystem_pb.FileContentsView, TReference]
}

type patchToApply[TReference object.BasicReference] struct {
	filename          string
	strip             int
	fileContentsEntry model_filesystem.FileContentsEntry[TReference]
}

type applyPatchesEnvironment[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] interface {
	model_core.ObjectCapturer[TReference, TMetadata]

	DirectoryCreationParametersObjectGetter
	DirectoryAccessParametersObjectGetter[TReference]
	FileCreationParametersObjectGetter
	FileAccessParametersObjectGetter[TReference]
}

func (c *baseComputer[TReference, TMetadata]) applyPatches(
	ctx context.Context,
	e applyPatchesEnvironment[TReference, TMetadata],
	rootRef model_core.Message[model_filesystem_pb.DirectoryReferenceView, TReference],
	stripPrefix string,
	overlayFiles []overlayFile[TReference],
	patches []patchToApply[TReference],
) (PatchedRepoValue[TMetadata], error) {
	fileReader, gotFileReader := e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
	directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
	fileCreationParameters, gotFileCreationParameters := e.GetFileCreationParametersObject(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
	if !gotFileReader || !gotDirectoryCreationParameters || !gotDirectoryReaders || !gotFileCreationParameters {
		return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	rootDirectory := &changeTrackingDirectory[TReference, TMetadata]{
		unmodifiedDirectory: newUnmodifiedDirectoryFromReference(rootRef),
	}

	// Strip the provided directory prefix.
	loadOptions := &changeTrackingDirectoryLoadOptions[TReference]{
		context:                ctx,
		directoryEntriesReader: directoryReaders.DirectoryEntries,
	}
	rootDirectoryResolver := changeTrackingDirectoryResolver[TReference, TMetadata]{
		loadOptions: loadOptions,
		stack:       util.NewNonEmptyStack(rootDirectory),
	}
	if err := path.Resolve(
		path.UNIXFormat.NewParser(stripPrefix),
		path.NewRelativeScopeWalker(&rootDirectoryResolver),
	); err != nil {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("failed to strip prefix %#v from contents: %w", stripPrefix, err)
	}
	rootDirectory = rootDirectoryResolver.stack.Peek()

	// Add overlay files. Like Bazel, do this before applying patches,
	// so that patches may modify these files.
	addOverlayFile := func(overlay overlayFile[TReference]) error {
		r := &changeTrackingDirectoryNewFileResolver[TReference, TMetadata]{
			loadOptions: loadOptions,
			stack:       util.NewNonEmptyStack(rootDirectory),
		}
		if err := path.Resolve(
			path.UNIXFormat.NewParser(overlay.filename),
			path.NewRelativeScopeWalker(r),
		); err != nil {
			return fmt.Errorf("cannot resolve path of overlay file %#v: %w", overlay.filename, err)
		}
		if r.TerminalName == nil {
			return fmt.Errorf("path of overlay file %#v does not resolve to a file", overlay.filename)
		}
		if err := r.stack.Peek().setFile(
			loadOptions,
			*r.TerminalName,
			&changeTrackingFile[TReference, TMetadata]{
				contents: unmodifiedFileContents[TReference, TMetadata]{
					contents: overlay.contents,
				},
			},
		); err != nil {
			return fmt.Errorf("cannot add overlay file %#v: %w", overlay.filename, err)
		}
		return nil
	}
	for _, overlay := range overlayFiles {
		if err := addOverlayFile(overlay); err != nil {
			return PatchedRepoValue[TMetadata]{}, err
		}
	}

	patchedFiles, err := c.filePool.NewFile(pool.ZeroHoleSource, 0)
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}
	defer patchedFiles.Close()
	patchedFilesWriter := model_filesystem.NewSectionWriter(patchedFiles)

	for _, patch := range patches {
		err = applyPatch(
			ctx,
			rootDirectory,
			loadOptions,
			patch.strip,
			fileReader,
			func() (io.Reader, error) {
				return fileReader.FileOpenRead(ctx, patch.fileContentsEntry, 0), nil
			},
			patchedFiles,
			patchedFilesWriter,
			/* ignoreModuleFile = */ true,
		)
		if err != nil {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("patch %q: %w", patch.filename, err)
		}
	}

	return c.returnRepoMerkleTree(
		ctx,
		e,
		rootDirectory,
		directoryCreationParameters,
		directoryReaders,
		fileCreationParameters,
		patchedFiles,
	)
}

// applyPatch applies a patch file to the contents of a directory. If
// ignoreModuleFile is set, changes to MODULE.bazel at the root of the
// directory are skipped.
func applyPatch[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	rootDirectory *changeTrackingDirectory[TReference, TMetadata],
	loadOptions *changeTrackingDirectoryLoadOptions[TReference],
	patchStrip int,
	fileReader *model_filesystem.FileReader[TReference],
	openFile func() (io.Reader, error),
	patchedFiles filesystem.FileReader,
	patchedFilesWriter *model_filesystem.SectionWriter,
	ignoreModuleFile bool,
) error {
	patchedFile, err := openFile()
	if err != nil {
		return fmt.Errorf("open patched file contents: %s", err)
	}

	files, _, err := gitdiff.Parse(patchedFile)
	if err != nil {
		return fmt.Errorf("invalid patch: %w", err)
	}

	for _, file := range files {
		// Resolve the path of the file to write. If requested,
		// skip changes to MODULE.bazel at the root of the repo.
		r := &changeTrackingDirectoryNewFileResolver[TReference, TMetadata]{
			loadOptions: loadOptions,
			stack:       util.NewNonEmptyStack(rootDirectory),
		}
		if err := path.Resolve(
			path.UNIXFormat.NewParser(file.NewName),
			path.NewRelativeScopeWalker(
				newStrippingComponentWalker(r, patchStrip),
			),
		); err != nil {
			return fmt.Errorf("cannot resolve path %#v: %w", file.NewName, err)
		}
		if r.TerminalName == nil {
			return fmt.Errorf("path %#v does not resolve to a file", file.NewName)
		}
		if ignoreModuleFile && r.stack.Peek() == rootDirectory && *r.TerminalName == dotbazel.ModuleComponent {
			continue
		}

		var fileContents changeTrackingFileContents[TReference, TMetadata]
		isExecutable := false
		if !file.IsNew {
			r := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
				loadOptions: loadOptions,
				stack:       util.NewNonEmptyStack(rootDirectory),
			}
			if err := path.Resolve(
				path.UNIXFormat.NewParser(file.OldName),
				path.NewRelativeScopeWalker(
					newStrippingComponentWalker(r, patchStrip),
				),
			); err != nil {
				return fmt.Errorf("cannot resolve path %#v: %w", file.OldName, err)
			}
			f, err := r.getFile()
			if err != nil {
				// go-gitdiff only considers files new if the
				// old name is /dev/null. However, there are
				// also many patches out there that don't do
				// that. Treat non-existent files as if they
				// are empty.
				if !errors.Is(err, errFileDoesNotExist) {
					return fmt.Errorf("cannot get file at path %#v: %w", file.OldName, err)
				}
			} else {
				fileContents = f.contents
				isExecutable = f.isExecutable
			}
		}

		// Compute the offsets at which changes need to
		// be made to the file.
		var srcScan io.Reader
		if fileContents == nil {
			srcScan = bytes.NewBuffer(nil)
		} else {
			srcScan, err = fileContents.openRead(ctx, fileReader, patchedFiles)
			if err != nil {
				return fmt.Errorf("failed to open file %#v: %s", file.OldName, err)
			}
		}
		fragmentsOffsetsBytes, err := diff.FindTextFragmentOffsetsBytes(file.TextFragments, bufio.NewReader(srcScan))
		if err != nil {
			return fmt.Errorf("failed to apply to file %#v: %w", file.OldName, err)
		}

		var srcReplace io.Reader
		if fileContents == nil {
			srcReplace = bytes.NewBuffer(nil)
		} else {
			srcReplace, err = fileContents.openRead(ctx, fileReader, patchedFiles)
			if err != nil {
				return fmt.Errorf("failed to open file %#v: %w", file.OldName, err)
			}
		}

		patchedFileOffsetBytes := patchedFilesWriter.GetOffsetBytes()
		if err := diff.ReplaceTextFragments(patchedFilesWriter, srcReplace, file.TextFragments, fragmentsOffsetsBytes); err != nil {
			return fmt.Errorf("failed to replace text fragments to %#v: %w", file.OldName, err)
		}

		if file.NewMode != 0 {
			isExecutable = file.NewMode&0o111 != 0
		}
		if err := r.stack.Peek().setFile(
			loadOptions,
			*r.TerminalName,
			&changeTrackingFile[TReference, TMetadata]{
				isExecutable: isExecutable,
				contents: patchedFileContents[TReference, TMetadata]{
					offsetBytes: patchedFileOffsetBytes,
					sizeBytes:   patchedFilesWriter.GetOffsetBytes() - patchedFileOffsetBytes,
				},
			},
		); err != nil {
			return err
		}
	}
	return nil
}

// newRepositoryOS creates a repository_os object that can be embedded
// into module_ctx and repository_ctx objects.
func newRepositoryOS[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, repoPlatform model_analysis_pb.RegisteredRepoPlatform_ValueView) (eval.Value, error) {
	environ := repoPlatform.GetRepositoryOsEnviron()
	environEntries := make([][2]eval.Value, 0, environ.Len())
	for entry := range environ.Values() {
		environEntries = append(environEntries, [2]eval.Value{eval.String(entry.GetName()), eval.String(entry.GetValue())})
	}
	environDict, err := eval.NewImmutableDict(thread, environEntries)
	if err != nil {
		return nil, err
	}
	return model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
		"arch":    eval.String(repoPlatform.GetRepositoryOsArch()),
		"environ": environDict,
		"name":    eval.String(repoPlatform.GetRepositoryOsName()),
	}), nil
}

type moduleOrRepositoryContextEnvironment[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] interface {
	model_core.ObjectManager[TReference, TMetadata]

	ActionEncodersObjectGetter[TReference]
	ActionResultValueGetter[TReference, TMetadata]
	DirectoryCreationParametersObjectGetter
	DirectoryCreationParametersValueGetter[TReference]
	DirectoryAccessParametersObjectGetter[TReference]
	FileCreationParametersObjectGetter
	FileCreationParametersValueGetter[TReference]
	FileAccessParametersObjectGetter[TReference]
	HTTPArchiveContentsValueGetter[TReference]
	HTTPFileContentsValueGetter[TReference]
	RegisteredRepoPlatformValueGetter[TReference]
	RepoPlatformHostPathValueGetter[TReference]
	RepoValueGetter[TReference]
	RootModuleValueGetter[TReference]
	StableInputRootPathObjectGetter
	SuccessfulActionResultValueGetter[TReference, TMetadata]
}

type moduleOrRepositoryContext[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	computer               *baseComputer[TReference, TMetadata]
	context                context.Context
	environment            moduleOrRepositoryContextEnvironment[TReference, TMetadata]
	subdirectoryComponents []path.Component

	actionEncoder                      model_encoding.DeterministicBinaryEncoder
	defaultWorkingDirectoryPath        *model_starlark.BarePath
	directoryCreationParameters        *model_filesystem.DirectoryCreationParameters
	directoryCreationParametersMessage model_core.Message[model_filesystem_pb.DirectoryCreationParametersView, TReference]
	directoryLoadOptions               *changeTrackingDirectoryLoadOptions[TReference]
	directoryReaders                   *DirectoryReaders[TReference]
	externalPath                       *model_starlark.BarePath
	fileCreationParameters             *model_filesystem.FileCreationParameters
	fileCreationParametersMessage      model_core.Message[model_filesystem_pb.FileCreationParametersView, TReference]
	fileReader                         *model_filesystem.FileReader[TReference]
	pathUnpackerInto                   unpack.UnpackerInto[*model_starlark.BarePath]
	repoPlatform                       model_core.Message[model_analysis_pb.RegisteredRepoPlatform_ValueView, TReference]
	virtualRootScopeWalkerFactory      *path.VirtualRootScopeWalkerFactory

	inputRootDirectory *changeTrackingDirectory[TReference, TMetadata]
	patchedFiles       filesystem.FileReader
	patchedFilesWriter *model_filesystem.SectionWriter
}

func (c *baseComputer[TReference, TMetadata]) newModuleOrRepositoryContext(ctx context.Context, e moduleOrRepositoryContextEnvironment[TReference, TMetadata], subdirectoryComponents []path.Component) (*moduleOrRepositoryContext[TReference, TMetadata], error) {
	return &moduleOrRepositoryContext[TReference, TMetadata]{
		computer:               c,
		context:                ctx,
		environment:            e,
		subdirectoryComponents: subdirectoryComponents,

		inputRootDirectory: &changeTrackingDirectory[TReference, TMetadata]{},
	}, nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) release() {
	if mrc.patchedFiles != nil {
		mrc.patchedFiles.Close()
	}
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) resolveRepoDirectory() (*changeTrackingDirectory[TReference, TMetadata], error) {
	repoDirectory := mrc.inputRootDirectory
	for _, component := range mrc.subdirectoryComponents {
		childDirectory, ok := repoDirectory.directories[component]
		if !ok {
			return nil, errors.New("repository rule removed its own repository directory")
		}
		repoDirectory = childDirectory
	}
	return repoDirectory, nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeGetActionEncoder() {
	if mrc.actionEncoder == nil {
		if v, ok := mrc.environment.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{}); ok {
			mrc.actionEncoder = v.Encoder
		}
	}
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeGetDirectoryCreationParameters() {
	mrc.maybeGetDirectoryReaders()
	if mrc.directoryCreationParameters == nil {
		if v, ok := mrc.environment.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{}); ok {
			mrc.directoryCreationParameters = v
		}
	}
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeGetDirectoryCreationParametersMessage() {
	if !mrc.directoryCreationParametersMessage.IsSet() {
		if v := mrc.environment.GetDirectoryCreationParametersValue(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{}); v.IsSet() {
			mrc.directoryCreationParametersMessage = model_core.Nested(v, v.Message.GetDirectoryCreationParameters())
		}
	}
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeGetDirectoryReaders() {
	if mrc.directoryReaders == nil {
		if v, ok := mrc.environment.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{}); ok {
			mrc.directoryReaders = v
			mrc.directoryLoadOptions = &changeTrackingDirectoryLoadOptions[TReference]{
				context:                mrc.context,
				directoryEntriesReader: v.DirectoryEntries,
			}
		}
	}
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeGetFileCreationParameters() {
	if mrc.fileCreationParameters == nil {
		if v, ok := mrc.environment.GetFileCreationParametersObject(&model_analysis_pb.FileCreationParameters_KeyBuilder{}); ok {
			mrc.fileCreationParameters = v
		}
	}
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeGetFileCreationParametersMessage() {
	if !mrc.fileCreationParametersMessage.IsSet() {
		if v := mrc.environment.GetFileCreationParametersValue(&model_analysis_pb.FileCreationParameters_KeyBuilder{}); v.IsSet() {
			mrc.fileCreationParametersMessage = model_core.Nested(v, v.Message.GetFileCreationParameters())
		}
	}
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeGetFileReader() {
	if mrc.fileReader == nil {
		if v, ok := mrc.environment.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{}); ok {
			mrc.fileReader = v
		}
	}
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeInitializePatchedFiles() error {
	if mrc.patchedFiles == nil {
		patchedFiles, err := mrc.computer.filePool.NewFile(pool.ZeroHoleSource, 0)
		if err != nil {
			return err
		}
		mrc.patchedFiles = patchedFiles
		mrc.patchedFilesWriter = model_filesystem.NewSectionWriter(patchedFiles)
	}
	return nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeGetRepoPlatform() {
	if !mrc.repoPlatform.IsSet() {
		mrc.repoPlatform = mrc.environment.GetRegisteredRepoPlatformValue(&model_analysis_pb.RegisteredRepoPlatform_KeyBuilder{})
	}
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeGetStableInputRootPath() error {
	if mrc.virtualRootScopeWalkerFactory == nil {
		stableInputRootPath, ok := mrc.environment.GetStableInputRootPathObject(&model_analysis_pb.StableInputRootPath_KeyBuilder{})
		if !ok {
			return evaluation.ErrMissingDependency
		}

		defaultWorkingDirectoryPath := stableInputRootPath
		for _, component := range mrc.subdirectoryComponents {
			defaultWorkingDirectoryPath = defaultWorkingDirectoryPath.Append(component)
		}

		virtualRootScopeWalkerFactory, err := path.NewVirtualRootScopeWalkerFactory(stableInputRootPath, nil)
		if err != nil {
			return err
		}

		mrc.defaultWorkingDirectoryPath = defaultWorkingDirectoryPath

		externalPath := stableInputRootPath.Append(model_starlark.ComponentExternal)
		mrc.externalPath = externalPath

		mrc.pathUnpackerInto = &externalRepoAddingPathUnpackerInto[TReference, TMetadata]{
			context: mrc,
			base: model_starlark.NewPathOrLabelOrStringUnpackerInto[TReference, TMetadata](
				func(canonicalRepo label.CanonicalRepo) (*model_starlark.BarePath, error) {
					// Map labels to paths under external/${repo}.
					return externalPath.Append(path.MustNewComponent(canonicalRepo.String())), nil
				},
				defaultWorkingDirectoryPath,
			),
		}
		mrc.virtualRootScopeWalkerFactory = virtualRootScopeWalkerFactory
	}
	return nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) maybeAddExternalRepo(repoName path.Component) error {
	if !slices.Equal(mrc.subdirectoryComponents, []path.Component{model_starlark.ComponentExternal, repoName}) {
		// Path belongs to an external repo that is different
		// from the repo that is currently being constructed.
		externalDirectory, err := mrc.inputRootDirectory.getOrCreateDirectory(model_starlark.ComponentExternal)
		if err != nil {
			return fmt.Errorf("Failed to create directory %#v: %w", model_starlark.ComponentStrExternal, err)
		}
		if err := externalDirectory.maybeLoadContents(mrc.directoryLoadOptions); err != nil {
			return fmt.Errorf("failed to load contents of %#v directory: %w", model_starlark.ComponentStrExternal, err)
		}

		if _, ok := externalDirectory.directories[repoName]; !ok {
			// External repo does not exist within
			// the input root. Fetch it.
			repo := mrc.environment.GetRepoValue((&model_analysis_pb.Repo_KeyBuilder{}).
				SetCanonicalRepo(repoName.String()))
			if !repo.IsSet() {
				return evaluation.ErrMissingDependency
			}
			repoDirectory, err := externalDirectory.getOrCreateDirectory(repoName)
			if err != nil {
				return fmt.Errorf("failed to create directory for repo: %w", err)
			}
			rootDirectoryReference := repo.Message.GetRootDirectoryReference()
			if !rootDirectoryReference.IsSet() {
				return errors.New("root directory reference is not set")
			}
			repoDirectory.unmodifiedDirectory = newUnmodifiedDirectoryFromReference(model_core.Nested(repo, rootDirectoryReference))
		}
	}
	return nil
}

func createDownloadSuccessResult[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](integrity *model_fetch_pb.SubresourceIntegrityBuilder, sha256 []byte) eval.Value {
	fields := map[string]any{
		"success": eval.Bool(true),
	}

	if integrity == nil {
		integrity = (&model_fetch_pb.SubresourceIntegrityBuilder{}).
			SetHashAlgorithm(model_fetch_pb.SubresourceIntegrity_SHA256).
			SetHash(sha256)
	}
	fields["integrity"] = eval.String(strings.ToLower(integrity.GetHashAlgorithm().String()) + "-" + base64.StdEncoding.EncodeToString(integrity.GetHash()))
	if integrity.GetHashAlgorithm() == model_fetch_pb.SubresourceIntegrity_SHA256 {
		fields["sha256"] = eval.String(hex.EncodeToString(integrity.GetHash()))
	}

	return model_starlark.NewStructFromDict[TReference, TMetadata](nil, fields)
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) doDownload(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc.maybeGetDirectoryReaders()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}
	if mrc.directoryLoadOptions == nil {
		return nil, evaluation.ErrMissingDependency
	}

	if len(args.Positional) > 8 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 8", b.Name(), len(args.Positional))
	}
	var urls []string
	output := mrc.defaultWorkingDirectoryPath
	sha256 := ""
	executable := false
	allowFail := false
	canonicalID := ""
	var auth map[string]map[string]string
	var headers map[string]string
	integrity := ""
	block := true
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"url", unpack.Bind(&urls, unpack.Or([]unpack.UnpackerInto[[]string]{
			unpack.List(unpack.Stringer(unpack.URL)),
			unpack.Singleton(unpack.Stringer(unpack.URL)),
		})),
		"output?", unpack.Bind(&output, mrc.pathUnpackerInto),
		"sha256?", unpack.Bind(&sha256, unpack.String),
		"executable?", unpack.Bind(&executable, unpack.Bool),
		"allow_fail?", unpack.Bind(&allowFail, unpack.Bool),
		"canonical_id?", unpack.Bind(&canonicalID, unpack.String),
		"auth?", unpack.Bind(&auth, unpack.Dict(unpack.Stringer(unpack.URL), unpack.Dict(unpack.String, unpack.String))),
		"headers?", unpack.Bind(&headers, unpack.Dict(unpack.String, unpack.String)),
		"integrity?", unpack.Bind(&integrity, unpack.String),
		"block?", unpack.Bind(&block, unpack.Bool),
	); err != nil {
		return nil, err
	}

	integrityMessage, err := parseSubresourceIntegrityOrSHA256(integrity, sha256)
	if err != nil {
		return nil, err
	}

	sortedHeaders := make([]protorecord.Built[model_fetch_pb.Target_HeaderView], 0, len(headers))
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		sortedHeaders = append(sortedHeaders, (&model_fetch_pb.Target_HeaderBuilder{}).
			SetName(name).
			SetValue(headers[name]).Build())
	}
	target := (&model_fetch_pb.TargetBuilder{}).
		SetUrls(protorecord.BuildRepeatedString(urls...)).
		SetIntegrity(integrityMessage.Build()).
		SetHeaders(protorecord.BuildRepeatedMessage(sortedHeaders...))
	// TODO: Set auth!

	fileContentsValue := mrc.environment.GetHTTPFileContentsValue((&model_analysis_pb.HttpFileContents_KeyBuilder{}).
		SetFetchOptions((&model_analysis_pb.HttpFetchOptionsBuilder{}).
			SetTarget(target.Build()).
			SetAllowFail(allowFail).Build()))

	// Depending on whether "block" is set to true or not,
	// immediately attempt to insert the downloaded file into the
	// file system or delay it until result.wait() is called.
	if block {
		return mrc.completeDownload(output, executable, integrityMessage, fileContentsValue)
	}
	return model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
		"wait": eval.NewBuiltin("repository_ctx.download.wait", func(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
			return mrc.completeDownload(output, executable, integrityMessage, fileContentsValue)
		}),
	}), nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) completeDownload(output *model_starlark.BarePath, executable bool, integrity *model_fetch_pb.SubresourceIntegrityBuilder, fileContentsValue model_core.Message[model_analysis_pb.HttpFileContents_ValueView, TReference]) (eval.Value, error) {
	if !fileContentsValue.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}
	exists := fileContentsValue.Message.GetExists()
	if !exists.IsSet() {
		// File does not exist, or allow_fail was set and an
		// error occurred.
		return model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
			"success": eval.Bool(false),
		}), nil
	}

	// Insert the downloaded file into the file system.
	r := &changeTrackingDirectoryNewFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(output, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", output.GetUNIXString(), err)
	}
	if r.TerminalName == nil {
		return nil, fmt.Errorf("%#v does not resolve to a file", output.GetUNIXString())
	}

	if err := r.stack.Peek().setFile(
		mrc.directoryLoadOptions,
		*r.TerminalName,
		&changeTrackingFile[TReference, TMetadata]{
			isExecutable: executable,
			contents: unmodifiedFileContents[TReference, TMetadata]{
				contents: model_core.Nested(fileContentsValue, exists.GetContents()),
			},
		},
	); err != nil {
		return nil, err
	}

	return createDownloadSuccessResult[TReference, TMetadata](integrity, exists.GetSha256()), nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) doDownloadAndExtract(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc.maybeGetDirectoryReaders()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}
	if mrc.directoryLoadOptions == nil {
		return nil, evaluation.ErrMissingDependency
	}

	if len(args.Positional) > 9 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 9", b.Name(), len(args.Positional))
	}
	var urls []string
	output := mrc.defaultWorkingDirectoryPath
	sha256 := ""
	typeStr := ""
	var stripPrefix path.Parser = &path.EmptyBuilder
	allowFail := false
	canonicalID := ""
	var auth map[string]map[string]string
	var headers map[string]string
	integrity := ""
	// TODO: Respect rename_files. This requires adding it to
	// HttpArchiveContents.Key.
	var renameFiles map[string]string
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"url", unpack.Bind(&urls, unpack.Or([]unpack.UnpackerInto[[]string]{
			unpack.List(unpack.Stringer(unpack.URL)),
			unpack.Singleton(unpack.Stringer(unpack.URL)),
		})),
		"output?", unpack.Bind(&output, mrc.pathUnpackerInto),
		"sha256?", unpack.Bind(&sha256, unpack.String),
		"type?", unpack.Bind(&typeStr, unpack.String),
		"strip_prefix?", unpack.Bind(&stripPrefix, unpack.PathParser(path.UNIXFormat)),
		"allow_fail?", unpack.Bind(&allowFail, unpack.Bool),
		"canonical_id?", unpack.Bind(&canonicalID, unpack.String),
		"auth?", unpack.Bind(&auth, unpack.Dict(unpack.Stringer(unpack.URL), unpack.Dict(unpack.String, unpack.String))),
		"headers?", unpack.Bind(&headers, unpack.Dict(unpack.String, unpack.String)),
		"integrity?", unpack.Bind(&integrity, unpack.String),
		"rename_files?", unpack.Bind(&renameFiles, unpack.Dict(unpack.String, unpack.String)),
		// For compatibility with Bazel < 8.
		"stripPrefix?", unpack.Bind(&stripPrefix, unpack.PathParser(path.UNIXFormat)),
	); err != nil {
		return nil, err
	}

	integrityMessage, err := parseSubresourceIntegrityOrSHA256(integrity, sha256)
	if err != nil {
		return nil, err
	}

	var typeToMatch string
	if typeStr != "" {
		typeToMatch = "." + typeStr
	} else if len(urls) > 0 {
		typeToMatch = urls[0]
	} else {
		return nil, errors.New("no URLs provided")
	}
	archiveFormat, ok := inferArchiveFormatFromURL(typeToMatch)
	if !ok {
		return nil, fmt.Errorf("cannot derive archive format from file extension of %#v", typeToMatch)
	}

	archiveContentsValue := mrc.environment.GetHTTPArchiveContentsValue((&model_analysis_pb.HttpArchiveContents_KeyBuilder{}).
		SetFetchOptions((&model_analysis_pb.HttpFetchOptionsBuilder{}).
			SetTarget((&model_fetch_pb.TargetBuilder{}).
				SetIntegrity(integrityMessage.Build()).
				SetUrls(protorecord.BuildRepeatedString(urls...)).Build()).
			SetAllowFail(allowFail).Build()).
		SetFormat(archiveFormat))
	if !archiveContentsValue.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}
	archive := archiveContentsValue.Message.GetExists()
	if !archive.IsSet() {
		// File does not exist, or allow_fail was set and an
		// error occurred.
		return model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
			"success": eval.Bool(false),
		}), nil
	}

	// Determine which directory to place inside the file system.
	archiveRootDirectory := changeTrackingDirectory[TReference, TMetadata]{
		unmodifiedDirectory: newUnmodifiedDirectoryFromReference(model_core.Nested(archiveContentsValue, archiveContentsValue.Message.GetExists().GetContents())),
	}
	rootDirectoryResolver := changeTrackingDirectoryResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(&archiveRootDirectory),
	}
	if err := path.Resolve(stripPrefix, path.NewRelativeScopeWalker(&rootDirectoryResolver)); err != nil {
		return nil, errors.New("failed to strip prefix from contents")
	}

	// Insert the directory into the file system.
	r := &changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(output, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", output.GetUNIXString(), err)
	}

	if err := r.stack.Peek().overlayDirectory(rootDirectoryResolver.stack.Peek(), mrc.directoryLoadOptions); err != nil {
		return nil, fmt.Errorf("failed to extract archive into %#v: %w", output.GetUNIXString(), err)
	}

	return createDownloadSuccessResult[TReference, TMetadata](integrityMessage, archiveContentsValue.Message.GetExists().GetSha256()), nil
}

// bytesToValidString converts a byte slice containing UTF-8 encoded
// characters to a string. If invalid UTF-8 sequences are encountered,
// U+FFFD is emitted.
func bytesToValidString(p []byte) (string, bool) {
	if utf8.Valid(p) {
		// Fast path: byte slice is already valid UTF-8.
		return string(p), true
	}

	// Slow path: byte slice contains one or more invalid sequences.
	var sb strings.Builder
	for {
		r, size := utf8.DecodeRune(p)
		if size == 0 {
			return sb.String(), false
		}
		sb.WriteRune(r)
		p = p[size:]
	}
}

type (
	// argumentListNode is a node of a B-tree of type
	// Command.ArgumentNode that is under construction.
	argumentListNode = btree.Node[wellknown.StringValueView, wellknown.EmptyView, struct{}]
	// environmentVariableListNode is a node of a B-tree of type
	// EnvironmentVariableList that is under construction.
	environmentVariableListNode = btree.Node[model_command_pb.EnvironmentVariableView, wellknown.EmptyView, struct{}]
)

// buildAllPatched converts the nodes of the root of a B-tree to their
// built form, so that they can be provided to spill.NewListField().
// Ownership of the references is transferred to the returned message.
func buildAllPatched[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
](nodes model_core.PatchedMessage[[]btree.Node[TLeafView, TSummaryView, TSummary], TMetadata]) model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]], TMetadata] {
	return model_core.NewPatchedMessage(btree.BuildAll(nodes.Message), nodes.Patcher)
}

// newArgumentListLeaf creates a leaf of a B-tree of type Command.ArgumentNode
// that is under construction.
func newArgumentListLeaf(argument string) argumentListNode {
	return btree.NewLeaf[wellknown.StringValueView, wellknown.EmptyView](wellknown.NewStringValue(argument), struct{}{})
}

func newArgumentsBuilder[TMetadata model_core.ReferenceMetadata](ctx context.Context, actionEncoder model_encoding.DeterministicBinaryEncoder, referenceFormat object.ReferenceFormat, objectCapturer model_core.CreatedObjectCapturer[TMetadata]) btree.Builder[wellknown.StringValueView, wellknown.EmptyView, struct{}, TMetadata] {
	return btree.NewBuilder(
		ctx,
		newActionBTreeOptions(actionEncoder, referenceFormat, objectCapturer),
		btree.Summarizer[wellknown.StringValueView, wellknown.EmptyView, struct{}](btree.NoSummarizer[wellknown.StringValueView]{}),
	)
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) doExecute(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc.maybeGetActionEncoder()
	mrc.maybeGetDirectoryCreationParameters()
	mrc.maybeGetDirectoryCreationParametersMessage()
	mrc.maybeGetDirectoryReaders()
	mrc.maybeGetFileCreationParameters()
	mrc.maybeGetFileCreationParametersMessage()
	mrc.maybeGetFileReader()
	mrc.maybeGetRepoPlatform()
	stableInputRootPathError := mrc.maybeGetStableInputRootPath()
	if mrc.actionEncoder == nil ||
		mrc.directoryCreationParameters == nil ||
		!mrc.directoryCreationParametersMessage.IsSet() ||
		mrc.directoryReaders == nil ||
		mrc.fileCreationParameters == nil ||
		!mrc.fileCreationParametersMessage.IsSet() ||
		mrc.fileReader == nil ||
		!mrc.repoPlatform.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}
	if stableInputRootPathError != nil {
		return nil, stableInputRootPathError
	}

	var arguments []any
	timeout := int64(600)
	environment := map[string]string{}
	quiet := true
	workingDirectory := mrc.defaultWorkingDirectoryPath
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"arguments", unpack.Bind(&arguments, unpack.List(
			unpack.Or([]unpack.UnpackerInto[any]{
				unpack.Decay(unpack.String),
				unpack.Decay(mrc.pathUnpackerInto),
			}),
		)),
		"timeout?", unpack.Bind(&timeout, unpack.Int[int64]()),
		"environment?", unpack.Bind(&environment, unpack.Dict(unpack.String, unpack.String)),
		"quiet?", unpack.Bind(&quiet, unpack.Bool),
		"working_directory?", unpack.Bind(&workingDirectory, mrc.pathUnpackerInto),
	); err != nil {
		return nil, err
	}

	// Inherit environment variables from
	// the repo platform.
	for environmentVariable := range mrc.repoPlatform.Message.GetRepositoryOsEnviron().Values() {
		if _, ok := environment[environmentVariable.GetName()]; !ok {
			environment[environmentVariable.GetName()] = environmentVariable.GetValue()
		}
	}

	// Convert arguments and environment
	// variables to B-trees, so that they can
	// be attached to the Command message.
	referenceFormat := mrc.computer.referenceFormat
	argumentsBuilder := newArgumentsBuilder(mrc.context, mrc.actionEncoder, referenceFormat, mrc.environment)
	for _, argument := range arguments {
		var argumentStr string
		switch typedArgument := argument.(type) {
		case string:
			argumentStr = typedArgument
		case *model_starlark.BarePath:
			argumentStr = typedArgument.GetUNIXString()
		default:
			panic("unexpected argument type")
		}
		if err := argumentsBuilder.PushChild(
			model_core.NewSimplePatchedMessage[TMetadata](newArgumentListLeaf(argumentStr)),
		); err != nil {
			return nil, err
		}
	}
	argumentList, err := argumentsBuilder.FinalizeList()
	if err != nil {
		return nil, err
	}

	environmentVariableList, err := convertDictToEnvironmentVariableList(
		mrc.context,
		environment,
		mrc.actionEncoder,
		referenceFormat,
		mrc.environment,
	)
	if err != nil {
		return nil, err
	}

	// The working directory should be implicitly created.
	if err := path.Resolve(
		workingDirectory,
		mrc.virtualRootScopeWalkerFactory.New(
			&changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]{
				loadOptions: mrc.directoryLoadOptions,
				stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
			},
		),
	); err != nil {
		return nil, fmt.Errorf("failed to create working directory: %w", err)
	}

	// The command to execute is permitted to make changes to the
	// contents of the repo. These changes should be carried over to
	// any subsequent command and also become part of the repo's
	// final contents. Construct a pattern for capturing the
	// directory in the input root belonging to the repo.
	outputPathPattern := model_command.NewPathPatternMatchingEverything[TMetadata]()
	for i := len(mrc.subdirectoryComponents); i > 0; i-- {
		outputPathPattern, err = model_command.PrependDirectoryToPathPattern(
			mrc.context,
			newActionBTreeOptions(mrc.actionEncoder, referenceFormat, mrc.environment),
			mrc.subdirectoryComponents[i-1].String(),
			outputPathPattern,
		)
		if err != nil {
			return nil, err
		}
	}

	command, err := buildCommand(
		mrc.context,
		mrc.actionEncoder,
		referenceFormat,
		mrc.environment,
		(&model_command_pb.CommandBuilder{}).
			SetWorkingDirectory(workingDirectory.GetUNIXString()).
			SetStableInputRootPathUuid(repoRuleStableInputRootPathUUID).
			SetNeedsWritableInputFiles(true),
		mrc.directoryCreationParametersMessage,
		mrc.fileCreationParametersMessage,
		buildAllPatched(argumentList),
		environmentVariableList,
		outputPathPattern,
	)
	if err != nil {
		return nil, err
	}
	createdCommand, err := model_core.MarshalAndEncodeDeterministic(
		command,
		referenceFormat,
		mrc.actionEncoder,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create command: %w", err)
	}

	inputRootReference, err := mrc.computer.createMerkleTreeFromChangeTrackingDirectory(mrc.context, mrc.environment, mrc.inputRootDirectory, mrc.directoryCreationParameters, mrc.directoryReaders, mrc.fileCreationParameters, mrc.patchedFiles)
	if err != nil {
		return nil, fmt.Errorf("failed to create Merkle tree of root directory: %w", err)
	}

	action, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (protorecord.PayloadBuilder, error) {
		capturedCommand, err := createdCommand.Value.Capture(mrc.context, mrc.environment)
		if err != nil {
			return nil, err
		}
		return (&model_command_pb.ActionBuilder{}).
			SetCommandReference(patcher.AddDecodableReference(model_core.CopyDecodable(createdCommand, capturedCommand)).Build()).
			SetInputRootReference(inputRootReference.Merge(patcher)), nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create action: %w", err)
	}
	createdAction, err := model_core.MarshalAndEncodeDeterministic(action, referenceFormat, mrc.actionEncoder)
	if err != nil {
		return nil, fmt.Errorf("failed to encode action: %w", err)
	}

	// Execute the command.
	actionResultKey, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (*model_analysis_pb.ActionResult_KeyBuilder, error) {
		actionReference, err := patcher.CaptureAndAddDecodableReference(mrc.context, createdAction, mrc.environment)
		if err != nil {
			return nil, err
		}
		return (&model_analysis_pb.ActionResult_KeyBuilder{}).
			SetExecuteRequest((&model_analysis_pb.ExecuteRequestBuilder{}).
				SetPlatformPkixPublicKey(mrc.repoPlatform.Message.GetExecPkixPublicKey()).
				SetActionReference(actionReference.Build()).
				SetExecutionTimeout((&wellknown.DurationBuilder{}).SetSeconds(timeout).Build()).Build()), nil
	})
	actionResult := mrc.environment.GetActionResultValue(actionResultKey)
	if !actionResult.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}

	// Extract standard output and standard error from the results.
	outputs, err := model_parser.MaybeDereference(mrc.context, mrc.directoryReaders.CommandOutputs, model_core.Nested(actionResult, actionResult.Message.GetOutputsReference()))
	if err != nil {
		return nil, fmt.Errorf("failed to obtain outputs from action result: %w", err)
	}

	// If the command failed to launch, standard output and
	// standard error may not have been captured. As Starlark code
	// expects these to be present, treat them as being empty.
	stdout, err := model_command.MaybeReadLogByName(mrc.context, mrc.fileReader, outputs, model_command.StdoutLogName, 1<<22)
	if err != nil {
		return nil, fmt.Errorf("failed to read standard output: %w", err)
	}

	stderr, err := model_command.MaybeReadLogByName(mrc.context, mrc.fileReader, outputs, model_command.StderrLogName, 1<<20)
	if err != nil {
		return nil, fmt.Errorf("failed to read standard error: %w", err)
	}

	// The command may have mutated the repo's contents. Extract the
	// repo directory contents from the results and copy it into the
	// input root.
	outputRootDirectory := changeTrackingDirectory[TReference, TMetadata]{
		unmodifiedDirectory: newUnmodifiedDirectoryFromContents(model_core.Nested(outputs, outputs.Message.GetOutputRoot())),
	}
	inputRepoDirectory := mrc.inputRootDirectory
	outputRepoDirectory := &outputRootDirectory
	for _, component := range mrc.subdirectoryComponents {
		if err := inputRepoDirectory.maybeLoadContents(mrc.directoryLoadOptions); err != nil {
			return nil, err
		}
		if err := outputRepoDirectory.maybeLoadContents(mrc.directoryLoadOptions); err != nil {
			return nil, err
		}
		var ok bool
		inputRepoDirectory, ok = inputRepoDirectory.directories[component]
		if !ok {
			return nil, fmt.Errorf("repo directory no longer exists")
		}
		outputRepoDirectory, ok = outputRepoDirectory.directories[component]
		if !ok {
			return nil, fmt.Errorf("repo directory no longer exists")
		}
	}
	*inputRepoDirectory = *outputRepoDirectory

	stderrStr, _ := bytesToValidString(stderr)
	stdoutStr, _ := bytesToValidString(stdout)
	return model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
		"return_code": eval.MakeInt64(int64(actionResult.Message.GetExitCode())),
		"stderr":      eval.String(stderrStr),
		"stdout":      eval.String(stdoutStr),
	}), nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) doExtract(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc.maybeGetDirectoryReaders()
	mrc.maybeGetFileCreationParameters()
	mrc.maybeGetFileReader()
	stableInputRootPathError := mrc.maybeGetStableInputRootPath()
	if mrc.directoryLoadOptions == nil || mrc.fileCreationParameters == nil || mrc.fileReader == nil {
		return nil, evaluation.ErrMissingDependency
	}
	if stableInputRootPathError != nil {
		return nil, stableInputRootPathError
	}

	if len(args.Positional) > 3 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 3", b.Name(), len(args.Positional))
	}
	var archive *model_starlark.BarePath
	output := mrc.defaultWorkingDirectoryPath
	var stripPrefix path.Parser = &path.EmptyBuilder
	var renameFiles map[string]string
	typeStr := ""
	watchArchive := "auto"
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"archive", unpack.Bind(&archive, mrc.pathUnpackerInto),
		"output?", unpack.Bind(&output, mrc.pathUnpackerInto),
		"strip_prefix?", unpack.Bind(&stripPrefix, unpack.PathParser(path.UNIXFormat)),
		"rename_files?", unpack.Bind(&renameFiles, unpack.Dict(unpack.String, unpack.String)),
		"type?", unpack.Bind(&typeStr, unpack.String),
		// Changes to files in the input root are always
		// tracked, so this parameter is a no-op.
		"watch_archive?", unpack.Bind(&watchArchive, unpack.String),
	); err != nil {
		return nil, err
	}

	typeToMatch := archive.GetUNIXString()
	if typeStr != "" {
		typeToMatch = "." + typeStr
	}
	archiveFormat, ok := inferArchiveFormatFromURL(typeToMatch)
	if !ok {
		return nil, fmt.Errorf("cannot derive archive format from file extension of %#v", typeToMatch)
	}

	// Open the archive.
	r := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(archive, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", archive.GetUNIXString(), err)
	}
	if !r.gotScope {
		return nil, fmt.Errorf("archive %#v is not located in the input root", archive.GetUNIXString())
	}
	archiveFile, err := r.getFile()
	if err != nil {
		return nil, fmt.Errorf("cannot get file %#v: %w", archive.GetUNIXString(), err)
	}
	sequentialReader, err := archiveFile.contents.openRead(mrc.context, mrc.fileReader, mrc.patchedFiles)
	if err != nil {
		return nil, fmt.Errorf("failed to open file %#v: %w", archive.GetUNIXString(), err)
	}
	randomAccessReader, sizeBytes, err := archiveFile.contents.openReadAt(mrc.context, mrc.fileReader, mrc.patchedFiles)
	if err != nil {
		return nil, fmt.Errorf("failed to open file %#v: %w", archive.GetUNIXString(), err)
	}

	// Extract the archive, storing the contents of files as Merkle
	// trees.
	fileMerkleTreeCapturer := model_filesystem.NewSimpleFileMerkleTreeCapturer(mrc.environment)
	fileBufferedReader := mrc.fileCreationParameters.NewChunkingReader(nil)
	extractedDirectory, err := extractArchive(
		archiveFormat,
		sequentialReader,
		randomAccessReader,
		sizeBytes,
		renameFiles,
		func(r io.Reader) (model_core.Message[model_filesystem_pb.FileContentsView, TReference], error) {
			fileBufferedReader.Reset(r)
			fileContents, err := model_filesystem.CreateFileMerkleTree(mrc.context, mrc.fileCreationParameters, fileBufferedReader, fileMerkleTreeCapturer)
			if err != nil {
				return model_core.Message[model_filesystem_pb.FileContentsView, TReference]{}, err
			}
			return model_core.Unpatch(mrc.environment, fileContents).Decay(), nil
		},
		func(*model_analysis_pb.HttpArchiveContents_ProgressBuilder) {},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to extract %#v: %w", archive.GetUNIXString(), err)
	}

	// Apply strip_prefix.
	rootDirectoryResolver := changeTrackingDirectoryResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack: util.NewNonEmptyStack(
			newChangeTrackingDirectoryFromArchive[TReference, TMetadata](extractedDirectory),
		),
	}
	if err := path.Resolve(stripPrefix, path.NewRelativeScopeWalker(&rootDirectoryResolver)); err != nil {
		return nil, fmt.Errorf("failed to strip prefix from contents of %#v: %w", archive.GetUNIXString(), err)
	}

	// Place the contents of the archive in the output directory,
	// leaving any existing files that are not part of the archive
	// in place.
	outputResolver := &changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(output, mrc.virtualRootScopeWalkerFactory.New(outputResolver)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", output.GetUNIXString(), err)
	}
	if err := outputResolver.stack.Peek().overlayDirectory(rootDirectoryResolver.stack.Peek(), mrc.directoryLoadOptions); err != nil {
		return nil, fmt.Errorf("failed to extract %#v into %#v: %w", archive.GetUNIXString(), output.GetUNIXString(), err)
	}
	return eval.None, nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) doFile(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc.maybeGetDirectoryReaders()
	stableInputRootPathError := mrc.maybeGetStableInputRootPath()
	if mrc.directoryLoadOptions == nil {
		return nil, evaluation.ErrMissingDependency
	}
	if stableInputRootPathError != nil {
		return nil, stableInputRootPathError
	}

	var filePath *model_starlark.BarePath
	var content any = []byte(nil)
	executable := true
	legacyUTF8 := true
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"path", unpack.Bind(&filePath, mrc.pathUnpackerInto),
		"content?", unpack.Bind(&content, unpack.Or([]unpack.UnpackerInto[any]{
			unpack.Decay(model_starlark.NewStoredStringFileContentsUnpackerInto[TReference, TMetadata]()),
			unpack.Decay(unpack.Bytes),
		})),
		"executable?", unpack.Bind(&executable, unpack.Bool),
		// This parameter is a no-op, as is the case for Bazel.
		"legacy_utf8?", unpack.Bind(&legacyUTF8, unpack.Bool),
	); err != nil {
		return nil, err
	}

	r := &changeTrackingDirectoryNewFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(filePath, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", filePath.GetUNIXString(), err)
	}
	if r.TerminalName == nil {
		return nil, fmt.Errorf("%#v does not resolve to a file", filePath.GetUNIXString())
	}

	var fileContents changeTrackingFileContents[TReference, TMetadata]
	switch typedContent := content.(type) {
	case model_core.Message[model_filesystem_pb.FileContentsView, TReference]:
		// Large string that is backed by storage. Its Merkle
		// tree is identical to the one that would be created
		// when writing it to a file, so there is no need to
		// read the string.
		fileContents = unmodifiedFileContents[TReference, TMetadata]{
			contents: typedContent,
		}
	case []byte:
		if err := mrc.maybeInitializePatchedFiles(); err != nil {
			return nil, err
		}
		patchedFileOffsetBytes := mrc.patchedFilesWriter.GetOffsetBytes()
		if _, err := mrc.patchedFilesWriter.Write(typedContent); err != nil {
			return nil, fmt.Errorf("failed to write to file at %#v: %w", filePath.GetUNIXString(), err)
		}
		fileContents = patchedFileContents[TReference, TMetadata]{
			offsetBytes: patchedFileOffsetBytes,
			sizeBytes:   mrc.patchedFilesWriter.GetOffsetBytes() - patchedFileOffsetBytes,
		}
	default:
		panic("unexpected argument type")
	}

	if err := r.stack.Peek().setFile(
		mrc.directoryLoadOptions,
		*r.TerminalName,
		&changeTrackingFile[TReference, TMetadata]{
			isExecutable: executable,
			contents:     fileContents,
		},
	); err != nil {
		return nil, err
	}

	return eval.None, nil
}

func (moduleOrRepositoryContext[TReference, TMetadata]) doGetenv(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	var name string
	var defaultValue *string
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"name", unpack.Bind(&name, unpack.String),
		"default?", unpack.Bind(&defaultValue, unpack.IfNotNone(unpack.Pointer(unpack.String))),
	); err != nil {
		return nil, err
	}

	// TODO: Provide a real implementation!
	if defaultValue == nil {
		return eval.None, nil
	}
	return eval.String(*defaultValue), nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) doPath(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}

	var filePath *model_starlark.BarePath
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"path", unpack.Bind(&filePath, mrc.pathUnpackerInto),
	); err != nil {
		return nil, err
	}
	return model_starlark.NewPath(filePath, mrc), nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) doRead(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc.maybeGetDirectoryReaders()
	mrc.maybeGetFileReader()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}
	if mrc.directoryLoadOptions == nil || mrc.fileReader == nil {
		return nil, evaluation.ErrMissingDependency
	}

	if len(args.Positional) > 1 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 1", b.Name(), len(args.Positional))
	}
	var filePath *model_starlark.BarePath
	var watch string
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"path", unpack.Bind(&filePath, mrc.pathUnpackerInto),
		"watch?", unpack.Bind(&watch, unpack.String),
	); err != nil {
		return nil, err
	}

	r := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(filePath, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", filePath.GetUNIXString(), err)
	}

	if r.gotScope {
		// Path resolves to a location inside the input root.
		// Read the file directly.
		patchedFile, err := r.getFile()
		if err != nil {
			return nil, fmt.Errorf("cannot get file %#v: %w", filePath.GetUNIXString(), err)
		}

		f, err := patchedFile.contents.openRead(mrc.context, mrc.fileReader, mrc.patchedFiles)
		if err != nil {
			return nil, fmt.Errorf("failed to open file %#v: %w", filePath.GetUNIXString(), err)
		}

		// TODO: Limit maximum read size!
		data, err := io.ReadAll(f)
		if err != nil {
			return nil, fmt.Errorf("failed to read file %#v: %w", filePath.GetUNIXString(), err)
		}
		return eval.String(string(data)), nil
	}

	// Path resolves to a location that is not part of the input
	// root (e.g., a file provided by the operating system or stored
	// in the home directory). Invoke "cat" to read the file's
	// contents.
	mrc.maybeGetActionEncoder()
	mrc.maybeGetDirectoryCreationParametersMessage()
	mrc.maybeGetFileCreationParameters()
	mrc.maybeGetFileCreationParametersMessage()
	mrc.maybeGetRepoPlatform()
	stableInputRootPathError := mrc.maybeGetStableInputRootPath()
	if mrc.actionEncoder == nil ||
		!mrc.directoryCreationParametersMessage.IsSet() ||
		mrc.fileCreationParameters == nil ||
		!mrc.fileCreationParametersMessage.IsSet() ||
		mrc.fileReader == nil ||
		!mrc.repoPlatform.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}
	if stableInputRootPathError != nil {
		return nil, stableInputRootPathError
	}

	environment := map[string]string{}
	for environmentVariable := range mrc.repoPlatform.Message.GetRepositoryOsEnviron().Values() {
		if _, ok := environment[environmentVariable.GetName()]; !ok {
			environment[environmentVariable.GetName()] = environmentVariable.GetValue()
		}
	}
	referenceFormat := mrc.computer.referenceFormat
	environmentVariableList, err := convertDictToEnvironmentVariableList(
		mrc.context,
		environment,
		mrc.actionEncoder,
		referenceFormat,
		mrc.environment,
	)
	if err != nil {
		return nil, err
	}

	command, err := buildCommand(
		mrc.context,
		mrc.actionEncoder,
		referenceFormat,
		mrc.environment,
		(&model_command_pb.CommandBuilder{}).
			SetWorkingDirectory("/").
			SetStableInputRootPathUuid(repoRuleStableInputRootPathUUID),
		mrc.directoryCreationParametersMessage,
		mrc.fileCreationParametersMessage,
		newPlainArgumentList[TMetadata]("cat", filePath.GetUNIXString()),
		environmentVariableList,
		model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]{},
	)
	if err != nil {
		return nil, err
	}
	createdCommand, err := model_core.MarshalAndEncodeDeterministic(
		command,
		referenceFormat,
		mrc.actionEncoder,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create command: %w", err)
	}

	inputRootReference, err := mrc.computer.createMerkleTreeFromChangeTrackingDirectory(mrc.context, mrc.environment, mrc.inputRootDirectory, mrc.directoryCreationParameters, mrc.directoryReaders, mrc.fileCreationParameters, mrc.patchedFiles)
	if err != nil {
		return nil, fmt.Errorf("failed to create Merkle tree of root directory: %w", err)
	}

	action, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (protorecord.PayloadBuilder, error) {
		capturedCommand, err := createdCommand.Value.Capture(mrc.context, mrc.environment)
		if err != nil {
			return nil, err
		}
		return (&model_command_pb.ActionBuilder{}).
			SetCommandReference(patcher.AddDecodableReference(model_core.CopyDecodable(createdCommand, capturedCommand)).Build()).
			SetInputRootReference(inputRootReference.Merge(patcher)), nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create action: %w", err)
	}
	createdAction, err := model_core.MarshalAndEncodeDeterministic(action, referenceFormat, mrc.actionEncoder)
	if err != nil {
		return nil, fmt.Errorf("failed to encode action: %w", err)
	}

	// Execute the command.
	actionResultKey, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (*model_analysis_pb.SuccessfulActionResult_KeyBuilder, error) {
		actionReference, err := patcher.CaptureAndAddDecodableReference(mrc.context, createdAction, mrc.environment)
		if err != nil {
			return nil, err
		}
		return (&model_analysis_pb.SuccessfulActionResult_KeyBuilder{}).
			SetExecuteRequest((&model_analysis_pb.ExecuteRequestBuilder{}).
				SetPlatformPkixPublicKey(mrc.repoPlatform.Message.GetExecPkixPublicKey()).
				SetActionReference(actionReference.Build()).
				SetExecutionTimeout((&wellknown.DurationBuilder{}).SetSeconds(300).Build()).Build()), nil
	})
	if err != nil {
		return nil, err
	}
	actionResult := mrc.environment.GetSuccessfulActionResultValue(actionResultKey)
	if !actionResult.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}

	// Extract standard output.
	outputs, err := model_parser.MaybeDereference(mrc.context, mrc.directoryReaders.CommandOutputs, model_core.Nested(actionResult, actionResult.Message.GetOutputsReference()))
	if err != nil {
		return nil, fmt.Errorf("failed to obtain outputs from action result: %w", err)
	}

	stdout, err := model_command.ReadLogByName(mrc.context, mrc.fileReader, outputs, model_command.StdoutLogName, 1<<22)
	if err != nil {
		return nil, fmt.Errorf("failed to read standard output: %w", err)
	}
	return eval.String(string(stdout)), nil
}

func (moduleOrRepositoryContext[TReference, TMetadata]) doReportProgress(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	var status string
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"status", unpack.Bind(&status, unpack.String),
	); err != nil {
		return nil, err
	}
	return eval.None, nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) doWatch(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}

	var filePath *model_starlark.BarePath
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"path", unpack.Bind(&filePath, mrc.pathUnpackerInto),
	); err != nil {
		return nil, err
	}
	return eval.None, nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) doWhich(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc.maybeGetActionEncoder()
	mrc.maybeGetDirectoryCreationParameters()
	mrc.maybeGetDirectoryCreationParametersMessage()
	mrc.maybeGetDirectoryReaders()
	mrc.maybeGetFileCreationParametersMessage()
	mrc.maybeGetFileReader()
	mrc.maybeGetRepoPlatform()
	if mrc.actionEncoder == nil ||
		mrc.directoryCreationParameters == nil ||
		!mrc.directoryCreationParametersMessage.IsSet() ||
		mrc.directoryReaders == nil ||
		!mrc.fileCreationParametersMessage.IsSet() ||
		mrc.fileReader == nil ||
		!mrc.repoPlatform.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}

	var program string
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"program", unpack.Bind(&program, unpack.String),
	); err != nil {
		return nil, err
	}

	environment := map[string]string{}
	for environmentVariable := range mrc.repoPlatform.Message.GetRepositoryOsEnviron().Values() {
		environment[environmentVariable.GetName()] = environmentVariable.GetValue()
	}
	referenceFormat := mrc.computer.referenceFormat
	environmentVariableList, err := convertDictToEnvironmentVariableList(
		mrc.context,
		environment,
		mrc.actionEncoder,
		referenceFormat,
		mrc.environment,
	)
	if err != nil {
		return nil, err
	}

	command, err := buildCommand(
		mrc.context,
		mrc.actionEncoder,
		referenceFormat,
		mrc.environment,
		(&model_command_pb.CommandBuilder{}).
			SetWorkingDirectory(path.EmptyBuilder.GetUNIXString()),
		mrc.directoryCreationParametersMessage,
		mrc.fileCreationParametersMessage,
		newPlainArgumentList[TMetadata]("sh", "-c", shellquote.Join("command", "-v", "--", program)),
		environmentVariableList,
		model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]{},
	)
	if err != nil {
		return nil, err
	}
	createdCommand, err := model_core.MarshalAndEncodeDeterministic(
		command,
		referenceFormat,
		mrc.actionEncoder,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create command: %w", err)
	}

	action, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (protorecord.PayloadBuilder, error) {
		capturedCommand, err := createdCommand.Value.Capture(mrc.context, mrc.environment)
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
		return nil, fmt.Errorf("failed to create action: %w", err)
	}
	createdAction, err := model_core.MarshalAndEncodeDeterministic(action, referenceFormat, mrc.actionEncoder)
	if err != nil {
		return nil, fmt.Errorf("failed to encode action: %w", err)
	}

	// Invoke command.
	actionResultKey, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (*model_analysis_pb.ActionResult_KeyBuilder, error) {
		actionReference, err := patcher.CaptureAndAddDecodableReference(mrc.context, createdAction, mrc.environment)
		if err != nil {
			return nil, err
		}
		return (&model_analysis_pb.ActionResult_KeyBuilder{}).
			SetExecuteRequest((&model_analysis_pb.ExecuteRequestBuilder{}).
				SetPlatformPkixPublicKey(mrc.repoPlatform.Message.GetExecPkixPublicKey()).
				SetActionReference(actionReference.Build()).
				SetExecutionTimeout((&wellknown.DurationBuilder{}).SetSeconds(60).Build()).Build()), nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create action key: %w", err)
	}
	actionResult := mrc.environment.GetActionResultValue(actionResultKey)
	if !actionResult.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}

	if actionResult.Message.GetExitCode() != 0 {
		// A non-zero exit code indicates that the utility could
		// not be found.
		//
		// https://pubs.opengroup.org/onlinepubs/9799919799/utilities/command.html
		return eval.None, nil
	}

	// Capture the standard output of "command -v" and trim the
	// trailing newline character that it adds.
	outputs, err := model_parser.MaybeDereference(mrc.context, mrc.directoryReaders.CommandOutputs, model_core.Nested(actionResult, actionResult.Message.GetOutputsReference()))
	if err != nil {
		return nil, fmt.Errorf("failed to obtain outputs from action result: %w", err)
	}

	stdout, err := model_command.ReadLogByName(mrc.context, mrc.fileReader, outputs, model_command.StdoutLogName, 1<<20)
	if err != nil {
		return nil, fmt.Errorf("failed to read standard output: %w", err)
	}
	stdoutStr := strings.TrimSuffix(string(stdout), "\n")
	var resolver model_starlark.PathResolver
	if err := path.Resolve(
		path.UNIXFormat.NewParser(stdoutStr),
		path.NewAbsoluteScopeWalker(&resolver),
	); err != nil {
		return nil, fmt.Errorf("failed to resolve path %#v: %w", stdoutStr, err)
	}
	return model_starlark.NewPath(resolver.CurrentPath, mrc), nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) Exists(p *model_starlark.BarePath) (bool, error) {
	mrc.maybeGetDirectoryReaders()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return false, err
	}
	if mrc.directoryLoadOptions == nil {
		return false, evaluation.ErrMissingDependency
	}

	r := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(p, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		if errors.Is(err, errDirectoryDoesNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("cannot resolve %#v: %w", p.GetUNIXString(), err)
	}
	if r.gotScope {
		if r.TerminalName == nil {
			// No trailing filename, meaning the path corresponds to
			// the directory that we're in right now.
			return true, nil
		}

		d := r.stack.Peek()
		if err := d.maybeLoadContents(r.loadOptions); err != nil {
			return false, err
		}
		if _, ok := d.directories[*r.TerminalName]; ok {
			return true, nil
		}
		if _, ok := d.files[*r.TerminalName]; ok {
			return true, nil
		}
		if _, ok := d.symlinks[*r.TerminalName]; ok {
			return true, nil
		}
		return false, nil
	}

	// Path resolves to a location that is not part of the input
	// root (e.g., a file provided by the operating system or stored
	// in the home directory). Invoke "test -e" to check the file's
	// existence.
	executeRequest, err := mrc.newHostCommandExecuteRequest(
		[]string{"sh", "-c", shellquote.Join("test", "-e", p.GetUNIXString())},
		"/",
	)
	if err != nil {
		return false, err
	}
	actionResult := mrc.environment.GetActionResultValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.ActionResult_KeyBuilder{}).
				SetExecuteRequest(executeRequest.Message.Build()),
			executeRequest.Patcher,
		),
	)
	if !actionResult.IsSet() {
		return false, evaluation.ErrMissingDependency
	}
	return actionResult.Message.GetExitCode() == 0, nil
}

// newHostCommandExecuteRequest creates an execution request for
// running a command on the repo platform, using the current input root
// of the module or repository context. This can be used to inspect
// parts of the file system that are not part of the input root (e.g.,
// files provided by the operating system).
func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) newHostCommandExecuteRequest(arguments []string, workingDirectory string) (model_core.PatchedMessage[*model_analysis_pb.ExecuteRequestBuilder, TMetadata], error) {
	mrc.maybeGetActionEncoder()
	mrc.maybeGetDirectoryCreationParameters()
	mrc.maybeGetDirectoryCreationParametersMessage()
	mrc.maybeGetDirectoryReaders()
	mrc.maybeGetFileCreationParameters()
	mrc.maybeGetFileCreationParametersMessage()
	mrc.maybeGetRepoPlatform()
	if mrc.actionEncoder == nil ||
		mrc.directoryCreationParameters == nil ||
		!mrc.directoryCreationParametersMessage.IsSet() ||
		mrc.directoryReaders == nil ||
		mrc.fileCreationParameters == nil ||
		!mrc.fileCreationParametersMessage.IsSet() ||
		!mrc.repoPlatform.IsSet() {
		return model_core.PatchedMessage[*model_analysis_pb.ExecuteRequestBuilder, TMetadata]{}, evaluation.ErrMissingDependency
	}

	environment := map[string]string{}
	for environmentVariable := range mrc.repoPlatform.Message.GetRepositoryOsEnviron().Values() {
		if _, ok := environment[environmentVariable.GetName()]; !ok {
			environment[environmentVariable.GetName()] = environmentVariable.GetValue()
		}
	}
	referenceFormat := mrc.computer.referenceFormat
	environmentVariableList, err := convertDictToEnvironmentVariableList(
		mrc.context,
		environment,
		mrc.actionEncoder,
		referenceFormat,
		mrc.environment,
	)
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.ExecuteRequestBuilder, TMetadata]{}, err
	}

	command, err := buildCommand(
		mrc.context,
		mrc.actionEncoder,
		referenceFormat,
		mrc.environment,
		(&model_command_pb.CommandBuilder{}).
			SetWorkingDirectory(workingDirectory).
			SetStableInputRootPathUuid(repoRuleStableInputRootPathUUID),
		mrc.directoryCreationParametersMessage,
		mrc.fileCreationParametersMessage,
		newPlainArgumentList[TMetadata](arguments...),
		environmentVariableList,
		model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]{},
	)
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.ExecuteRequestBuilder, TMetadata]{}, err
	}
	createdCommand, err := model_core.MarshalAndEncodeDeterministic(
		command,
		referenceFormat,
		mrc.actionEncoder,
	)
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.ExecuteRequestBuilder, TMetadata]{}, fmt.Errorf("failed to create command: %w", err)
	}

	inputRootReference, err := mrc.computer.createMerkleTreeFromChangeTrackingDirectory(mrc.context, mrc.environment, mrc.inputRootDirectory, mrc.directoryCreationParameters, mrc.directoryReaders, mrc.fileCreationParameters, mrc.patchedFiles)
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.ExecuteRequestBuilder, TMetadata]{}, fmt.Errorf("failed to create Merkle tree of root directory: %w", err)
	}

	action, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (protorecord.PayloadBuilder, error) {
		capturedCommand, err := createdCommand.Value.Capture(mrc.context, mrc.environment)
		if err != nil {
			return nil, err
		}
		return (&model_command_pb.ActionBuilder{}).
			SetCommandReference(patcher.AddDecodableReference(model_core.CopyDecodable(createdCommand, capturedCommand)).Build()).
			SetInputRootReference(inputRootReference.Merge(patcher)), nil
	})
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.ExecuteRequestBuilder, TMetadata]{}, fmt.Errorf("failed to create action: %w", err)
	}
	createdAction, err := model_core.MarshalAndEncodeDeterministic(action, referenceFormat, mrc.actionEncoder)
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.ExecuteRequestBuilder, TMetadata]{}, fmt.Errorf("failed to encode action: %w", err)
	}

	return model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (*model_analysis_pb.ExecuteRequestBuilder, error) {
		actionReference, err := patcher.CaptureAndAddDecodableReference(mrc.context, createdAction, mrc.environment)
		if err != nil {
			return nil, err
		}
		return (&model_analysis_pb.ExecuteRequestBuilder{}).
			SetPlatformPkixPublicKey(mrc.repoPlatform.Message.GetExecPkixPublicKey()).
			SetActionReference(actionReference.Build()).
			SetExecutionTimeout((&wellknown.DurationBuilder{}).SetSeconds(300).Build()), nil
	})
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) IsDir(p *model_starlark.BarePath) (bool, error) {
	mrc.maybeGetDirectoryReaders()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return false, err
	}
	if mrc.directoryLoadOptions == nil {
		return false, evaluation.ErrMissingDependency
	}

	r := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(p, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		if errors.Is(err, errDirectoryDoesNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("cannot resolve %#v: %w", p.GetUNIXString(), err)
	}
	if r.gotScope {
		if r.TerminalName == nil {
			// No trailing filename, meaning the path corresponds to
			// the directory that we're in right now.
			return true, nil
		}

		d := r.stack.Peek()
		if err := d.maybeLoadContents(r.loadOptions); err != nil {
			return false, err
		}
		if _, ok := d.directories[*r.TerminalName]; ok {
			return true, nil
		}
		if _, ok := d.symlinks[*r.TerminalName]; ok {
			// TODO: Add support for following symbolic links
			// contained in the input root.
			return false, fmt.Errorf("path.is_dir(%#v) for symbolic links in the input root has not been implemented yet", p.GetUNIXString())
		}
		return false, nil
	}

	// Path resolves to a location that is not part of the input
	// root (e.g., a directory provided by the operating system or
	// stored in the home directory). Invoke "test -d" to check
	// whether it is a directory.
	executeRequest, err := mrc.newHostCommandExecuteRequest(
		[]string{"sh", "-c", shellquote.Join("test", "-d", p.GetUNIXString())},
		"/",
	)
	if err != nil {
		return false, err
	}
	actionResult := mrc.environment.GetActionResultValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.ActionResult_KeyBuilder{}).
				SetExecuteRequest(executeRequest.Message.Build()),
			executeRequest.Patcher,
		),
	)
	if !actionResult.IsSet() {
		return false, evaluation.ErrMissingDependency
	}
	return actionResult.Message.GetExitCode() == 0, nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) Readdir(p *model_starlark.BarePath) ([]path.Component, error) {
	mrc.maybeGetDirectoryReaders()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}
	if mrc.directoryLoadOptions == nil {
		return nil, evaluation.ErrMissingDependency
	}

	r := &changeTrackingDirectoryResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(p, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		if errors.Is(err, errDirectoryDoesNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot resolve %#v: %w", p.GetUNIXString(), err)
	}
	if r.gotScope {
		// TODO: Implement.
		return nil, fmt.Errorf("path.readdir(%#v) for paths in the input root has not been implemented yet", p.GetUNIXString())
	}

	// Path resolves to a location that is not part of the input
	// root (e.g., a directory provided by the operating system or
	// stored in the home directory). Invoke "ls -A" to obtain a
	// directory listing.
	//
	// Ideally we'd run "find . -depth 1 -print0", but that does not
	// return paths in sorted order. Sorting on our end leads to
	// unnecessary cache invalidation.
	mrc.maybeGetFileReader()
	if mrc.fileReader == nil {
		return nil, evaluation.ErrMissingDependency
	}
	executeRequest, err := mrc.newHostCommandExecuteRequest(
		[]string{"ls", "-A"},
		p.GetUNIXString(),
	)
	if err != nil {
		return nil, err
	}
	actionResult := mrc.environment.GetSuccessfulActionResultValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.SuccessfulActionResult_KeyBuilder{}).
				SetExecuteRequest(executeRequest.Message.Build()),
			executeRequest.Patcher,
		),
	)
	if !actionResult.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}

	// Extract filenames from the output of "ls".
	outputs, err := model_parser.MaybeDereference(mrc.context, mrc.directoryReaders.CommandOutputs, model_core.Nested(actionResult, actionResult.Message.GetOutputsReference()))
	if err != nil {
		return nil, fmt.Errorf("failed to obtain outputs from action result: %w", err)
	}
	stdout, err := model_command.ReadLogByName(mrc.context, mrc.fileReader, outputs, model_command.StdoutLogName, 1<<20)
	if err != nil {
		return nil, fmt.Errorf("failed to read standard output: %w", err)
	}
	var filenames []path.Component
	for filenameBytes := range bytes.SplitSeq(bytes.TrimSuffix(stdout, []byte{'\n'}), []byte{'\n'}) {
		filenameStr, valid := bytesToValidString(filenameBytes)
		if !valid {
			return nil, fmt.Errorf("invalid UTF-8 character sequences in filename %#v", filenameStr)
		}
		filename, ok := path.NewComponent(filenameStr)
		if !ok {
			return nil, fmt.Errorf("invalid filename %#v", filenameStr)
		}
		filenames = append(filenames, filename)
	}
	return filenames, nil
}

func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) Realpath(p *model_starlark.BarePath) (*model_starlark.BarePath, error) {
	mrc.maybeGetDirectoryReaders()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}
	if mrc.directoryLoadOptions == nil {
		return nil, evaluation.ErrMissingDependency
	}

	r := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(p, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", p.GetUNIXString(), err)
	}
	if r.gotScope {
		// Path resolves to a location inside the input root. As
		// resolution above did not traverse any symbolic links,
		// the path is already canonical, unless the final
		// component is a symbolic link.
		//
		// TODO: Add support for following symbolic links
		// contained in the input root.
		if r.TerminalName != nil {
			if _, ok := r.stack.Peek().symlinks[*r.TerminalName]; ok {
				return nil, fmt.Errorf("path.realpath(%#v) for symbolic links in the input root has not been implemented yet", p.GetUNIXString())
			}
		}
		return p, nil
	}

	// Path resolves to a location that is not part of the input
	// root (e.g., a file provided by the operating system or stored
	// in the home directory). Invoke "realpath" to resolve it.
	mrc.maybeGetFileReader()
	if mrc.fileReader == nil {
		return nil, evaluation.ErrMissingDependency
	}
	executeRequest, err := mrc.newHostCommandExecuteRequest(
		[]string{"realpath", "--", p.GetUNIXString()},
		path.EmptyBuilder.GetUNIXString(),
	)
	if err != nil {
		return nil, err
	}
	actionResult := mrc.environment.GetSuccessfulActionResultValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.SuccessfulActionResult_KeyBuilder{}).
				SetExecuteRequest(executeRequest.Message.Build()),
			executeRequest.Patcher,
		),
	)
	if !actionResult.IsSet() {
		return nil, evaluation.ErrMissingDependency
	}

	// Capture the standard output of "realpath" and trim the
	// trailing newline character that it adds.
	outputs, err := model_parser.MaybeDereference(mrc.context, mrc.directoryReaders.CommandOutputs, model_core.Nested(actionResult, actionResult.Message.GetOutputsReference()))
	if err != nil {
		return nil, fmt.Errorf("failed to obtain outputs from action result: %w", err)
	}
	stdout, err := model_command.ReadLogByName(mrc.context, mrc.fileReader, outputs, model_command.StdoutLogName, 1<<20)
	if err != nil {
		return nil, fmt.Errorf("failed to read standard output: %w", err)
	}
	stdoutStr := strings.TrimSuffix(string(stdout), "\n")
	var resolver model_starlark.PathResolver
	if err := path.Resolve(
		path.UNIXFormat.NewParser(stdoutStr),
		path.NewAbsoluteScopeWalker(&resolver),
	); err != nil {
		return nil, fmt.Errorf("failed to resolve path %#v: %w", stdoutStr, err)
	}
	return resolver.CurrentPath, nil
}

// externalRepoAddingPathUnpackerInto is a decorator for
// UnpackerInto[*model_starlark.BarePath] that checks whether paths
// refer to ones belonging to external repositories. If they do, it
// ensures that the repo belonging to that path is added to the input
// root.
type externalRepoAddingPathUnpackerInto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	context *moduleOrRepositoryContext[TReference, TMetadata]
	base    unpack.UnpackerInto[*model_starlark.BarePath]
}

func (ui *externalRepoAddingPathUnpackerInto[TReference, TMetadata]) maybeAddExternalRepo(bp *model_starlark.BarePath) error {
	mrc := ui.context
	if components := bp.GetRelativeTo(mrc.externalPath); len(components) >= 1 {
		return mrc.maybeAddExternalRepo(components[0])
	}
	return nil
}

func (ui *externalRepoAddingPathUnpackerInto[TReference, TMetadata]) UnpackInto(thread *eval.Thread, v eval.Value, dst **model_starlark.BarePath) error {
	if err := ui.base.UnpackInto(thread, v, dst); err != nil {
		return err
	}
	return ui.maybeAddExternalRepo(*dst)
}

func (ui *externalRepoAddingPathUnpackerInto[TReference, TMetadata]) Canonicalize(thread *eval.Thread, v eval.Value) (eval.Value, error) {
	var bp *model_starlark.BarePath
	if err := ui.UnpackInto(thread, v, &bp); err != nil {
		return nil, err
	}
	if err := ui.maybeAddExternalRepo(bp); err != nil {
		return nil, err
	}
	return eval.String(bp.GetUNIXString()), nil
}

func (ui *externalRepoAddingPathUnpackerInto[TReference, TMetadata]) GetConcatenationOperator() syntax.Token {
	return ui.base.GetConcatenationOperator()
}

// relativizeSymlinks is a post-processing pass that can be applied
// against the repo contents to eliminate any symbolic links that have
// absolute targets, or are relative and for which we can't trivially
// determine they don't escape the repo.
//
// This post-processing is necessary to ensure that the FileProperties
// function can expand symbolic links without depending on the stable
// input root path, or files stored on the host file system of the repo
// platform workers.
func (mrc *moduleOrRepositoryContext[TReference, TMetadata]) relativizeSymlinks(maximumEscapementLevels uint32) error {
	mrc.maybeGetDirectoryCreationParameters()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return err
	}
	if mrc.directoryLoadOptions == nil {
		return evaluation.ErrMissingDependency
	}

	dStack := util.NewNonEmptyStack(mrc.inputRootDirectory)
	var dPath *path.Trace
	for _, component := range mrc.subdirectoryComponents {
		var ok bool
		d, ok := dStack.Peek().directories[component]
		if !ok {
			return nil
		}
		dStack.Push(d)
		dPath = dPath.Append(component)
	}

	sr := changeTrackingDirectorySymlinksRelativizer[TReference, TMetadata]{
		context:                       mrc.context,
		environment:                   mrc.environment,
		directoryLoadOptions:          mrc.directoryLoadOptions,
		virtualRootScopeWalkerFactory: mrc.virtualRootScopeWalkerFactory,
	}
	return sr.relativizeSymlinksRecursively(dStack, dPath, maximumEscapementLevels)
}

func (c *baseComputer[TReference, TMetadata]) fetchModuleExtensionRepo(ctx context.Context, canonicalRepo label.CanonicalRepo, apparentRepo label.ApparentRepo, e RepoEnvironment[TReference, TMetadata], starlarkValueEncoders *StarlarkValueEncoders[TReference]) (PatchedRepoValue[TMetadata], error) {
	// Obtain the definition of the declared repo.
	repoValue := e.GetModuleExtensionRepoValue((&model_analysis_pb.ModuleExtensionRepo_KeyBuilder{}).
		SetCanonicalRepo(canonicalRepo.String()))
	if !repoValue.IsSet() {
		return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	repo := repoValue.Message.GetDefinition()
	if !repo.IsSet() {
		return PatchedRepoValue[TMetadata]{}, errors.New("no repo definition present")
	}
	return c.fetchRepo(
		ctx,
		canonicalRepo,
		apparentRepo,
		model_core.Nested(repoValue, repo),
		e,
		starlarkValueEncoders,
	)
}

type repositoryContext[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	moduleOrRepositoryContext *moduleOrRepositoryContext[TReference, TMetadata]
	canonicalRepo             label.CanonicalRepo
	originalName              label.ApparentRepo
	rootRepoComponent         path.Component
	attrs                     eval.Value
}

var (
	_ eval.Value    = (*repositoryContext[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ eval.HasAttrs = (*repositoryContext[object.LocalReference, model_core.ReferenceMetadata])(nil)
)

// Repr writes the representation of the value.
func (repositoryContext[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<repository_ctx>")
	return nil
}

func (repositoryContext[TReference, TMetadata]) Type() string {
	return "repository_ctx"
}

func (repositoryContext[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (rc *repositoryContext[TReference, TMetadata]) Attr(thread *eval.Thread, name string) (eval.Value, error) {
	mrc := rc.moduleOrRepositoryContext
	switch name {
	// Fields shared with module_ctx.
	case "download":
		return eval.NewBuiltin("repository_ctx.download", mrc.doDownload), nil
	case "download_and_extract":
		return eval.NewBuiltin("repository_ctx.download_and_extract", mrc.doDownloadAndExtract), nil
	case "execute":
		return eval.NewBuiltin("repository_ctx.execute", mrc.doExecute), nil
	case "extract":
		return eval.NewBuiltin("repository_ctx.extract", mrc.doExtract), nil
	case "file":
		return eval.NewBuiltin("repository_ctx.file", mrc.doFile), nil
	case "getenv":
		return eval.NewBuiltin("repository_ctx.getenv", mrc.doGetenv), nil
	case "os":
		mrc.maybeGetRepoPlatform()
		if !mrc.repoPlatform.IsSet() {
			return nil, evaluation.ErrMissingDependency
		}
		return newRepositoryOS[TReference, TMetadata](thread, mrc.repoPlatform.Message)
	case "path":
		return eval.NewBuiltin("repository_ctx.path", mrc.doPath), nil
	case "read":
		return eval.NewBuiltin("repository_ctx.read", mrc.doRead), nil
	case "report_progress":
		return eval.NewBuiltin("repository_ctx.report_progress", mrc.doReportProgress), nil
	case "watch":
		return eval.NewBuiltin("repository_ctx.watch", mrc.doWatch), nil
	case "which":
		return eval.NewBuiltin("repository_ctx.which", mrc.doWhich), nil

	// Fields specific to repository_ctx.
	case "attr":
		return rc.attrs, nil
	case "delete":
		return eval.NewBuiltin("repository_ctx.delete", rc.doDelete), nil
	case "name":
		return eval.String(rc.canonicalRepo.String()), nil
	case "original_name":
		return eval.String(rc.originalName.String()), nil
	case "patch":
		return eval.NewBuiltin("repository_ctx.patch", rc.doPatch), nil
	case "rename":
		return eval.NewBuiltin("repository_ctx.rename", rc.doRename), nil
	case "repo_metadata":
		return eval.NewBuiltin("repository_ctx.repo_metadata", rc.doRepoMetadata), nil
	case "symlink":
		return eval.NewBuiltin("repository_ctx.symlink", rc.doSymlink), nil
	case "template":
		return eval.NewBuiltin("repository_ctx.template", rc.doTemplate), nil
	case "watch_tree":
		return eval.NewBuiltin("repository_ctx.watch_tree", mrc.doWatch), nil
	case "workspace_root":
		if err := mrc.maybeGetStableInputRootPath(); err != nil {
			return nil, err
		}
		if err := mrc.maybeAddExternalRepo(rc.rootRepoComponent); err != nil {
			return nil, err
		}
		return model_starlark.NewPath(mrc.externalPath.Append(rc.rootRepoComponent), mrc), nil
	}
	return nil, eval.NoSuchAttrError{Value: rc, Name: name}
}

func (repositoryContext[TReference, TMetadata]) AttrNames(*eval.Thread) ([]string, error) {
	return []string{
		"attr",
		"delete",
		"download_and_extract",
		"download",
		"execute",
		"extract",
		"file",
		"getenv",
		"name",
		"original_name",
		"os",
		"patch",
		"path",
		"read",
		"rename",
		"repo_metadata",
		"report_progress",
		"symlink",
		"template",
		"watch",
		"watch_tree",
		"which",
		"workspace_root",
	}, nil
}

func (rc *repositoryContext[TReference, TMetadata]) doRename(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc := rc.moduleOrRepositoryContext
	mrc.maybeGetDirectoryReaders()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}
	if mrc.directoryLoadOptions == nil {
		return nil, evaluation.ErrMissingDependency
	}

	var src, dst *model_starlark.BarePath
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"src", unpack.Bind(&src, mrc.pathUnpackerInto),
		"dst", unpack.Bind(&dst, mrc.pathUnpackerInto),
	); err != nil {
		return nil, err
	}

	// Look up the file, directory or symbolic link to rename.
	srcResolver := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(src, mrc.virtualRootScopeWalkerFactory.New(srcResolver)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", src.GetUNIXString(), err)
	}
	if !srcResolver.gotScope || srcResolver.TerminalName == nil {
		return nil, fmt.Errorf("%#v does not resolve to a location inside the repository", src.GetUNIXString())
	}
	srcDirectory, srcName := srcResolver.stack.Peek(), *srcResolver.TerminalName
	if err := srcDirectory.maybeLoadContents(mrc.directoryLoadOptions); err != nil {
		return nil, err
	}
	srcChildDirectory, isDirectory := srcDirectory.directories[srcName]
	srcFile, isFile := srcDirectory.files[srcName]
	srcSymlink, isSymlink := srcDirectory.symlinks[srcName]
	if !isDirectory && !isFile && !isSymlink {
		return nil, fmt.Errorf("%#v does not exist", src.GetUNIXString())
	}

	// Remove it from its original location before resolving the
	// destination, so that parent directories of the destination
	// that are created don't end up inside of it.
	delete(srcDirectory.directories, srcName)
	delete(srcDirectory.files, srcName)
	delete(srcDirectory.symlinks, srcName)

	dstResolver := &changeTrackingDirectoryNewFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(dst, mrc.virtualRootScopeWalkerFactory.New(dstResolver)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", dst.GetUNIXString(), err)
	}
	if dstResolver.TerminalName == nil {
		return nil, fmt.Errorf("%#v does not resolve to a file", dst.GetUNIXString())
	}
	dstDirectory, dstName := dstResolver.stack.Peek(), *dstResolver.TerminalName
	if err := dstDirectory.maybeLoadContents(mrc.directoryLoadOptions); err != nil {
		return nil, err
	}
	if _, ok := dstDirectory.directories[dstName]; ok {
		return nil, fmt.Errorf("%#v already exists", dst.GetUNIXString())
	}
	if _, ok := dstDirectory.files[dstName]; ok {
		return nil, fmt.Errorf("%#v already exists", dst.GetUNIXString())
	}
	if _, ok := dstDirectory.symlinks[dstName]; ok {
		return nil, fmt.Errorf("%#v already exists", dst.GetUNIXString())
	}

	switch {
	case isDirectory:
		dstDirectory.setDirectorySimple(dstName, srcChildDirectory)
	case isFile:
		dstDirectory.setFileSimple(dstName, srcFile)
	default:
		dstDirectory.setSymlinkSimple(dstName, srcSymlink)
	}
	return eval.None, nil
}

func (*repositoryContext[TReference, TMetadata]) doRepoMetadata(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	reproducible := false
	var attrsForReproducibility eval.Value = eval.None
	if len(args.Positional) > 0 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want 0", b.Name(), len(args.Positional))
	}
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"reproducible?", unpack.Bind(&reproducible, unpack.Bool),
		"attrs_for_reproducibility?", unpack.Bind(&attrsForReproducibility, unpack.Any),
	); err != nil {
		return nil, err
	}

	// Bazel uses this metadata to determine whether the contents
	// of repos may be cached across workspaces, and to amend
	// attributes to make them reproducible. In Bonanza the
	// contents of repos are always cached, and the value returned
	// by the implementation function is ignored.
	return eval.None, nil
}

func (rc *repositoryContext[TReference, TMetadata]) doDelete(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc := rc.moduleOrRepositoryContext
	mrc.maybeGetDirectoryCreationParameters()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}
	if mrc.directoryLoadOptions == nil {
		return nil, evaluation.ErrMissingDependency
	}

	var filePath *model_starlark.BarePath
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"path", unpack.Bind(&filePath, mrc.pathUnpackerInto),
	); err != nil {
		return nil, err
	}

	r := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(filePath, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		if errors.Is(err, errDirectoryDoesNotExist) {
			return eval.Bool(false), nil
		}
		return nil, fmt.Errorf("cannot resolve %#v: %w", filePath.GetUNIXString(), err)
	}
	if r.TerminalName == nil {
		return nil, fmt.Errorf("%#v does not resolve to a file", filePath.GetUNIXString())
	}

	d := r.stack.Peek()
	if err := d.maybeLoadContents(mrc.directoryLoadOptions); err != nil {
		return nil, err
	}

	if _, ok := d.directories[*r.TerminalName]; ok {
		delete(d.directories, *r.TerminalName)
		return eval.Bool(true), nil
	}
	if _, ok := d.files[*r.TerminalName]; ok {
		delete(d.files, *r.TerminalName)
		return eval.Bool(true), nil
	}
	if _, ok := d.symlinks[*r.TerminalName]; ok {
		delete(d.symlinks, *r.TerminalName)
		return eval.Bool(true), nil
	}
	return eval.Bool(false), nil
}

func (rc *repositoryContext[TReference, TMetadata]) doPatch(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc := rc.moduleOrRepositoryContext
	mrc.maybeGetDirectoryCreationParameters()
	mrc.maybeGetFileReader()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}
	if err := mrc.maybeInitializePatchedFiles(); err != nil {
		return nil, err
	}
	if mrc.directoryLoadOptions == nil || mrc.fileReader == nil {
		return nil, evaluation.ErrMissingDependency
	}

	var patchFile *model_starlark.BarePath
	var strip int
	var watchPatch string = "auto"
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"patch_file", unpack.Bind(&patchFile, mrc.pathUnpackerInto),
		"strip?", unpack.Bind(&strip, unpack.Int[int]()),
		"watch_patch?", unpack.Bind(&watchPatch, unpack.String),
	); err != nil {
		return nil, err
	}

	// Resolve patch file from the stable root directory.
	r := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(patchFile, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		if errors.Is(err, errDirectoryDoesNotExist) {
			return eval.Bool(false), nil
		}
		return nil, fmt.Errorf("cannot resolve %#v: %w", patchFile.GetUNIXString(), err)
	}
	trackedPatchFile, err := r.getFile()
	if err != nil {
		return nil, fmt.Errorf("%#v does not resolve to a file: %w", patchFile.GetUNIXString(), err)
	}

	// Resolve patch module directory as the "root" directory.
	repoDirectory, err := mrc.resolveRepoDirectory()
	if err != nil {
		return nil, err
	}

	// Apply the patch to the current repository.
	err = applyPatch(
		mrc.context,
		repoDirectory,
		mrc.directoryLoadOptions,
		strip,
		mrc.fileReader,
		func() (io.Reader, error) {
			return trackedPatchFile.contents.openRead(mrc.context, mrc.fileReader, mrc.patchedFiles)
		},
		mrc.patchedFiles,
		mrc.patchedFilesWriter,
		/* ignoreModuleFile = */ false,
	)
	if err != nil {
		return nil, fmt.Errorf("cannot apply patch %q: %w", patchFile.GetUNIXString(), err)
	}
	return eval.None, nil
}

func (rc *repositoryContext[TReference, TMetadata]) doSymlink(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc := rc.moduleOrRepositoryContext
	mrc.maybeGetDirectoryCreationParameters()
	if err := mrc.maybeGetStableInputRootPath(); err != nil {
		return nil, err
	}
	if mrc.directoryLoadOptions == nil {
		return nil, evaluation.ErrMissingDependency
	}

	var target *model_starlark.BarePath
	var linkName *model_starlark.BarePath
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"target", unpack.Bind(&target, mrc.pathUnpackerInto),
		"link_name", unpack.Bind(&linkName, mrc.pathUnpackerInto),
	); err != nil {
		return nil, err
	}

	// Resolve path at which symlink needs
	// to be created.
	r := &changeTrackingDirectoryNewFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(linkName, mrc.virtualRootScopeWalkerFactory.New(r)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", linkName.GetUNIXString(), err)
	}
	if r.TerminalName == nil {
		return nil, fmt.Errorf("%#v does not resolve to a file", linkName.GetUNIXString())
	}

	// Create symbolic link node.
	d := r.stack.Peek()
	if err := d.setSymlink(mrc.directoryLoadOptions, *r.TerminalName, target); err != nil {
		return nil, err
	}
	return eval.None, nil
}

func (rc *repositoryContext[TReference, TMetadata]) doTemplate(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	mrc := rc.moduleOrRepositoryContext
	mrc.maybeGetDirectoryCreationParameters()
	mrc.maybeGetFileReader()
	stableInputRootPathError := mrc.maybeGetStableInputRootPath()
	if mrc.directoryCreationParameters == nil || mrc.fileReader == nil {
		return nil, evaluation.ErrMissingDependency
	}
	if stableInputRootPathError != nil {
		return nil, stableInputRootPathError
	}

	if len(args.Positional) > 4 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 4", b.Name(), len(args.Positional))
	}
	var filePath *model_starlark.BarePath
	var templatePath *model_starlark.BarePath
	var substitutions map[string][]byte
	executable := true
	var watchTemplate string
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"path", unpack.Bind(&filePath, mrc.pathUnpackerInto),
		"template", unpack.Bind(&templatePath, mrc.pathUnpackerInto),
		"substitutions?", unpack.Bind(&substitutions, unpack.Dict(unpack.String, unpack.Bytes)),
		"executable?", unpack.Bind(&executable, unpack.Bool),
		"watch_template?", unpack.Bind(&watchTemplate, unpack.String),
	); err != nil {
		return nil, err
	}

	needles := make([][]byte, 0, len(substitutions))
	replacements := make([][]byte, 0, len(substitutions))
	for _, needle := range slices.Sorted(maps.Keys(substitutions)) {
		needles = append(needles, []byte(needle))
		replacements = append(replacements, substitutions[needle])
	}
	searchAndReplacer, err := search.NewMultiSearchAndReplacer(needles)
	if err != nil {
		return nil, fmt.Errorf("invalid substitution keys: %w", err)
	}

	// Load the template file.
	templateFileResolver := &changeTrackingDirectoryExistingFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(templatePath, mrc.virtualRootScopeWalkerFactory.New(templateFileResolver)); err != nil {
		return nil, fmt.Errorf("cannot resolve template %#v: %w", templatePath.GetUNIXString(), err)
	}
	f, err := templateFileResolver.getFile()
	if err != nil {
		return nil, fmt.Errorf("cannot get file for template %#v: %w", templatePath.GetUNIXString(), err)
	}
	templateFile, err := f.contents.openRead(
		mrc.context,
		mrc.fileReader,
		mrc.patchedFiles,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to open template %#v: %w", templatePath.GetUNIXString(), err)
	}

	outputFileResolver := &changeTrackingDirectoryNewFileResolver[TReference, TMetadata]{
		loadOptions: mrc.directoryLoadOptions,
		stack:       util.NewNonEmptyStack(mrc.inputRootDirectory),
	}
	if err := path.Resolve(filePath, mrc.virtualRootScopeWalkerFactory.New(outputFileResolver)); err != nil {
		return nil, fmt.Errorf("cannot resolve %#v: %w", filePath.GetUNIXString(), err)
	}
	if outputFileResolver.TerminalName == nil {
		return nil, fmt.Errorf("%#v does not resolve to a file", filePath.GetUNIXString())
	}

	if err := mrc.maybeInitializePatchedFiles(); err != nil {
		return nil, err
	}

	// Perform substitutions.
	patchedFileOffsetBytes := mrc.patchedFilesWriter.GetOffsetBytes()
	if err := searchAndReplacer.SearchAndReplace(mrc.patchedFilesWriter, bufio.NewReader(templateFile), replacements); err != nil {
		return nil, fmt.Errorf("failed to write to file at %#v: %w", filePath.GetUNIXString(), err)
	}

	if err := outputFileResolver.stack.Peek().setFile(
		mrc.directoryLoadOptions,
		*outputFileResolver.TerminalName,
		&changeTrackingFile[TReference, TMetadata]{
			isExecutable: executable,
			contents: patchedFileContents[TReference, TMetadata]{
				offsetBytes: patchedFileOffsetBytes,
				sizeBytes:   mrc.patchedFilesWriter.GetOffsetBytes() - patchedFileOffsetBytes,
			},
		},
	); err != nil {
		return nil, err
	}

	return eval.None, nil
}

func (c *baseComputer[TReference, TMetadata]) fetchRepo(ctx context.Context, canonicalRepo label.CanonicalRepo, apparentRepo label.ApparentRepo, repo model_core.Message[model_starlark_pb.Repo_DefinitionView, TReference], e RepoEnvironment[TReference, TMetadata], starlarkValueEncoders *StarlarkValueEncoders[TReference]) (PatchedRepoValue[TMetadata], error) {
	valueReaders := &starlarkValueEncoders.Readers
	// Obtain the definition of the repository rule used by the repo.
	rootModuleValue := e.GetRootModuleValue(&model_analysis_pb.RootModule_KeyBuilder{})
	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	repoPlatform := e.GetRegisteredRepoPlatformValue(&model_analysis_pb.RegisteredRepoPlatform_KeyBuilder{})
	repositoryRuleDefinition, err := getRepositoryRuleDefinition(e, repo.Message.GetRepositoryRuleIdentifier())
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}
	if !repositoryRuleDefinition.IsSet() || !allBuiltinsModulesNames.IsSet() || !repoPlatform.IsSet() || !rootModuleValue.IsSet() {
		return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	rootModuleName, err := label.NewModule(rootModuleValue.Message.GetRootModuleName())
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}
	rootRepo := rootModuleName.ToModuleInstance(nil).GetBareCanonicalRepo()
	rootPackage := rootRepo.GetRootPackage()

	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, allBuiltinsModulesNames.Message.GetBuiltinsModuleNames().ToSlice())
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}
	implementation, repositoryRuleAttrs, err := c.decodeRepositoryRule(thread, repositoryRuleDefinition)
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}
	attrs := map[string]any{
		"name": eval.String(canonicalRepo.String()),
	}

	var errIter error
	attrValues := maps.Collect(
		model_starlark.AllStructFields(
			ctx,
			valueReaders.ListView,
			model_core.Nested(repo, repo.Message.GetAttrValues()),
			&errIter,
		),
	)
	if errIter != nil {
		return PatchedRepoValue[TMetadata]{}, errIter
	}

	for _, publicAttr := range repositoryRuleAttrs.Public {
		if value, ok := attrValues[publicAttr.Name]; ok {
			decodedValue, err := model_starlark.DecodeValue[TReference, TMetadata](
				thread, value,
				/* currentIdentifier = */ nil,
			)
			if err != nil {
				return PatchedRepoValue[TMetadata]{}, err
			}

			// Determine the attribute type, so that the provided value can be canonicalized.
			canonicalizer := publicAttr.AttrType.GetCanonicalizer(rootPackage)
			canonicalizedValue, err := canonicalizer.Canonicalize(thread, decodedValue)
			if err != nil {
				return PatchedRepoValue[TMetadata]{}, fmt.Errorf("canonicalize attribute %#v: %w", publicAttr.Name, err)
			}
			attrs[publicAttr.Name] = canonicalizedValue
			delete(attrValues, publicAttr.Name)
		} else if d := publicAttr.Default; d != nil {
			attrs[publicAttr.Name] = d
		} else {
			return PatchedRepoValue[TMetadata]{}, fmt.Errorf("missing value for mandatory attribute %#v", publicAttr.Name)
		}
	}
	if len(attrValues) > 0 {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("unknown attribute %#v", slices.Min(slices.Collect(maps.Keys(attrValues))))
	}

	for name, value := range repositoryRuleAttrs.Private {
		attrs[name] = value
	}

	// Invoke the implementation function.
	subdirectoryComponents := []path.Component{
		model_starlark.ComponentExternal,
		path.MustNewComponent(canonicalRepo.String()),
	}
	mrc, err := c.newModuleOrRepositoryContext(ctx, e, subdirectoryComponents)
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}
	defer mrc.release()

	// These are needed at the end to create the directory Merkle tree.
	mrc.maybeGetDirectoryCreationParameters()
	mrc.maybeGetDirectoryReaders()
	mrc.maybeGetFileCreationParameters()

	_, err = eval.Call(thread, implementation, eval.Args{Positional: /* args = */ []eval.Value{
		&repositoryContext[TReference, TMetadata]{
			moduleOrRepositoryContext: mrc,
			canonicalRepo:             canonicalRepo,
			originalName:              apparentRepo,
			rootRepoComponent:         path.MustNewComponent(rootRepo.String()),
			attrs:                     model_starlark.NewStructFromDict[TReference, TMetadata](nil, attrs),
		},
	}, Named:/* kwargs = */ nil})
	if err != nil {
		var evalErr *eval.Error
		if !errors.Is(err, evaluation.ErrMissingDependency) && errors.As(err, &evalErr) {
			return PatchedRepoValue[TMetadata]{}, errors.New(evalErr.Backtrace())
		}
		return PatchedRepoValue[TMetadata]{}, err
	}

	if err := mrc.relativizeSymlinks(1); err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}

	// Capture the resulting external/${repo} directory.
	repoDirectory, err := mrc.resolveRepoDirectory()
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}

	if mrc.directoryCreationParameters == nil ||
		mrc.directoryReaders == nil ||
		mrc.fileCreationParameters == nil {
		return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	return c.returnRepoMerkleTree(
		ctx,
		e,
		repoDirectory,
		mrc.directoryCreationParameters,
		mrc.directoryReaders,
		mrc.fileCreationParameters,
		mrc.patchedFiles,
	)
}

func (*baseComputer[TReference, TMetadata]) createMerkleTreeFromChangeTrackingDirectory(
	ctx context.Context,
	e model_core.ObjectCapturer[TReference, TMetadata],
	rootDirectory *changeTrackingDirectory[TReference, TMetadata],
	directoryCreationParameters *model_filesystem.DirectoryCreationParameters,
	directoryReaders *DirectoryReaders[TReference],
	fileCreationParameters *model_filesystem.FileCreationParameters,
	patchedFiles io.ReaderAt,
) (model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.DirectoryReferenceView], TMetadata], error) {
	if reference := rootDirectory.unmodifiedDirectory.reference; reference.IsSet() {
		// Directory remained completely unmodified. Simply
		// return the original directory.
		return model_core.Patch(e, reference), nil
	}

	group, groupCtx := errgroup.WithContext(ctx)
	var createdRootDirectory model_filesystem.CreatedDirectory[TMetadata]
	group.Go(func() error {
		return model_filesystem.CreateDirectoryMerkleTree(
			groupCtx,
			semaphore.NewWeighted(1),
			group,
			directoryCreationParameters,
			&capturableChangeTrackingDirectory[TReference, TMetadata]{
				options: &capturableChangeTrackingDirectoryOptions[TReference, TMetadata]{
					context:                groupCtx,
					directoryEntriesReader: directoryReaders.DirectoryEntries,
					fileCreationParameters: fileCreationParameters,
					fileMerkleTreeCapturer: model_filesystem.NewSimpleFileMerkleTreeCapturer(e),
					patchedFiles:           patchedFiles,
					objectCapturer:         e,
				},
				directory: rootDirectory,
			},
			model_filesystem.NewSimpleDirectoryMerkleTreeCapturer(e),
			&createdRootDirectory,
		)
	})
	if err := group.Wait(); err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.DirectoryReferenceView], TMetadata]{}, err
	}

	// Store the root directory itself. We don't embed it into the
	// response, as that prevents it from being accessed separately.
	reference, err := createdRootDirectory.CaptureDirectoryReference(ctx, directoryCreationParameters, e)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.DirectoryReferenceView], TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(reference.Message.Build(), reference.Patcher), nil
}

func (c *baseComputer[TReference, TMetadata]) returnRepoMerkleTree(
	ctx context.Context,
	e model_core.ObjectCapturer[TReference, TMetadata],
	rootDirectory *changeTrackingDirectory[TReference, TMetadata],
	directoryCreationParameters *model_filesystem.DirectoryCreationParameters,
	directoryReaders *DirectoryReaders[TReference],
	fileCreationParameters *model_filesystem.FileCreationParameters,
	patchedFiles io.ReaderAt,
) (PatchedRepoValue[TMetadata], error) {
	rootDirectoryReference, err := c.createMerkleTreeFromChangeTrackingDirectory(ctx, e, rootDirectory, directoryCreationParameters, directoryReaders, fileCreationParameters, patchedFiles)
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.Repo_ValueBuilder{}).SetRootDirectoryReference(rootDirectoryReference.Message),
		rootDirectoryReference.Patcher,
	), nil
}

func (c *baseComputer[TReference, TMetadata]) ComputeRepoValue(ctx context.Context, key model_analysis_pb.Repo_KeyView, e RepoEnvironment[TReference, TMetadata]) (PatchedRepoValue[TMetadata], error) {
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)

	canonicalRepo, err := label.NewCanonicalRepo(key.GetCanonicalRepo())
	if err != nil {
		return PatchedRepoValue[TMetadata]{}, fmt.Errorf("invalid canonical repo: %w", err)
	}

	if !gotStarlarkValueEncoders {
		return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	if _, _, ok := canonicalRepo.GetModuleExtension(); ok {
		return c.fetchModuleExtensionRepo(ctx, canonicalRepo, canonicalRepo.GetModuleInstance().GetModule().ToApparentRepo(), e, starlarkValueEncoders)
	}

	moduleInstance := canonicalRepo.GetModuleInstance()
	if _, ok := moduleInstance.GetModuleVersion(); ok {
		// TODO: Check for multiple version overrides.
	} else {
		// See if this is one of the modules for which sources
		// are provided. If so, return a repo value immediately.
		// This allows any files contained within to be accessed
		// without processing MODULE.bazel. This prevents cyclic
		// dependencies.
		//
		// Check to see if the client overrode this module manually.
		moduleName := moduleInstance.GetModule().String()
		localOverride := e.GetModuleWithLocalOverrideRootDirectoryValue((&model_analysis_pb.ModuleWithLocalOverrideRootDirectory_KeyBuilder{}).
			SetModuleName(moduleName))
		if !localOverride.IsSet() {
			return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		if localOverrideRootDirectoryReference := localOverride.Message.GetRootDirectoryReference(); localOverrideRootDirectoryReference.IsSet() {
			// Found matching module.
			rootDirectoryReference := model_core.Patch(e, model_core.Nested(localOverride, localOverride.Message.GetRootDirectoryReference()))
			return model_core.NewPatchedMessage(
				(&model_analysis_pb.Repo_ValueBuilder{}).SetRootDirectoryReference(rootDirectoryReference.Message),
				rootDirectoryReference.Patcher,
			), nil
		}

		// Check to see if there is a MODULE.bazel override for this module.
		var singleVersionOverridePatchLabels, singleVersionOverridePatchCommands []string
		var singleVersionOverridePatchStrip int
		overrideDefinitionValue := e.GetModuleOverrideDefinitionValue((&model_analysis_pb.ModuleOverrideDefinition_KeyBuilder{}).
			SetModuleName(moduleName))
		if !overrideDefinitionValue.IsSet() {
			return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		if overrideDefinition := overrideDefinitionValue.Message.GetDefinition(); overrideDefinition.IsSet() {
			// Found the remote override
			override := overrideDefinition
			switch override.WhichKind() {
			case model_analysis_pb.ModuleOverride_Definition_RepositoryRule_case:
				return c.fetchRepo(
					ctx,
					canonicalRepo,
					canonicalRepo.GetModuleInstance().GetModule().ToApparentRepo(),
					model_core.Nested(overrideDefinitionValue, override.GetRepositoryRule()),
					e,
					starlarkValueEncoders,
				)
			case model_analysis_pb.ModuleOverride_Definition_SingleVersion_case:
				// Any version and registry provided to
				// single_version_override() have already
				// been taken into account while computing
				// the build list.
				singleVersionOverridePatchLabels = override.GetSingleVersion().GetPatchLabels().ToSlice()
				singleVersionOverridePatchCommands = override.GetSingleVersion().GetPatchCommands().ToSlice()
				singleVersionOverridePatchStrip = int(override.GetSingleVersion().GetPatchStrip())
			case model_analysis_pb.ModuleOverride_Definition_MultipleVersions_case:
				return PatchedRepoValue[TMetadata]{}, errors.New("module has a multiple version override, meaning that the module instance must contain a version number")
			default:
				return PatchedRepoValue[TMetadata]{}, errors.New("unknown module override type")
			}
		}

		// If a version of the module is selected as
		// part of the final build list, we can download
		// that exact version.
		moduleDefinitionValue := e.GetFinalBuildListModuleDefinitionValue((&model_analysis_pb.FinalBuildListModuleDefinition_KeyBuilder{}).
			SetModuleName(moduleName))
		if !moduleDefinitionValue.IsSet() {
			return PatchedRepoValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		if moduleDefinition := moduleDefinitionValue.Message.GetDefinition(); moduleDefinition.IsSet() {
			return c.fetchModuleFromRegistry(
				ctx,
				moduleInstance.GetModule(),
				moduleDefinition,
				e,
				singleVersionOverridePatchLabels,
				singleVersionOverridePatchCommands,
				singleVersionOverridePatchStrip,
			)
		}
	}

	return PatchedRepoValue[TMetadata]{}, errors.New("repo not found")
}
