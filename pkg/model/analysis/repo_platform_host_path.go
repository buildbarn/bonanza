package analysis

import (
	"context"
	"errors"
	"fmt"
	go_path "path"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_command "bonanza.build/pkg/model/command"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
)

func (c *baseComputer[TReference, TMetadata]) ComputeRepoPlatformHostPathValue(ctx context.Context, key model_analysis_pb.RepoPlatformHostPath_KeyView, e RepoPlatformHostPathEnvironment[TReference, TMetadata]) (PatchedRepoPlatformHostPathValue[TMetadata], error) {
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	directoryCreationParametersMessage := e.GetDirectoryCreationParametersValue(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
	fileCreationParametersMessage := e.GetFileCreationParametersValue(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
	repoPlatform := e.GetRegisteredRepoPlatformValue(&model_analysis_pb.RegisteredRepoPlatform_KeyBuilder{})
	if !gotActionEncoders ||
		!gotDirectoryCreationParameters ||
		!directoryCreationParametersMessage.IsSet() ||
		!gotDirectoryReaders ||
		!fileCreationParametersMessage.IsSet() ||
		!repoPlatform.IsSet() {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	environment := map[string]string{}
	for environmentVariable := range repoPlatform.Message.GetRepositoryOsEnviron().Values() {
		if _, ok := environment[environmentVariable.GetName()]; !ok {
			environment[environmentVariable.GetName()] = environmentVariable.GetValue()
		}
	}
	referenceFormat := c.referenceFormat
	environmentVariableList, err := convertDictToEnvironmentVariableList(
		ctx,
		environment,
		actionEncoders.Encoder,
		referenceFormat,
		e,
	)
	if err != nil {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, err
	}

	// Request that the worker captures a given path by copying it
	// into its input root directory, using "cp -RH". Paths that do
	// not exist yield no output, as opposed to failing.
	const capturedFilename = "captured"
	outputPathPattern, err := model_command.PrependDirectoryToPathPattern(
		ctx,
		newActionBTreeOptions(actionEncoders.Encoder, referenceFormat, e),
		capturedFilename,
		model_command.NewPathPatternMatchingEverything[TMetadata](),
	)
	if err != nil {
		environmentVariableList.Discard()
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, err
	}
	command, err := buildCommand(
		ctx,
		actionEncoders.Encoder,
		referenceFormat,
		e,
		(&model_command_pb.CommandBuilder{}).
			SetWorkingDirectory((*path.Trace)(nil).GetUNIXString()),
		model_core.Nested(directoryCreationParametersMessage, directoryCreationParametersMessage.Message.GetDirectoryCreationParameters()),
		model_core.Nested(fileCreationParametersMessage, fileCreationParametersMessage.Message.GetFileCreationParameters()),
		newPlainArgumentList[TMetadata](
			"sh", "-c", `if [ -e "$1" ]; then exec cp -RH "$1" "$2"; fi`,
			"sh", key.GetAbsolutePath(), capturedFilename,
		),
		environmentVariableList,
		outputPathPattern,
	)
	if err != nil {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, err
	}
	createdCommand, err := model_core.MarshalAndEncodeDeterministic(
		command,
		referenceFormat,
		actionEncoders.Encoder,
	)
	if err != nil {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, fmt.Errorf("failed to create command: %w", err)
	}

	// We can assume that paths outside the input root do not
	// resolve to any location inside the input root. It should
	// therefore be fine to run these actions with an empty input
	// root.
	inputRootReference, err := c.createMerkleTreeFromChangeTrackingDirectory(
		ctx,
		e,
		&changeTrackingDirectory[TReference, TMetadata]{},
		directoryCreationParameters,
		directoryReaders,
		/* fileCreationParameters = */ nil,
		/* patchedFiles = */ nil,
	)
	if err != nil {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, fmt.Errorf("failed to create Merkle tree of root directory: %w", err)
	}

	action, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (protorecord.PayloadBuilder, error) {
		capturedCommand, err := createdCommand.Value.Capture(ctx, e)
		if err != nil {
			return nil, err
		}
		return (&model_command_pb.ActionBuilder{}).
			SetCommandReference(patcher.AddDecodableReference(model_core.CopyDecodable(createdCommand, capturedCommand)).Build()).
			SetInputRootReference(inputRootReference.Merge(patcher)), nil
	})
	if err != nil {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, fmt.Errorf("failed to create action: %w", err)
	}
	createdAction, err := model_core.MarshalAndEncodeDeterministic(action, referenceFormat, actionEncoders.Encoder)
	if err != nil {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, fmt.Errorf("failed to encode action: %w", err)
	}

	actionResultKey, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (*model_analysis_pb.SuccessfulActionResult_KeyBuilder, error) {
		actionReference, err := patcher.CaptureAndAddDecodableReference(ctx, createdAction, e)
		if err != nil {
			return nil, err
		}
		return (&model_analysis_pb.SuccessfulActionResult_KeyBuilder{}).
			SetExecuteRequest((&model_analysis_pb.ExecuteRequestBuilder{}).
				SetPlatformPkixPublicKey(repoPlatform.Message.GetExecPkixPublicKey()).
				SetActionReference(actionReference.Build()).
				SetExecutionTimeout((&wellknown.DurationBuilder{}).SetSeconds(600).Build()).Build()), nil
	})
	if err != nil {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, fmt.Errorf("failed to create action result key: %w", err)
	}
	actionResult := e.GetSuccessfulActionResultValue(actionResultKey)
	if !actionResult.IsSet() {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	outputs, err := model_parser.MaybeDereference(ctx, directoryReaders.CommandOutputs, model_core.Nested(actionResult, actionResult.Message.GetOutputsReference()))
	if err != nil {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, fmt.Errorf("failed to obtain outputs from action result: %w", err)
	}
	outputRoot := model_core.Nested(outputs, outputs.Message.GetOutputRoot())

	capturedComponent, ok := path.NewComponent(capturedFilename)
	if !ok {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, errors.New("invalid captured filename")
	}
	capturedNode, capturedDirectoryIndex, err := model_filesystem.DirectoryLookupNode(ctx, directoryReaders.DirectoryEntries, outputRoot, capturedComponent)
	if err != nil {
		return PatchedRepoPlatformHostPathValue[TMetadata]{}, fmt.Errorf("failed to look up captured path in output root: %w", err)
	}
	if !capturedNode.IsSet() {
		// The path does not exist.
		return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.RepoPlatformHostPath_ValueBuilder{}), nil
	}
	if capturedNode.Message.WhichKind() == model_filesystem_pb.DirectoryLeaf_Node_Directory_case {
		// The captured path is a directory. Check whether it
		// contains any more symlinks that point to locations
		// outside this directory. If so, invoke
		// RepoPlatformHostPath recursively.
		rootDirectory := changeTrackingDirectory[TReference, TMetadata]{
			unmodifiedDirectory: newUnmodifiedDirectoryFromChild(outputRoot, int(capturedDirectoryIndex)),
		}

		virtualRootScopeWalkerFactory, err := path.NewVirtualRootScopeWalkerFactory(path.UNIXFormat.NewParser(key.GetAbsolutePath()), nil)
		if err != nil {
			return PatchedRepoPlatformHostPathValue[TMetadata]{}, err
		}
		sr := changeTrackingDirectorySymlinksRelativizer[TReference, TMetadata]{
			context:     ctx,
			environment: e,
			directoryLoadOptions: &changeTrackingDirectoryLoadOptions[TReference]{
				context:                ctx,
				directoryEntriesReader: directoryReaders.DirectoryEntries,
			},
			virtualRootScopeWalkerFactory: virtualRootScopeWalkerFactory,
			rootPath:                      key.GetAbsolutePath(),
		}
		if err := sr.relativizeSymlinksRecursively(
			util.NewNonEmptyStack(&rootDirectory),
			/* dPath = */ nil,
			/* maximumEscapementLevels = */ 0,
		); err != nil {
			return PatchedRepoPlatformHostPathValue[TMetadata]{}, err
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
						objectCapturer:         e,
					},
					directory: &rootDirectory,
				},
				model_filesystem.NewSimpleDirectoryMerkleTreeCapturer(e),
				&createdRootDirectory,
			)
		})
		if err := group.Wait(); err != nil {
			return PatchedRepoPlatformHostPathValue[TMetadata]{}, err
		}

		patcher := model_core.NewReferencePatcher[TMetadata]()
		directory := &list_pb.ListBuilder[model_filesystem_pb.DirectoryEntryView]{}
		model_filesystem.SetCreatedDirectoryEntries(&createdRootDirectory, patcher, directory.SetElements)
		return model_core.NewPatchedMessage(
			(&model_analysis_pb.RepoPlatformHostPath_ValueBuilder{}).SetDirectory(directory.Build()),
			patcher,
		), nil
	}

	if capturedNode.Message.WhichKind() == model_filesystem_pb.DirectoryLeaf_Node_File_case {
		// The captured path is a regular file.
		patcher := model_core.NewReferencePatcher[TMetadata]()
		return model_core.NewPatchedMessage(
			(&model_analysis_pb.RepoPlatformHostPath_ValueBuilder{}).SetFile(
				model_core.EmbedView(
					patcher,
					model_core.Nested(capturedNode, capturedNode.Message.GetFile()),
					model_core.NewExistingObjectMetadataCreator(capturedNode.OutgoingReferences, e),
				),
			),
			patcher,
		), nil
	}

	return PatchedRepoPlatformHostPathValue[TMetadata]{}, errors.New("action did not capture host path")
}

type changeTrackingDirectoryNormalizingPathResolver[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	loadOptions *changeTrackingDirectoryLoadOptions[TReference]

	gotScope    bool
	directories util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]]
	components  []path.Component
}

func (r *changeTrackingDirectoryNormalizingPathResolver[TReference, TMetadata]) OnAbsolute() (path.ComponentWalker, error) {
	r.gotScope = true
	r.directories.PopAll()
	r.components = r.components[:0]
	return r, nil
}

func (r *changeTrackingDirectoryNormalizingPathResolver[TReference, TMetadata]) OnRelative() (path.ComponentWalker, error) {
	r.gotScope = true
	return r, nil
}

func (changeTrackingDirectoryNormalizingPathResolver[TReference, TMetadata]) OnDriveLetter(driveLetter rune) (path.ComponentWalker, error) {
	return nil, errors.New("drive letters are not supported")
}

func (changeTrackingDirectoryNormalizingPathResolver[TReference, TMetadata]) OnShare(server, share string) (path.ComponentWalker, error) {
	return nil, errors.New("shares are not supported")
}

func (r *changeTrackingDirectoryNormalizingPathResolver[TReference, TMetadata]) OnDirectory(name path.Component) (path.GotDirectoryOrSymlink, error) {
	d := r.directories.Peek()
	if err := d.maybeLoadContents(r.loadOptions); err != nil {
		return nil, err
	}

	if dChild, ok := d.directories[name]; ok {
		r.components = append(r.components, name)
		r.directories.Push(dChild)
		return path.GotDirectory{
			Child:        r,
			IsReversible: true,
		}, nil
	}

	return nil, fmt.Errorf("directory %#v does not exist", name.String())
}

func (r *changeTrackingDirectoryNormalizingPathResolver[TReference, TMetadata]) OnTerminal(name path.Component) (*path.GotSymlink, error) {
	d := r.directories.Peek()
	if err := d.maybeLoadContents(r.loadOptions); err != nil {
		return nil, err
	}
	r.components = append(r.components, name)
	return nil, nil
}

func (r *changeTrackingDirectoryNormalizingPathResolver[TReference, TMetadata]) OnUp() (path.ComponentWalker, error) {
	if _, ok := r.directories.PopSingle(); !ok {
		r.components = r.components[:len(r.components)-1]
		return nil, errors.New("path resolves to a location above the root directory")
	}
	return r, nil
}

// changeTrackingDirectorySymlinksRelativizer is a helper that is used
// by ComputeRepoPlatformHostPath() that recursively traverses a
// directory and replaces all symlinks to refer to relative paths, or
// replace them with the object that is referenced.
type changeTrackingDirectorySymlinksRelativizer[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	context                       context.Context
	environment                   RepoPlatformHostPathValueGetter[TReference]
	directoryLoadOptions          *changeTrackingDirectoryLoadOptions[TReference]
	virtualRootScopeWalkerFactory *path.VirtualRootScopeWalkerFactory

	// Absolute path of the root directory on the host. It must be
	// equal to the root path of virtualRootScopeWalkerFactory.
	rootPath string
}

// getSymlinkHostPath returns the absolute path on the host of the
// target of a symlink contained in directory dPath, relative to root
// directory rootPath. "." and ".." components are removed lexically.
//
// TODO: This differs from how the kernel resolves ".." components if
// the path contains symlinks to directories.
func getSymlinkHostPath(rootPath string, dPath *path.Trace, target path.Parser) (path.Parser, error) {
	targetBuilder, scopeWalker := path.EmptyBuilder.Join(path.VoidScopeWalker)
	if err := path.Resolve(target, scopeWalker); err != nil {
		return nil, err
	}
	targetPath := targetBuilder.GetUNIXString()
	if !go_path.IsAbs(targetPath) {
		targetPath = go_path.Join(rootPath, dPath.GetUNIXString(), targetPath)
	}
	return path.UNIXFormat.NewParser(go_path.Clean(targetPath)), nil
}

func (sr *changeTrackingDirectorySymlinksRelativizer[TReference, TMetadata]) relativizeSymlinksRecursively(dStack util.NonEmptyStack[*changeTrackingDirectory[TReference, TMetadata]], dPath *path.Trace, maximumEscapementLevels uint32) error {
	d := dStack.Peek()
	if d.maximumSymlinkEscapementLevelsAtMost(maximumEscapementLevels) {
		// This directory is guaranteed to not contain any symlinks
		// that escape beyond the maximum number of permitted levels.
		// There is no need to traverse it.
		return nil
	}

	if err := d.maybeLoadContents(sr.directoryLoadOptions); err != nil {
		return err
	}
	for name, target := range d.symlinks {
		escapementCounter := model_filesystem.NewEscapementCountingScopeWalker()
		if err := path.Resolve(target, escapementCounter); err != nil {
			return fmt.Errorf("failed to resolve symlink %#v %w", name.String(), err)
		}
		if levels := escapementCounter.GetLevels(); levels == nil || *levels > maximumEscapementLevels {
			// Target of this symlink is absolute or has too
			// many ".." components. Resolve it as an absolute
			// path, so that targets ascending above the root
			// directory are captured from the host.
			hostPath, err := getSymlinkHostPath(sr.rootPath, dPath, target)
			if err != nil {
				return fmt.Errorf("failed to resolve symlink %#v: %w", dPath.Append(name).GetUNIXString(), err)
			}
			r := changeTrackingDirectoryNormalizingPathResolver[TReference, TMetadata]{
				loadOptions: sr.directoryLoadOptions,
				directories: dStack.Copy(),
				components:  append([]path.Component(nil), dPath.ToList()...),
			}
			normalizedPath, scopeWalker := path.EmptyBuilder.Join(sr.virtualRootScopeWalkerFactory.New(&r))
			if err := path.Resolve(hostPath, scopeWalker); err != nil {
				return fmt.Errorf("failed to resolve symlink %#v: %w", dPath.Append(name).GetUNIXString(), err)
			}
			if r.gotScope {
				// Symlink points to a file that resides
				// inside the directory hierarchy.
				// Rewrite the target of the symlink to
				// be of shape "../../a/b/c".
				directoryComponents := dPath.ToList()
				targetComponents := r.components
				matchingCount := 0
				for matchingCount < len(directoryComponents) && matchingCount < len(targetComponents) && directoryComponents[matchingCount] == targetComponents[matchingCount] {
					matchingCount++
				}
				if matchingCount+int(maximumEscapementLevels) < len(directoryComponents) {
					// TODO: Copy files as well?
					return fmt.Errorf("Symlink %#v resolves to a path outside the repo", dPath.Append(name).GetUNIXString())
				}

				// Replace the symlink's target with a
				// relative path.
				// TODO: Any way we can cleanly implement this
				// on top of pkg/filesystem/path?
				dotDotsCount := len(directoryComponents) - matchingCount
				parts := make([]string, 0, dotDotsCount+len(targetComponents)-matchingCount)
				for i := 0; i < dotDotsCount; i++ {
					parts = append(parts, "..")
				}
				for _, component := range targetComponents[matchingCount:] {
					parts = append(parts, component.String())
				}
				d.symlinks[name] = path.UNIXFormat.NewParser(strings.Join(parts, "/"))
			} else {
				// Symlink points to a file that resides
				// outside the directory hierarchy,
				// meaning it refers to a file that is
				// part of the installation of the repo
				// platform worker. Ask the worker to
				// upload this file to storage, so that
				// we can replace the symlink with the
				// actual contents.
				replacement := sr.environment.GetRepoPlatformHostPathValue(
					(&model_analysis_pb.RepoPlatformHostPath_KeyBuilder{}).
						SetAbsolutePath(normalizedPath.GetUNIXString()),
				)
				if !replacement.IsSet() {
					// TODO: Only return this error at the
					// very end, so that capturing can be
					// performed in parallel.
					return evaluation.ErrMissingDependency
				}

				delete(d.symlinks, name)
				switch replacement.Message.WhichCapturedPath() {
				case model_analysis_pb.RepoPlatformHostPath_Value_CapturedPath_not_set_case:
					// The symlink is dangling. Leave it
					// removed.
				case model_analysis_pb.RepoPlatformHostPath_Value_File_case:
					f, err := newChangeTrackingFileFromFileProperties[TReference, TMetadata](model_core.Nested(replacement, replacement.Message.GetFile()))
					if err != nil {
						return err
					}
					d.setFileSimple(name, f)
				case model_analysis_pb.RepoPlatformHostPath_Value_Directory_case:
					d.setDirectorySimple(
						name,
						&changeTrackingDirectory[TReference, TMetadata]{
							unmodifiedDirectory: newUnmodifiedDirectoryFromContents(model_core.Nested(replacement, replacement.Message.GetDirectory().GetElements())),
						},
					)
				default:
					return errors.New("captured host path has an unknown type")
				}
			}
		}
	}

	for name, dChild := range d.directories {
		dStack.Push(dChild)
		if err := sr.relativizeSymlinksRecursively(dStack, dPath.Append(name), maximumEscapementLevels+1); err != nil {
			return err
		}
		if _, ok := dStack.PopSingle(); !ok {
			panic("should have popped previously pushed directory")
		}
	}
	return nil
}
