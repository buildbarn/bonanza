package analysis

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/search"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem"
	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
)

type getStarlarkFilePropertiesEnvironment[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	model_core.ExistingObjectCapturer[TReference, TMetadata]

	DirectoryAccessParametersObjectGetter[TReference]
	FilePropertiesValueGetter[TReference]
	FileRootValueGetter[TReference, TMetadata]
}

func getStarlarkFileProperties[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](ctx context.Context, e getStarlarkFilePropertiesEnvironment[TReference, TMetadata], f model_core.Message[model_starlark_pb.FileView, TReference]) (model_core.Message[model_filesystem_pb.FilePropertiesView, TReference], error) {
	if !f.Message.IsSet() {
		return model_core.Message[model_filesystem_pb.FilePropertiesView, TReference]{}, errors.New("file not set")
	}

	directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
	patchedFile := model_core.Patch(e, f)
	targetOutput := e.GetFileRootValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.FileRoot_KeyBuilder{}).
				SetFile(patchedFile.Message).
				SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT),
			patchedFile.Patcher,
		),
	)
	if !gotDirectoryReaders || !targetOutput.IsSet() {
		return model_core.Message[model_filesystem_pb.FilePropertiesView, TReference]{}, evaluation.ErrMissingDependency
	}

	filePath, err := model_starlark.FileGetInputRootPath(f, nil)
	if err != nil {
		return model_core.Message[model_filesystem_pb.FilePropertiesView, TReference]{}, err
	}
	componentWalker := model_filesystem.NewDirectoryComponentWalker[TReference](
		ctx,
		directoryReaders.DirectoryEntries,
		func() (path.ComponentWalker, error) {
			return nil, errors.New("path resolution escapes input root")
		},
		model_core.Message[model_filesystem_pb.DirectoryReferenceView, TReference]{},
		[]model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference]{
			model_core.Nested(targetOutput, targetOutput.Message.GetRootDirectory()),
		},
	)
	if err := path.Resolve(
		path.UNIXFormat.NewParser(filePath),
		path.NewLoopDetectingScopeWalker(path.NewRelativeScopeWalker(componentWalker)),
	); err != nil {
		return model_core.Message[model_filesystem_pb.FilePropertiesView, TReference]{}, fmt.Errorf("failed to resolve path: %w", err)
	}
	fileProperties := componentWalker.GetCurrentFileProperties()
	if !fileProperties.IsSet() {
		return model_core.Message[model_filesystem_pb.FilePropertiesView, TReference]{}, errors.New("target output is a directory")
	}
	return fileProperties, nil
}

func getPackageOutputDirectoryComponents[TReference object.BasicReference](configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference], canonicalPackage label.CanonicalPackage, directoryLayout model_analysis_pb.DirectoryLayout) ([]path.Component, error) {
	var components []path.Component
	switch directoryLayout {
	case model_analysis_pb.DirectoryLayout_INPUT_ROOT:
		// TODO: Add more utility functions to pkg/label, so that we
		// don't need to call path.MustNewComponent() from here.
		configurationComponent, err := model_starlark.ConfigurationReferenceToComponent(configurationReference)
		if err != nil {
			return nil, err
		}
		components = append(
			components,
			model_starlark.ComponentBazelOut,
			path.MustNewComponent(configurationComponent),
			model_starlark.ComponentBin,
			model_starlark.ComponentExternal,
		)
	case model_analysis_pb.DirectoryLayout_RUNFILES:
	default:
		return nil, errors.New("unknown directory layout")
	}
	components = append(components, path.MustNewComponent(canonicalPackage.GetCanonicalRepo().String()))
	for packageComponent := range strings.FieldsFuncSeq(canonicalPackage.GetPackagePath(), func(r rune) bool { return r == '/' }) {
		components = append(components, path.MustNewComponent(packageComponent))
	}
	return components, nil
}

func fileGetPathInDirectoryLayout[TReference object.BasicReference](f model_core.Message[model_starlark_pb.FileView, TReference], directoryLayout model_analysis_pb.DirectoryLayout) (string, error) {
	switch directoryLayout {
	case model_analysis_pb.DirectoryLayout_INPUT_ROOT:
		return model_starlark.FileGetInputRootPath(f, nil)
	case model_analysis_pb.DirectoryLayout_RUNFILES:
		return model_starlark.FileGetRunfilesPath(f)
	default:
		return "", errors.New("unknown directory layout")
	}
}

type changeTrackingDirectorySymlinkFollowingResolver[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	loadOptions *changeTrackingDirectoryLoadOptions[TReference]

	stack util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]]
	file  *changeTrackingFile[TReference, TMetadata]
}

func (r *changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]) OnAbsolute() (path.ComponentWalker, error) {
	r.stack.PopAll()
	return r, nil
}

func (r *changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]) OnRelative() (path.ComponentWalker, error) {
	return r, nil
}

func (changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]) OnDriveLetter(driveLetter rune) (path.ComponentWalker, error) {
	return nil, errors.New("drive letters are not supported")
}

var errChangeTrackingDirectorySymlinkFollowingResolverFileNotFound = errors.New("file not found")

func (r *changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]) OnDirectory(name path.Component) (path.GotDirectoryOrSymlink, error) {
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
	if _, ok := d.files[name]; ok {
		return nil, errors.New("path resolves to a file, while a directory was expected")
	}
	if target, ok := d.symlinks[name]; ok {
		return path.GotSymlink{
			Parent: path.NewRelativeScopeWalker(r),
			Target: target,
		}, nil
	}
	return nil, errChangeTrackingDirectorySymlinkFollowingResolverFileNotFound
}

func (r *changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]) OnTerminal(name path.Component) (*path.GotSymlink, error) {
	d := r.stack.Peek()
	if err := d.maybeLoadContents(r.loadOptions); err != nil {
		return nil, err
	}

	if dChild, ok := d.directories[name]; ok {
		r.stack.Push(dChild)
		return nil, nil
	}
	if f, ok := d.files[name]; ok {
		r.file = f
		return nil, nil
	}
	if target, ok := d.symlinks[name]; ok {
		return &path.GotSymlink{
			Parent: path.NewRelativeScopeWalker(r),
			Target: target,
		}, nil
	}
	return nil, errChangeTrackingDirectorySymlinkFollowingResolverFileNotFound
}

func (r *changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]) OnUp() (path.ComponentWalker, error) {
	if _, ok := r.stack.PopSingle(); !ok {
		return nil, errors.New("path resolves to a location above the root directory")
	}
	return r, nil
}

// fileAndDependenciesCopierSource is used by instances of
// fileAndDependenciesCopier as a source for files that need to be
// copied into file roots. A source can either be a repo or the output
// root directory of a target action result.
type fileAndDependenciesCopierSource[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] interface {
	path.ComponentWalker
	clone() (fileAndDependenciesCopierSource[TReference, TMetadata], error)
	getCurrentFile() (*changeTrackingFile[TReference, TMetadata], error)
	mergeCurrentDirectoryInto(*changeTrackingDirectory[TReference, TMetadata]) error
	pushDirectory(name path.Component) error
	popDirectory() error
}

// fileAndDependenciesCopier is responsible for copying files out of
// repos or the output root directories of target action results to a
// new directory hierarchy. This is used to extract individual files
// out of repos or target action results (e.g., just "foo.o", even
// though a target action also yields a "foo.d").
type fileAndDependenciesCopier[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	loadOptions        *changeTrackingDirectoryLoadOptions[TReference]
	directoriesScanned map[*changeTrackingDirectory[TReference, TMetadata]]struct{}
}

func newFileAndDependenciesCopier[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	loadOptions *changeTrackingDirectoryLoadOptions[TReference],
) *fileAndDependenciesCopier[TReference, TMetadata] {
	return &fileAndDependenciesCopier[TReference, TMetadata]{
		loadOptions:        loadOptions,
		directoriesScanned: map[*changeTrackingDirectory[TReference, TMetadata]]struct{}{},
	}
}

// copyFileAndDependencies extracts a single file or directory from the
// output root directory and places it in a new directory hierarchy.
func (c *fileAndDependenciesCopier[TReference, TMetadata]) copyFileAndDependencies(
	source fileAndDependenciesCopierSource[TReference, TMetadata],
	trimmedOutputDirectories util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]],
	filePath path.Parser,
	fileType *model_starlark_pb.File_Owner_Type,
) error {
	symlinkRecordingComponentWalker := symlinkRecordingComponentWalker[TReference, TMetadata]{
		base:  source,
		stack: trimmedOutputDirectories,
	}
	if err := path.Resolve(
		filePath,
		path.NewLoopDetectingScopeWalker(
			path.NewRelativeScopeWalker(&symlinkRecordingComponentWalker),
		),
	); err != nil {
		return fmt.Errorf("failed to resolve path: %w", err)
	}

	// Resolving the file created all intermediate symbolic links.
	// Copy over the regular file or directory they point to as
	// well.
	file, err := source.getCurrentFile()
	if err != nil {
		return err
	}
	if file != nil {
		if fileType != nil && *fileType != model_starlark_pb.File_Owner_FILE {
			return fmt.Errorf("path %#v resolves to a file, while a directory was expected", filePath)
		}
		if err := symlinkRecordingComponentWalker.stack.Peek().setFile(
			c.loadOptions,
			*symlinkRecordingComponentWalker.terminalName,
			file,
		); err != nil {
			return err
		}
	} else {
		if fileType != nil && *fileType != model_starlark_pb.File_Owner_DIRECTORY {
			return fmt.Errorf("path %#v resolves to a directory, while a file was expected", filePath)
		}
		if err := c.copyDirectoryAndDependencies(
			source,
			&symlinkRecordingComponentWalker,
		); err != nil {
			return err
		}
	}
	return nil
}

// copyDirectoryAndDependencies is invoked by copyFileAndDependencies()
// to copy a directory from the target action output root into the new
// directory hierarchy. It also traverses the resulting directory to
// copy any files referenced via symbolic links contained within the
// directory.
func (c *fileAndDependenciesCopier[TReference, TMetadata]) copyDirectoryAndDependencies(
	source fileAndDependenciesCopierSource[TReference, TMetadata],
	trimmedOutputComponentWalker *symlinkRecordingComponentWalker[TReference, TMetadata],
) error {
	trimmedOutputDirectories := trimmedOutputComponentWalker.stack
	var newDirectory *changeTrackingDirectory[TReference, TMetadata]
	if terminalName := trimmedOutputComponentWalker.terminalName; terminalName == nil {
		// Symbolic link pointing to this directory contained a
		// trailing slash, meaning we're already within the
		// right directory.
		newDirectory = trimmedOutputDirectories.Peek()
	} else {
		// Symbolic link pointing to this directory did not
		// contain a trailing slash. This means the target
		// directory did not get created for us.
		var err error
		newDirectory, err = trimmedOutputComponentWalker.stack.Peek().getOrCreateDirectory(*trimmedOutputComponentWalker.terminalName)
		if err != nil {
			return err
		}
		trimmedOutputDirectories = trimmedOutputDirectories.Copy()
		trimmedOutputDirectories.Push(newDirectory)
	}
	if err := source.mergeCurrentDirectoryInto(newDirectory); err != nil {
		return err
	}
	return c.scanDirectoryDependencies(source, trimmedOutputDirectories, 0)
}

// scanDirectoryDependencies visits all symbolic links in a directory
// hierarchy and ensures their targets are copied over into the newly
// created directory hierarchy as well.
func (c *fileAndDependenciesCopier[TReference, TMetadata]) scanDirectoryDependencies(
	source fileAndDependenciesCopierSource[TReference, TMetadata],
	trimmedOutputDirectories util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]],
	maximumEscapementLevels uint32,
) error {
	// Prevent cyclic scanning of directories.
	trimmedOutputDirectory := trimmedOutputDirectories.Peek()
	if _, ok := c.directoriesScanned[trimmedOutputDirectory]; ok {
		return nil
	}
	c.directoriesScanned[trimmedOutputDirectory] = struct{}{}

	if trimmedOutputDirectory.maximumSymlinkEscapementLevelsAtMost(maximumEscapementLevels) {
		// This directory does not contain any symlinks that
		// escape the directory that was copied. This means that
		// there is no need to traverse it.
		return nil
	}

	if err := trimmedOutputDirectory.maybeLoadContents(c.loadOptions); err != nil {
		return err
	}

	for name, trimmedOutputChildDirectory := range trimmedOutputDirectory.directories {
		if err := source.pushDirectory(name); err != nil {
			return err
		}
		trimmedOutputDirectories.Push(trimmedOutputChildDirectory)
		if err := c.scanDirectoryDependencies(
			source,
			trimmedOutputDirectories,
			maximumEscapementLevels+1,
		); err != nil {
			return err
		}
		if err := source.popDirectory(); err != nil {
			return err
		}
		if _, ok := trimmedOutputDirectories.PopSingle(); !ok {
			panic("bad directory stack handling")
		}
	}

	for _, target := range trimmedOutputDirectory.symlinks {
		clonedSource, err := source.clone()
		if err != nil {
			return err
		}
		if err := c.copyFileAndDependencies(
			clonedSource,
			trimmedOutputDirectories.Copy(),
			target,
			/* fileType = */ nil,
		); err != nil {
			return err
		}
	}
	return nil
}

// targetActionFileAndDependenciesCopierSource can be used by
// fileAndDependenciesCopier to copy files out of the output root
// directory of a target action.
type targetActionFileAndDependenciesCopierSource[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]
}

func (s *targetActionFileAndDependenciesCopierSource[TReference, TMetadata]) clone() (fileAndDependenciesCopierSource[TReference, TMetadata], error) {
	return &targetActionFileAndDependenciesCopierSource[TReference, TMetadata]{
		changeTrackingDirectorySymlinkFollowingResolver: changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]{
			loadOptions: s.loadOptions,
			stack:       s.stack.Copy(),
		},
	}, nil
}

func (s *targetActionFileAndDependenciesCopierSource[TReference, TMetadata]) getCurrentFile() (*changeTrackingFile[TReference, TMetadata], error) {
	return s.file, nil
}

func (s *targetActionFileAndDependenciesCopierSource[TReference, TMetadata]) mergeCurrentDirectoryInto(target *changeTrackingDirectory[TReference, TMetadata]) error {
	return target.mergeDirectory(s.stack.Peek(), s.loadOptions)
}

func (s *targetActionFileAndDependenciesCopierSource[TReference, TMetadata]) pushDirectory(name path.Component) error {
	d := s.stack.Peek()
	if err := d.maybeLoadContents(s.loadOptions); err != nil {
		return err
	}
	s.stack.Push(d.directories[name])
	return nil
}

func (s *targetActionFileAndDependenciesCopierSource[TReference, TMetadata]) popDirectory() error {
	if _, ok := s.stack.PopSingle(); !ok {
		panic("calls to popDirectory() should match pushDirectory()")
	}
	return nil
}

// sourceFileAndDependenciesCopierSource can be used by
// fileAndDependenciesCopier to copy files out of one or more repos.
type sourceFileAndDependenciesCopierSource[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	reposFilePropertiesResolver[TReference, TMetadata]
	loadOptions *changeTrackingDirectoryLoadOptions[TReference]
}

func (s *sourceFileAndDependenciesCopierSource[TReference, TMetadata]) clone() (fileAndDependenciesCopierSource[TReference, TMetadata], error) {
	currentDirectories, err := s.currentRepo.GetCurrentDirectoriesStack()
	if err != nil {
		return nil, err
	}
	newSource := &sourceFileAndDependenciesCopierSource[TReference, TMetadata]{
		reposFilePropertiesResolver: reposFilePropertiesResolver[TReference, TMetadata]{
			context:          s.context,
			directoryReaders: s.directoryReaders,
			environment:      s.environment,
		},
		loadOptions: s.loadOptions,
	}
	newSource.currentRepo = model_filesystem.NewDirectoryComponentWalker[TReference](
		newSource.context,
		newSource.directoryReaders.DirectoryEntries,
		newSource.handleRepoOnUp,
		model_core.Message[model_filesystem_pb.DirectoryReferenceView, TReference]{},
		currentDirectories,
	)
	return newSource, nil
}

func (s *sourceFileAndDependenciesCopierSource[TReference, TMetadata]) getCurrentFile() (*changeTrackingFile[TReference, TMetadata], error) {
	if s.currentRepo == nil {
		return nil, nil
	}
	fileProperties := s.currentRepo.GetCurrentFileProperties()
	if !fileProperties.IsSet() {
		return nil, nil
	}
	return newChangeTrackingFileFromFileProperties[TReference, TMetadata](fileProperties)
}

func (s *sourceFileAndDependenciesCopierSource[TReference, TMetadata]) mergeCurrentDirectoryInto(target *changeTrackingDirectory[TReference, TMetadata]) error {
	if s.currentRepo == nil {
		return errors.New("not inside a repo")
	}
	// TODO: We should omit directories belonging to different packages.
	currentDirectory, err := s.currentRepo.GetCurrentDirectory()
	if err != nil {
		return err
	}
	return target.mergeDirectoryMessage(newUnmodifiedDirectoryFromContents(currentDirectory), s.loadOptions)
}

func (s *sourceFileAndDependenciesCopierSource[TReference, TMetadata]) pushDirectory(name path.Component) error {
	_, err := s.currentRepo.OnDirectory(name)
	return err
}

func (s *sourceFileAndDependenciesCopierSource[TReference, TMetadata]) popDirectory() error {
	_, err := s.currentRepo.OnUp()
	return err
}

func (baseComputer[TReference, TMetadata]) ComputeFileRootValue(ctx context.Context, key model_core.Message[model_analysis_pb.FileRoot_KeyView, TReference], e FileRootEnvironment[TReference, TMetadata]) (PatchedFileRootValue[TMetadata], error) {
	f := model_core.Nested(key, key.Message.GetFile())
	if !f.Message.IsSet() {
		return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("no file provided")
	}
	fileLabel, err := label.NewCanonicalLabel(f.Message.GetLabel())
	if err != nil {
		return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("invalid file label: %w", err)
	}

	if o := f.Message.GetOwner(); o.IsSet() {
		targetName, err := label.NewTargetName(o.GetTargetName())
		if err != nil {
			return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("invalid target name: %w", err)
		}

		variant := model_core.Nested(f, o.GetVariant())
		targetLabel := fileLabel.GetCanonicalPackage().AppendTargetName(targetName)
		patchedVariant := model_core.Patch(e, variant)
		output := e.GetTargetOutputValue(
			model_core.NewPatchedMessage(
				(&model_analysis_pb.TargetOutput_KeyBuilder{}).
					SetLabel(targetLabel.String()).
					SetVariant(patchedVariant.Message).
					SetPackageRelativePath(fileLabel.GetTargetName().String()),
				patchedVariant.Patcher,
			),
		)
		if !output.IsSet() {
			return PatchedFileRootValue[TMetadata]{}, evaluation.ErrMissingDependency
		}

		// TODO: Process output definitions using views.
		source := output.Message.GetDefinition()
		switch source.WhichSource() {
		case model_analysis_pb.TargetOutputDefinition_ActionId_case:
			directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
			directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
			patchedVariant := model_core.Patch(e, variant)
			targetActionResult := e.GetTargetActionResultValue(
				model_core.NewPatchedMessage(
					(&model_analysis_pb.TargetActionResult_KeyBuilder{}).
						SetId((&model_analysis_pb.TargetActionIdBuilder{}).
							SetLabel(targetLabel.String()).
							SetVariant(patchedVariant.Message).
							SetActionId(source.GetActionId()).Build()),
					patchedVariant.Patcher,
				),
			)
			if !gotDirectoryCreationParameters || !gotDirectoryReaders || !targetActionResult.IsSet() {
				return PatchedFileRootValue[TMetadata]{}, evaluation.ErrMissingDependency
			}

			// Target actions may emit multiple outputs, but
			// we should return a file root that only
			// contains a single output. Create a new
			// directory hierarchy that only contains a copy
			// of the file that was requested (and any
			// symlink targets).
			originalOutputRootDirectory := changeTrackingDirectory[TReference, TMetadata]{
				unmodifiedDirectory: newUnmodifiedDirectoryFromContents(model_core.Nested(targetActionResult, targetActionResult.Message.GetOutputRoot())),
			}
			filePath, err := model_starlark.FileGetInputRootPath(f, nil)
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}
			filePathParser := path.UNIXFormat.NewParser(filePath)
			loadOptions := &changeTrackingDirectoryLoadOptions[TReference]{
				context:                ctx,
				directoryEntriesReader: directoryReaders.DirectoryEntries,
			}
			trimmedOutputRootDirectory := &changeTrackingDirectory[TReference, TMetadata]{}
			copier := newFileAndDependenciesCopier[TReference, TMetadata](loadOptions)
			if err := copier.copyFileAndDependencies(
				&targetActionFileAndDependenciesCopierSource[TReference, TMetadata]{
					changeTrackingDirectorySymlinkFollowingResolver: changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]{
						loadOptions: loadOptions,
						stack:       util.NewNonEmptyStack(&originalOutputRootDirectory),
					},
				},
				util.NewNonEmptyStack(trimmedOutputRootDirectory),
				filePathParser,
				ptrTo(o.GetType()),
			); err != nil {
				if !errors.Is(err, errChangeTrackingDirectorySymlinkFollowingResolverFileNotFound) {
					return PatchedFileRootValue[TMetadata]{}, err
				}

				// Target action outputs contain one or
				// more symbolic links pointing to files
				// that were provided as inputs. Merge
				// the input root of the action with the
				// outputs and retry.
				//
				// We only try to do this when needed,
				// as it's only rarely the case that
				// such dependencies exist.
				patchedVariant := model_core.Patch(e, variant)
				targetActionInputRoot := e.GetTargetActionInputRootValue(
					model_core.NewPatchedMessage(
						(&model_analysis_pb.TargetActionInputRoot_KeyBuilder{}).
							SetId((&model_analysis_pb.TargetActionIdBuilder{}).
								SetLabel(targetLabel.String()).
								SetVariant(patchedVariant.Message).
								SetActionId(source.GetActionId()).Build()),
						patchedVariant.Patcher,
					),
				)
				if !targetActionInputRoot.IsSet() {
					return PatchedFileRootValue[TMetadata]{}, evaluation.ErrMissingDependency
				}
				if err := originalOutputRootDirectory.mergeDirectoryMessage(
					newUnmodifiedDirectoryFromReference(model_core.Nested(targetActionInputRoot, targetActionInputRoot.Message.GetInputRootReference())),
					loadOptions,
				); err != nil {
					return PatchedFileRootValue[TMetadata]{}, err
				}

				copier := newFileAndDependenciesCopier[TReference, TMetadata](loadOptions)
				trimmedOutputRootDirectory = &changeTrackingDirectory[TReference, TMetadata]{}
				if err = copier.copyFileAndDependencies(
					&targetActionFileAndDependenciesCopierSource[TReference, TMetadata]{
						changeTrackingDirectorySymlinkFollowingResolver: changeTrackingDirectorySymlinkFollowingResolver[TReference, TMetadata]{
							loadOptions: loadOptions,
							stack:       util.NewNonEmptyStack(&originalOutputRootDirectory),
						},
					},
					util.NewNonEmptyStack(trimmedOutputRootDirectory),
					filePathParser,
					ptrTo(o.GetType()),
				); err != nil {
					return PatchedFileRootValue[TMetadata]{}, err
				}
			}

			switch key.Message.GetDirectoryLayout() {
			case model_analysis_pb.DirectoryLayout_INPUT_ROOT:
				return createFileRootFromChangeTrackingDirectory(
					ctx,
					e,
					directoryReaders.DirectoryEntries,
					directoryCreationParameters,
					trimmedOutputRootDirectory,
				)
			case model_analysis_pb.DirectoryLayout_RUNFILES:
				// Merge the bazel-out/*/bin/external/*
				// directories into external/*.
				externalDirectory, err := trimmedOutputRootDirectory.getOrCreateDirectory(model_starlark.ComponentExternal)
				if err != nil {
					return PatchedFileRootValue[TMetadata]{}, err
				}
				if bazelOutDirectory, ok := trimmedOutputRootDirectory.directories[model_starlark.ComponentBazelOut]; ok {
					for configurationName, configurationDirectory := range bazelOutDirectory.directories {
						if binDirectory, ok := configurationDirectory.directories[model_starlark.ComponentBin]; ok {
							if configurationExternalDirectory, ok := binDirectory.directories[model_starlark.ComponentExternal]; ok {
								if err := externalDirectory.mergeDirectory(configurationExternalDirectory, loadOptions); err != nil {
									return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("failed to merge outputs of configuration %#v: %w", configurationName.String(), err)
								}
							}
						}
					}
				}

				// TODO: We still need to repair
				// symbolic links that point to source
				// files or files belonging to different
				// configurations.

				return createFileRootFromChangeTrackingDirectory(
					ctx,
					e,
					directoryReaders.DirectoryEntries,
					directoryCreationParameters,
					externalDirectory,
				)
			default:
				return PatchedFileRootValue[TMetadata]{}, errors.New("unknown directory layout")
			}

		case model_analysis_pb.TargetOutputDefinition_ExpandTemplate_case:
			directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
			fileCreationParameters, gotFileCreationParameters := e.GetFileCreationParametersObject(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
			fileReader, gotFileReader := e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
			if !gotDirectoryCreationParameters || !gotFileCreationParameters || !gotFileReader {
				return PatchedFileRootValue[TMetadata]{}, evaluation.ErrMissingDependency
			}

			// Look up template file.
			templateFileProperties, err := getStarlarkFileProperties(ctx, e, model_core.Nested(output, source.GetExpandTemplate().GetTemplate()))
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("failed to file properties of template: %w", err)
			}
			templateContentsEntry, err := model_filesystem.NewFileContentsEntry(model_core.Nested(templateFileProperties, templateFileProperties.Message.GetContents()))
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}

			// Create search and replacer for performing substitutions.
			substitutions := source.GetExpandTemplate().GetSubstitutions()
			needles := make([][]byte, 0, substitutions.Len())
			replacements := make([][]byte, 0, substitutions.Len())
			for substitution := range substitutions.Values() {
				needles = append(needles, substitution.GetNeedle())
				replacements = append(replacements, substitution.GetReplacement())
			}
			searchAndReplacer, err := search.NewMultiSearchAndReplacer(needles)
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("invalid substitution keys: %w", err)
			}

			// Perform substitutions and create a new Merkle tree
			// for the resulting output file.
			pipeReader, pipeWriter := io.Pipe()
			var outputFileContents model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TMetadata]
			group, groupCtx := errgroup.WithContext(ctx)
			group.Go(func() error {
				err := searchAndReplacer.SearchAndReplace(
					pipeWriter,
					bufio.NewReader(fileReader.FileOpenRead(groupCtx, templateContentsEntry, 0)),
					replacements,
				)
				pipeWriter.CloseWithError(err)
				return err
			})
			group.Go(func() error {
				var err error
				outputFileContents, err = model_filesystem.CreateFileMerkleTree(
					groupCtx,
					fileCreationParameters,
					fileCreationParameters.NewChunkingReader(pipeReader),
					model_filesystem.NewSimpleFileMerkleTreeCapturer(e),
				)
				pipeReader.CloseWithError(err)
				return err
			})
			if err := group.Wait(); err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}

			components, err := getPackageOutputDirectoryComponents(model_core.Nested(variant, variant.Message.GetConfigurationReference()), fileLabel.GetCanonicalPackage(), key.Message.GetDirectoryLayout())
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}

			// Place the output file in a directory structure.
			var createdDirectory model_filesystem.CreatedDirectory[TMetadata]
			group, groupCtx = errgroup.WithContext(ctx)
			group.Go(func() error {
				return model_filesystem.CreateDirectoryMerkleTree(
					groupCtx,
					semaphore.NewWeighted(1),
					group,
					directoryCreationParameters,
					&singleFileDirectory[TMetadata, TMetadata]{
						components:   append(components, fileLabel.GetTargetName().ToComponents()...),
						isExecutable: source.GetExpandTemplate().GetIsExecutable(),
						file:         model_filesystem.NewSimpleCapturableFile(outputFileContents),
					},
					model_filesystem.NewSimpleDirectoryMerkleTreeCapturer(e),
					&createdDirectory,
				)
			})
			if err := group.Wait(); err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}

			patcher := model_core.NewReferencePatcher[TMetadata]()
			value := &model_analysis_pb.FileRoot_ValueBuilder{}
			model_filesystem.SetCreatedDirectoryEntries(&createdDirectory, patcher, value.SetRootDirectory)
			return model_core.NewPatchedMessage(value, patcher), nil
		case model_analysis_pb.TargetOutputDefinition_StaticPackageDirectory_case:
			// Output file was already computed during configuration.
			// For example by calling ctx.actions.write() or
			// ctx.actions.symlink(target_path=...).
			//
			// Wrap the package directory to make it an input root.
			directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
			if !gotDirectoryCreationParameters {
				return PatchedFileRootValue[TMetadata]{}, evaluation.ErrMissingDependency
			}

			components, err := getPackageOutputDirectoryComponents(model_core.Nested(variant, variant.Message.GetConfigurationReference()), fileLabel.GetCanonicalPackage(), key.Message.GetDirectoryLayout())
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}

			staticDirectory, err := model_filesystem.NewCreatedDirectoryFromView(model_core.Nested(output, source.GetStaticPackageDirectory().GetElements()), e)
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}
			var createdDirectory model_filesystem.CreatedDirectory[TMetadata]
			group, groupCtx := errgroup.WithContext(ctx)
			group.Go(func() error {
				return model_filesystem.CreateDirectoryMerkleTree(
					groupCtx,
					semaphore.NewWeighted(1),
					group,
					directoryCreationParameters,
					&pathPrependingDirectory[TMetadata, TMetadata]{
						components: components,
						directory:  staticDirectory,
					},
					model_filesystem.NewSimpleDirectoryMerkleTreeCapturer(e),
					&createdDirectory,
				)
			})
			if err := group.Wait(); err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}

			patcher := model_core.NewReferencePatcher[TMetadata]()
			value := &model_analysis_pb.FileRoot_ValueBuilder{}
			model_filesystem.SetCreatedDirectoryEntries(&createdDirectory, patcher, value.SetRootDirectory)
			return model_core.NewPatchedMessage(value, patcher), nil
		case model_analysis_pb.TargetOutputDefinition_Symlink_case:
			// Symlink to another file. Obtain the root of
			// the target and add a symlink to it.
			directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
			directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
			symlinkTargetFile := model_core.Nested(output, source.GetSymlink().GetTarget())
			patchedSymlinkTargetFile := model_core.Patch(e, symlinkTargetFile)
			symlinkTarget := e.GetFileRootValue(
				model_core.NewPatchedMessage(
					(&model_analysis_pb.FileRoot_KeyBuilder{}).
						SetFile(patchedSymlinkTargetFile.Message).
						SetDirectoryLayout(key.Message.GetDirectoryLayout()),
					patchedSymlinkTargetFile.Patcher,
				),
			)
			if !gotDirectoryCreationParameters || !gotDirectoryReaders || !symlinkTarget.IsSet() {
				return PatchedFileRootValue[TMetadata]{}, evaluation.ErrMissingDependency
			}

			symlinkPath, err := fileGetPathInDirectoryLayout(f, key.Message.GetDirectoryLayout())
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}

			// Validate the type and properties of the target file.
			targetRootDirectory := model_core.Nested(symlinkTarget, symlinkTarget.Message.GetRootDirectory())
			targetPath, err := fileGetPathInDirectoryLayout(symlinkTargetFile, key.Message.GetDirectoryLayout())
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}
			targetResolver := model_filesystem.NewDirectoryComponentWalker[TReference](
				ctx,
				directoryReaders.DirectoryEntries,
				func() (path.ComponentWalker, error) {
					return nil, errors.New("path escapes the root directory")
				},
				model_core.Message[model_filesystem_pb.DirectoryReferenceView, TReference]{},
				[]model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference]{targetRootDirectory},
			)
			if err := path.Resolve(
				path.UNIXFormat.NewParser(targetPath),
				path.NewLoopDetectingScopeWalker(
					path.NewRelativeScopeWalker(targetResolver),
				),
			); err != nil {
				return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("cannot resolve %#v: %w", targetPath, err)
			}
			targetFileProperties := targetResolver.GetCurrentFileProperties()
			switch o.GetType() {
			case model_starlark_pb.File_Owner_FILE:
				if !targetFileProperties.IsSet() {
					return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("path %#v resolves to a directory, while a file was expected", targetPath)
				}
				if source.GetSymlink().GetIsExecutable() && !targetFileProperties.Message.GetIsExecutable() {
					return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("file at path %#v is not executable, even though it should be", targetPath)
				}
			case model_starlark_pb.File_Owner_DIRECTORY:
				if targetFileProperties.IsSet() {
					return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("path %#v resolves to a file, while a directory was expected", targetPath)
				}
			default:
				return PatchedFileRootValue[TMetadata]{}, errors.New("unknown file type")
			}

			// Make the target of the symlink relative to
			// the directory in which it is contained.
			// Remove leading components of the target that
			// are equal to those of the symlink's path.
			equalComponentsBytes := 0
			for i := 0; i < len(symlinkPath) && i < len(targetPath) && symlinkPath[i] == targetPath[i]; i++ {
				if symlinkPath[i] == '/' {
					equalComponentsBytes = i + 1
				}
			}
			relativeTargetPath := strings.Repeat("../", strings.Count(symlinkPath[equalComponentsBytes:], "/")) + targetPath[equalComponentsBytes:]

			// Return a file root containing both the target
			// and the symlink.
			var rootDirectory model_filesystem.MergedDirectory[TReference]
			rootDirectory.MergeDirectoryContents(targetRootDirectory)
			symlinkResolver := mergedDirectoryResolver[TReference]{
				directory: &rootDirectory,
			}
			if err := path.Resolve(
				path.UNIXFormat.NewParser(symlinkPath),
				path.NewRelativeScopeWalker(&symlinkResolver),
			); err != nil {
				return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("cannot resolve %#v: %w", symlinkPath, err)
			}
			if symlinkResolver.terminalName == nil {
				return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("%#v does not resolve to a file", symlinkPath)
			}
			if err := symlinkResolver.directory.AddSymlink(*symlinkResolver.terminalName, path.UNIXFormat.NewParser(relativeTargetPath)); err != nil {
				return PatchedFileRootValue[TMetadata]{}, fmt.Errorf("failed to create symlink at %#v: %w", symlinkPath, err)
			}

			createdRootDirectory, err := model_filesystem.CreateMergedDirectory(
				ctx,
				directoryReaders.DirectoryEntries,
				directoryCreationParameters,
				e,
				model_filesystem.MergeConflictPolicyError,
				&rootDirectory,
			)
			if err != nil {
				return PatchedFileRootValue[TMetadata]{}, err
			}
			patcher := model_core.NewReferencePatcher[TMetadata]()
			value := &model_analysis_pb.FileRoot_ValueBuilder{}
			model_filesystem.SetCreatedDirectoryEntries(&createdRootDirectory, patcher, value.SetRootDirectory)
			return model_core.NewPatchedMessage(value, patcher), nil
		default:
			return PatchedFileRootValue[TMetadata]{}, errors.New("unknown output source type")
		}
	}

	// File refers to a source file. Extract the source file from
	// the correct repo. If the source file is a symbolic link, keep
	// on following them until we reach a file. Create a directory
	// hierarchy that contains the resulting file and all of the
	// symbolic links that we encountered along the way.
	directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
	if !gotDirectoryCreationParameters || !gotDirectoryReaders {
		return PatchedFileRootValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	loadOptions := &changeTrackingDirectoryLoadOptions[TReference]{
		context:                ctx,
		directoryEntriesReader: directoryReaders.DirectoryEntries,
	}
	copier := newFileAndDependenciesCopier[TReference, TMetadata](loadOptions)
	var externalDirectory changeTrackingDirectory[TReference, TMetadata]
	if err := copier.copyFileAndDependencies(
		&sourceFileAndDependenciesCopierSource[TReference, TMetadata]{
			reposFilePropertiesResolver: reposFilePropertiesResolver[TReference, TMetadata]{
				context:          ctx,
				directoryReaders: directoryReaders,
				environment:      e,
			},
			loadOptions: loadOptions,
		},
		util.NewNonEmptyStack(&externalDirectory),
		path.UNIXFormat.NewParser(fileLabel.GetExternalRelativePath()),
		/* fileType = */ nil,
	); err != nil {
		return PatchedFileRootValue[TMetadata]{}, err
	}

	// Prepend "external" depending on whether this needs to go into
	// the input root or the runfiles directory.
	var rootDirectory *changeTrackingDirectory[TReference, TMetadata]
	switch key.Message.GetDirectoryLayout() {
	case model_analysis_pb.DirectoryLayout_INPUT_ROOT:
		rootDirectory = &changeTrackingDirectory[TReference, TMetadata]{
			directories: map[path.Component]*changeTrackingDirectory[TReference, TMetadata]{
				model_starlark.ComponentExternal: &externalDirectory,
			},
		}
	case model_analysis_pb.DirectoryLayout_RUNFILES:
		rootDirectory = &externalDirectory
	default:
		return PatchedFileRootValue[TMetadata]{}, errors.New("unknown directory layout")
	}
	return createFileRootFromChangeTrackingDirectory(
		ctx,
		e,
		directoryReaders.DirectoryEntries,
		directoryCreationParameters,
		rootDirectory,
	)
}

func createFileRootFromChangeTrackingDirectory[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	e FileRootEnvironment[TReference, TMetadata],
	directoryEntriesReader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]],
	directoryCreationParameters *model_filesystem.DirectoryCreationParameters,
	rootDirectory *changeTrackingDirectory[TReference, TMetadata],
) (PatchedFileRootValue[TMetadata], error) {
	group, groupCtx := errgroup.WithContext(ctx)
	var createdRootDirectory model_filesystem.CreatedDirectory[TMetadata]
	group.Go(func() error {
		return model_filesystem.CreateDirectoryMerkleTree[TMetadata, TMetadata](
			groupCtx,
			semaphore.NewWeighted(1),
			group,
			directoryCreationParameters,
			&capturableChangeTrackingDirectory[TReference, TMetadata]{
				options: &capturableChangeTrackingDirectoryOptions[TReference, TMetadata]{
					context:                ctx,
					directoryEntriesReader: directoryEntriesReader,
					objectCapturer:         e,
				},
				directory: rootDirectory,
			},
			model_filesystem.NewSimpleDirectoryMerkleTreeCapturer[TMetadata](e),
			&createdRootDirectory,
		)
	})
	if err := group.Wait(); err != nil {
		return PatchedFileRootValue[TMetadata]{}, err
	}

	patcher := model_core.NewReferencePatcher[TMetadata]()
	value := &model_analysis_pb.FileRoot_ValueBuilder{}
	model_filesystem.SetCreatedDirectoryEntries(&createdRootDirectory, patcher, value.SetRootDirectory)
	return model_core.NewPatchedMessage(value, patcher), nil
}

type pathPrependingDirectory[TDirectory, TFile model_core.ReferenceMetadata] struct {
	components []path.Component
	directory  *model_filesystem.CreatedDirectory[TDirectory]
}

func (pathPrependingDirectory[TDirectory, TFile]) Close() error {
	return nil
}

func (d *pathPrependingDirectory[TDirectory, TFile]) ReadDir() ([]filesystem.FileInfo, error) {
	return []filesystem.FileInfo{
		filesystem.NewFileInfo(d.components[0], filesystem.FileTypeDirectory, false),
	}, nil
}

func (pathPrependingDirectory[TDirectory, TFile]) Readlink(name path.Component) (path.Parser, error) {
	panic("path prepending directory never contains symlinks")
}

func (d *pathPrependingDirectory[TDirectory, TFile]) EnterCapturableDirectory(name path.Component) (*model_filesystem.CreatedDirectory[TDirectory], model_filesystem.CapturableDirectory[TDirectory, TFile], error) {
	if len(d.components) > 1 {
		return nil, &pathPrependingDirectory[TDirectory, TFile]{
			components: d.components[1:],
			directory:  d.directory,
		}, nil
	}
	return d.directory, nil, nil
}

func (pathPrependingDirectory[TDirectory, TFile]) OpenForFileMerkleTreeCreation(name path.Component) (model_filesystem.CapturableFile[TFile], error) {
	panic("path prepending directory never contains regular files")
}

// symlinkRecordingComponentWalker is a decorator for
// path.ComponentWalker that monitors the paths that are being
// traversed, and copies over any symbolic links that are encountered
// into another directory hierarchy.
//
// This implementation is used when FileRoot is called against a source
// file. Any symbolic links that are encountered should be followed, but
// also be captured so that they appear in input roots of actions.
type symlinkRecordingComponentWalker[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	base         path.ComponentWalker
	stack        util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]]
	terminalName *path.Component
}

func (cw *symlinkRecordingComponentWalker[TReference, TMetadata]) gotSymlink(name path.Component, r path.GotSymlink) (path.GotSymlink, error) {
	newBase, err := r.Parent.OnRelative()
	if err != nil {
		return path.GotSymlink{}, err
	}

	d := cw.stack.Peek()
	if err := d.setSymlink(nil, name, r.Target); err != nil {
		return path.GotSymlink{}, err
	}

	cw.base = newBase
	return path.GotSymlink{
		Parent: path.NewRelativeScopeWalker(cw),
		Target: r.Target,
	}, nil
}

func (cw *symlinkRecordingComponentWalker[TReference, TMetadata]) OnDirectory(name path.Component) (path.GotDirectoryOrSymlink, error) {
	result, err := cw.base.OnDirectory(name)
	if err != nil {
		return nil, err
	}
	switch r := result.(type) {
	case path.GotDirectory:
		if !r.IsReversible {
			return nil, errors.New("directory is not reversible, which this implementation assumes")
		}

		d := cw.stack.Peek()
		child, err := d.getOrCreateDirectory(name)
		if err != nil {
			return nil, err
		}
		cw.stack.Push(child)
		cw.base = r.Child

		return path.GotDirectory{
			Child:        cw,
			IsReversible: true,
		}, nil
	case path.GotSymlink:
		return cw.gotSymlink(name, r)
	default:
		panic("unexpected result type")
	}
}

func (cw *symlinkRecordingComponentWalker[TReference, TMetadata]) OnTerminal(name path.Component) (*path.GotSymlink, error) {
	result, err := cw.base.OnTerminal(name)
	if err != nil || result == nil {
		cw.terminalName = &name
		return result, err
	}
	newResult, err := cw.gotSymlink(name, *result)
	if err != nil {
		return nil, err
	}
	return &newResult, nil
}

func (cw *symlinkRecordingComponentWalker[TReference, TMetadata]) OnUp() (path.ComponentWalker, error) {
	parent, err := cw.base.OnUp()
	if err != nil {
		return nil, err
	}
	if _, ok := cw.stack.PopSingle(); !ok {
		return nil, errors.New("traversal escapes root directory")
	}
	cw.base = parent
	return cw, nil
}

// FileRootEnvironmentForTesting is used to generate mocks for unit
// testing BaseComputer.
type FileRootEnvironmentForTesting FileRootEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
