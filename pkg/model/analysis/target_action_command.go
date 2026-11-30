package analysis

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_command "bonanza.build/pkg/model/command"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/inlinedtree"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_format "bonanza.build/pkg/model/format"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
)

// splitArgsTemplate preprocesses format strings that are provided to
// Args.add*()'s format, format_each, and format_joined. These format
// strings are only permitted to contain zero or more "%%" directives,
// and exactly one "%s" directive. This means we can precompute strings
// to prepend and append to the observed values.
func splitArgsTemplate(template string) (string, string, error) {
	gotPercent := false
	gotPlaceholder := false
	var prefix strings.Builder
	var suffix strings.Builder
	for _, r := range template {
		if gotPercent {
			switch r {
			case '%':
				if gotPlaceholder {
					suffix.WriteByte('%')
				} else {
					prefix.WriteByte('%')
				}
			case 's':
				if gotPlaceholder {
					return "", "", errors.New("template contains multiple %s substitution placeholders")
				}
				gotPlaceholder = true
			default:
				return "", "", fmt.Errorf("unsupported conversion specifier %q", r)
			}
			gotPercent = false
		} else {
			switch r {
			case '%':
				gotPercent = true
			default:
				if gotPlaceholder {
					suffix.WriteRune(r)
				} else {
					prefix.WriteRune(r)
				}
			}
		}
	}
	if gotPercent {
		return "", "", errors.New("unterminated % directive")
	}
	if !gotPlaceholder {
		return "", "", errors.New("template contains no %s substitution placeholders")
	}
	return prefix.String(), suffix.String(), nil
}

// filesUnderDirectoryReporter is used by expandFileIfDirectory to
// recursively traverse a directory hierarchy and report all files
// contained within as a File object having a tree relative path.
type filesUnderDirectoryReporter[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	// Immutable fields.
	context          context.Context
	directoryReaders *DirectoryReaders[TReference]
	yield            func(*model_starlark.File[TReference, TMetadata]) bool
	directoryFile    *model_starlark.File[TReference, TMetadata]

	// Mutable fields.
	directoriesStack []model_core.Message[protorecord.Repeated[model_filesystem_pb.DirectoryEntryView], TReference]
}

func (r *filesUnderDirectoryReporter[TReference, TMetadata]) yieldFilesUnderCurrentDirectory(trace *path.Trace) (bool, error) {
	currentDirectory := r.directoriesStack[len(r.directoriesStack)-1]

	// Iterate over the contents of subdirectories in lockstep with
	// the nodes, as we traverse into all subdirectories.
	var errChildren error
	nextChild, stopChildren := iter.Pull2(model_filesystem.DirectoryAllChildren(r.context, r.directoryReaders.DirectoryEntries, currentDirectory, &errChildren))
	defer stopChildren()

	var errIter error
	for node := range model_filesystem.DirectoryAllNodes(
		r.context,
		r.directoryReaders.DirectoryEntries,
		currentDirectory,
		&errIter,
	) {
		name, ok := path.NewComponent(node.Message.GetName())
		if !ok {
			return false, fmt.Errorf("invalid name %#v for node under directory %#v", node.Message.GetName(), trace.GetUNIXString())
		}
		childTrace := trace.Append(name)

		switch node.Message.WhichKind() {
		case model_filesystem_pb.DirectoryEntry_Node_Directory_case:
			_, childDirectory, ok := nextChild()
			if !ok {
				if errChildren != nil {
					return false, fmt.Errorf("failed to get contents of directory %#v: %w", childTrace.GetUNIXString(), errChildren)
				}
				return false, fmt.Errorf("contents of directory %#v are missing", childTrace.GetUNIXString())
			}

			r.directoriesStack = append(r.directoriesStack, childDirectory)
			if shouldContinue, err := r.yieldFilesUnderCurrentDirectory(childTrace); !shouldContinue {
				return shouldContinue, err
			}
			r.directoriesStack = r.directoriesStack[:len(r.directoriesStack)-1]

		case model_filesystem_pb.DirectoryEntry_Node_File_case:
			if !r.yield(r.directoryFile.WithTreeRelativePath(childTrace)) {
				return false, nil
			}

		case model_filesystem_pb.DirectoryEntry_Node_Symlink_case:
			// To be consistent with how Bazel works, only
			// report symlinks if they refer to files. If
			// they refer to directories, we don't recurse
			// into them.
			directoryComponentWalker := model_filesystem.NewDirectoryComponentWalker(
				r.context,
				r.directoryReaders.DirectoryEntries,
				func() (path.ComponentWalker, error) {
					return nil, errors.New("path escapes the input root")
				},
				model_core.Message[model_filesystem_pb.DirectoryReferenceView, TReference]{},
				append([]model_core.Message[protorecord.Repeated[model_filesystem_pb.DirectoryEntryView], TReference](nil), r.directoriesStack...),
			)
			if err := path.Resolve(
				path.UNIXFormat.NewParser(node.Message.GetSymlink().GetTarget()),
				path.NewRelativeScopeWalker(directoryComponentWalker),
			); err != nil {
				return false, fmt.Errorf("failed to resolve symlink %#v: %w", childTrace.GetUNIXString(), err)
			}
			if directoryComponentWalker.GetCurrentFileProperties().IsSet() {
				if !r.yield(r.directoryFile.WithTreeRelativePath(childTrace)) {
					return false, nil
				}
			}
		}
	}
	if errIter != nil {
		return false, fmt.Errorf("failed to iterate directory %#v: %w", trace.GetUNIXString(), errIter)
	}
	return true, nil
}

type expandFileIfDirectoryEnvironment[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	model_core.ExistingObjectCapturer[TReference, TMetadata]

	FileRootValueGetter[TReference, TMetadata]
}

// expandFileIfDirectory checks whether a File provided to Args.add*()
// corresponds to a directory. If so, it expands it to a sequence of
// File objects corresponding to its children.
func expandFileIfDirectory[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	e expandFileIfDirectoryEnvironment[TReference, TMetadata],
	directoryReaders *DirectoryReaders[TReference],
	file *model_starlark.File[TReference, TMetadata],
	errOut *error,
) iter.Seq[*model_starlark.File[TReference, TMetadata]] {
	fileDefinition := file.GetDefinition()
	if o := fileDefinition.Message.GetOwner(); !o.IsSet() || o.GetType() != model_starlark_pb.File_Owner_DIRECTORY {
		return func(yield func(*model_starlark.File[TReference, TMetadata]) bool) {
			yield(file)
		}
	}

	// Obtain an input root that only contains the directory.
	patchedFile := model_core.Patch(e, fileDefinition)
	fileRoot := e.GetFileRootValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.FileRoot_KeyBuilder{}).
				SetFile(patchedFile.Message).
				SetDirectoryLayout(model_analysis_pb.DirectoryLayout_INPUT_ROOT),
			patchedFile.Patcher,
		),
	)
	if !fileRoot.IsSet() {
		*errOut = evaluation.ErrMissingDependency
		return func(yield func(*model_starlark.File[TReference, TMetadata]) bool) {}
	}

	// Traverse to the root of the directory for which files need to
	// be reported.
	directoryPath, err := model_starlark.FileGetInputRootPath(fileDefinition, nil)
	if err != nil {
		*errOut = err
		return func(yield func(*model_starlark.File[TReference, TMetadata]) bool) {}
	}
	directoryComponentWalker := model_filesystem.NewDirectoryComponentWalker(
		ctx,
		directoryReaders.DirectoryEntries,
		func() (path.ComponentWalker, error) {
			return nil, errors.New("path escapes the input root")
		},
		model_core.Message[model_filesystem_pb.DirectoryReferenceView, TReference]{},
		[]model_core.Message[protorecord.Repeated[model_filesystem_pb.DirectoryEntryView], TReference]{
			model_core.Nested(fileRoot, fileRoot.Message.GetRootDirectory()),
		},
	)
	if err := path.Resolve(
		path.UNIXFormat.NewParser(directoryPath),
		path.NewRelativeScopeWalker(directoryComponentWalker),
	); err != nil {
		*errOut = fmt.Errorf("failed to resolve directory %#v: %w", directoryPath, err)
		return func(yield func(*model_starlark.File[TReference, TMetadata]) bool) {}
	}
	if directoryComponentWalker.GetCurrentFileProperties().IsSet() {
		*errOut = fmt.Errorf("path %#v resolves to a file, even though it was expected to be a directory", directoryPath)
		return func(yield func(*model_starlark.File[TReference, TMetadata]) bool) {}
	}

	directoriesStack, err := directoryComponentWalker.GetCurrentDirectoriesStack()
	if err != nil {
		*errOut = err
		return func(yield func(*model_starlark.File[TReference, TMetadata]) bool) {}
	}

	return func(yield func(*model_starlark.File[TReference, TMetadata]) bool) {
		reporter := filesUnderDirectoryReporter[TReference, TMetadata]{
			context:          ctx,
			directoryReaders: directoryReaders,
			yield:            yield,
			directoryFile:    file,

			directoriesStack: directoriesStack,
		}
		if _, err := reporter.yieldFilesUnderCurrentDirectory(nil); err != nil {
			*errOut = err
		}
	}
}

func (c *baseComputer[TReference, TMetadata]) ComputeTargetActionCommandValue(ctx context.Context, key model_core.Message[model_analysis_pb.TargetActionCommand_KeyView, TReference], e TargetActionCommandEnvironment[TReference, TMetadata]) (PatchedTargetActionCommandValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)

	id := model_core.Nested(key, key.Message.GetId())
	if !id.Message.IsSet() {
		return PatchedTargetActionCommandValue[TMetadata]{}, errors.New("no target action identifier specified")
	}
	targetLabel, err := label.NewCanonicalLabel(id.Message.GetLabel())
	if err != nil {
		return PatchedTargetActionCommandValue[TMetadata]{}, fmt.Errorf("invalid target label: %w", err)
	}

	patchedID := model_core.Patch(e, id)
	action := e.GetTargetActionValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.TargetAction_KeyBuilder{}).
				SetId(patchedID.Message),
			patchedID.Patcher,
		),
	)
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	directoryCreationParametersMessage := e.GetDirectoryCreationParametersValue(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	directoryReaders, gotDirectoryReaders := e.GetDirectoryAccessParametersObject(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{})
	fileCreationParametersMessage := e.GetFileCreationParametersValue(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
	if !action.IsSet() ||
		!allBuiltinsModulesNames.IsSet() ||
		!gotActionEncoders ||
		!directoryCreationParametersMessage.IsSet() ||
		!gotDirectoryReaders ||
		!fileCreationParametersMessage.IsSet() {
		return PatchedTargetActionCommandValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	actionDefinition := action.Message.GetDefinition()
	if !actionDefinition.IsSet() {
		return PatchedTargetActionCommandValue[TMetadata]{}, errors.New("action definition missing")
	}

	// Construct the list of command line arguments.
	// TODO: Respect use_param_file().
	referenceFormat := c.referenceFormat
	argumentsBuilder, argumentsParentNodeComputer := newArgumentsBuilder(ctx, actionEncoders.Encoder, referenceFormat, e)

	if !gotAnalysisReaders || !gotStarlarkValueEncoders {
		return PatchedTargetActionCommandValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, allBuiltinsModulesNames.Message.GetBuiltinsModuleNames())
	if err != nil {
		return PatchedTargetActionCommandValue[TMetadata]{}, err
	}
	var errIterArgs error
	for argsView := range btree.AllLeaves(
		ctx,
		analysisReaders.Args,
		model_core.Nested(action, actionDefinition.GetArguments()),
		/* traverser = */ func(element model_core.Message[model_analysis_pb.ArgsListView, TReference]) (model_core_pb.DecodableReferenceView, error) {
			return element.Message.GetParent().GetReference(), nil
		},
		&errIterArgs,
	) {
		if argsView.Message.WhichLevel() != model_core_btree_pb.Node_Leaf_case {
			return PatchedTargetActionCommandValue[TMetadata]{}, errors.New("args entry is not a leaf")
		}
		var errIterAdd error
		for addView := range btree.AllLeaves(
			ctx,
			analysisReaders.ArgsAdd,
			model_core.Nested(argsView, argsView.Message.GetLeaf().GetAdds()),
			/* traverser = */ func(element model_core.Message[model_analysis_pb.ArgsAddListView, TReference]) (model_core_pb.DecodableReferenceView, error) {
				return element.Message.GetParent().GetReference(), nil
			},
			&errIterAdd,
		) {
			if addView.Message.WhichLevel() != model_core_btree_pb.Node_Leaf_case {
				return PatchedTargetActionCommandValue[TMetadata]{}, errors.New("args.add*() entry is not a leaf")
			}
			addLeaf := addView.Message.GetLeaf()

			values, err := model_starlark.DecodeValue[TReference, TMetadata](
				thread, model_core.Nested(addView, addLeaf.GetValues()),
				/* currentIdentifier = */ nil,
			)
			if err != nil {
				return PatchedTargetActionCommandValue[TMetadata]{}, err
			}
			var valuesIter iter.Seq[eval.Value]
			switch typedValues := values.(type) {
			case *model_starlark.Depset[TReference, TMetadata]:
				list, err := typedValues.ToList(thread)
				if err != nil {
					return PatchedTargetActionCommandValue[TMetadata]{}, err
				}
				valuesIter = slices.Values(list)
			case eval.List, eval.Tuple:
				list, err := eval.Elements(thread, typedValues)
				if err != nil {
					return PatchedTargetActionCommandValue[TMetadata]{}, err
				}
				valuesIter = slices.Values(list)
			default:
				return PatchedTargetActionCommandValue[TMetadata]{}, errors.New("args.add*() value is not a depset or list")
			}

			// Apply the following transformation steps:
			// https://bazel.build/rules/lib/builtins/Args#add_all

			// Step 1: Each directory File item is replaced by all
			// Files recursively contained in that directory.
			if addLeaf.GetExpandDirectories() {
				var expandedValues []eval.Value
				for v := range valuesIter {
					if f, ok := v.(*model_starlark.File[TReference, TMetadata]); ok {
						var errIter error
						for child := range expandFileIfDirectory(ctx, e, directoryReaders, f, &errIter) {
							expandedValues = append(expandedValues, child)
						}
						if errIter != nil {
							return PatchedTargetActionCommandValue[TMetadata]{}, errIter
						}
					} else {
						expandedValues = append(expandedValues, v)
					}
				}
				valuesIter = slices.Values(expandedValues)
			}

			// Step 2: If map_each is given, it is applied
			// to each item, and the resulting lists of
			// strings are concatenated to form the initial
			// argument list. Otherwise, the initial
			// argument list is the result of applying the
			// standard conversion to each item.
			var stringValues []string
			if mapEach := addLeaf.GetMapEach(); mapEach.IsSet() {
				mapEachFunc := model_starlark.DecodeFunction[TReference, TMetadata](model_core.Nested(addView, mapEach))

				// The map_each function is allowed to have
				// multiple shapes. If it has a single
				// parameter, it's only called with the File.
				// If it has two parameters, it is invoked
				// with a DirectoryExpander that can be used
				// to selectively perform expansion.
				mapEachFuncode, err := mapEachFunc.Funcode(thread)
				if err != nil {
					return PatchedTargetActionCommandValue[TMetadata]{}, fmt.Errorf("unable to determine number of parameters of map_each function: %w", err)
				}
				var mapEachFuncArgs []eval.Value
				switch mapEachFuncode.NumParams {
				case 1:
					mapEachFuncArgs = make([]eval.Value, 1)
				case 2:
					mapEachFuncArgs = make([]eval.Value, 2)
					mapEachFuncArgs[1] = &directoryExpander[TReference, TMetadata]{
						context:          ctx,
						environment:      e,
						directoryReaders: directoryReaders,
					}
				default:
					return PatchedTargetActionCommandValue[TMetadata]{}, errors.New("map_each function should have 1 or 2 parameters")
				}

				for v := range valuesIter {
					mapEachFuncArgs[0] = v
					returnValue, err := eval.Call(thread, mapEachFunc, eval.Args{Positional: mapEachFuncArgs})
					if err != nil {
						return PatchedTargetActionCommandValue[TMetadata]{}, formatStarlarkError(err)
					}
					var s []string
					if err := unpack.IfNotNone(unpack.Or([]unpack.UnpackerInto[[]string]{
						unpack.Singleton(unpack.String),
						unpack.List(unpack.String),
					})).UnpackInto(thread, returnValue, &s); err != nil {
						return PatchedTargetActionCommandValue[TMetadata]{}, fmt.Errorf("failed to unpack map function return value: %w", err)
					}
					stringValues = append(stringValues, s...)
				}
			} else {
				// No mapping function provided. Apply
				// standard conversion rules.
				for v := range valuesIter {
					var s string
					switch typedV := v.(type) {
					case eval.String, *eval.LargeString:
						s, _, err = eval.AsString(thread, typedV)
						if err != nil {
							return PatchedTargetActionCommandValue[TMetadata]{}, err
						}
					case *model_starlark.File[TReference, TMetadata]:
						s, err = model_starlark.FileGetInputRootPath(typedV.GetDefinition(), typedV.GetTreeRelativePath())
						if err != nil {
							return PatchedTargetActionCommandValue[TMetadata]{}, err
						}
					case model_starlark.Label[TReference, TMetadata]:
						s = typedV.GetLabel().String()
					default:
						return PatchedTargetActionCommandValue[TMetadata]{}, fmt.Errorf("argument value is of type %#v, while a string, File or Label were expected", typedV.Type())
					}
					stringValues = append(stringValues, s)
				}
			}

			if len(stringValues) == 0 && addLeaf.GetOmitIfEmpty() {
				continue
			}

			// Step 6 (early): Except in the case that the
			// list is empty and omit_if_empty is true,
			// start_with is inserted as the first argument,
			// if it is given.
			if addLeaf.HasStartWith() {
				startWith := addLeaf.GetStartWith()
				if err := argumentsBuilder.PushChild(
					model_core.NewSimplePatchedMessage[TMetadata](
						(&model_command_pb.ArgumentList_ElementBuilder{}).SetLeaf(startWith),
					),
				); err != nil {
					return PatchedTargetActionCommandValue[TMetadata]{}, err
				}
			}

			formatEach := addLeaf.GetFormatEach()
			formatEachPrefix, formatEachSuffix, err := splitArgsTemplate(formatEach)
			if err != nil {
				return PatchedTargetActionCommandValue[TMetadata]{}, fmt.Errorf("invalid value for args.add_*(format_each=%#v): %w", formatEach, err)
			}
			var seen map[string]struct{}
			if addLeaf.GetUniquify() {
				seen = make(map[string]struct{}, len(stringValues))
			}

			switch addLeaf.WhichStyle() {
			case model_analysis_pb.Args_Add_Separate_case:
				separate := addLeaf.GetSeparate()
				for _, v := range stringValues {
					// Step 4: If uniquify is true,
					// duplicate arguments are removed.
					// The first occurrence is the one
					// that remains.
					if seen != nil {
						if _, ok := seen[v]; ok {
							continue
						}
						seen[v] = struct{}{}
					}

					// Step 5: If a before_each string
					// is given, it is inserted as a new
					// argument before each existing
					// argument in the list.
					if separate.HasBeforeEach() {
						beforeEach := separate.GetBeforeEach()
						if err := argumentsBuilder.PushChild(
							model_core.NewSimplePatchedMessage[TMetadata](
								(&model_command_pb.ArgumentList_ElementBuilder{}).SetLeaf(beforeEach),
							),
						); err != nil {
							return PatchedTargetActionCommandValue[TMetadata]{}, err
						}
					}

					// Step 3: Each argument in the list
					// is formatted with format_each.
					if err := argumentsBuilder.PushChild(
						model_core.NewSimplePatchedMessage[TMetadata](
							(&model_command_pb.ArgumentList_ElementBuilder{}).SetLeaf(formatEachPrefix + v + formatEachSuffix),
						),
					); err != nil {
						return PatchedTargetActionCommandValue[TMetadata]{}, err
					}
				}

				// Step 6: Except in the case that the
				// list is empty and omit_if_empty is
				// true, terminate_with is inserted as
				// the last argument, if it is given.
				if separate.HasTerminateWith() {
					terminateWith := separate.GetTerminateWith()
					if err := argumentsBuilder.PushChild(
						model_core.NewSimplePatchedMessage[TMetadata](
							(&model_command_pb.ArgumentList_ElementBuilder{}).SetLeaf(terminateWith),
						),
					); err != nil {
						return PatchedTargetActionCommandValue[TMetadata]{}, err
					}
				}
			case model_analysis_pb.Args_Add_Joined_case:
				joined := addLeaf.GetJoined()
				formatJoined := joined.GetFormatJoined()
				formatJoinedPrefix, formatJoinedSuffix, err := splitArgsTemplate(formatJoined)
				if err != nil {
					return PatchedTargetActionCommandValue[TMetadata]{}, fmt.Errorf("invalid value for args.add_*(format_joined=%#v): %w", formatJoined, err)
				}
				joinWith := joined.GetJoinWith()
				var joinedValues strings.Builder
				joinedValues.WriteString(formatJoinedPrefix)

				for i, v := range stringValues {
					// Step 4: If uniquify is true,
					// duplicate arguments are removed.
					// The first occurrence is the one
					// that remains.
					if seen != nil {
						if _, ok := seen[v]; ok {
							continue
						}
						seen[v] = struct{}{}
					}

					if i > 0 {
						joinedValues.WriteString(joinWith)
					}

					// Step 3: Each argument in the list
					// is formatted with format_each.
					joinedValues.WriteString(formatEachPrefix)
					joinedValues.WriteString(v)
					joinedValues.WriteString(formatEachSuffix)
				}

				joinedValues.WriteString(formatJoinedSuffix)
				if err := argumentsBuilder.PushChild(
					model_core.NewSimplePatchedMessage[TMetadata](
						(&model_command_pb.ArgumentList_ElementBuilder{}).SetLeaf(joinedValues.String()),
					),
				); err != nil {
					return PatchedTargetActionCommandValue[TMetadata]{}, err
				}
			default:
				return PatchedTargetActionCommandValue[TMetadata]{}, errors.New("unknown args.add*() style")
			}
		}
		if errIterAdd != nil {
			return PatchedTargetActionCommandValue[TMetadata]{}, errIterAdd
		}
	}
	if errIterArgs != nil {
		return PatchedTargetActionCommandValue[TMetadata]{}, errIterArgs
	}
	argumentsList, err := argumentsBuilder.FinalizeList()
	if err != nil {
		return PatchedTargetActionCommandValue[TMetadata]{}, err
	}

	// TODO: This might need to reload the list if it's just a
	// single parent element constructed through MaybeMergeNodes().
	// TODO: Also respect use_default_shell_env.
	environmentVariablesPatcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	var environmentVariables []protorecord.Built[model_command_pb.EnvironmentVariableList_ElementView]
	createEnvironmentMetadata := model_core.NewExistingObjectMetadataCreator(action.OutgoingReferences, e)
	for variable := range actionDefinition.GetEnv().Values() {
		environmentVariables = append(environmentVariables, model_core.EmbedView(environmentVariablesPatcher, model_core.Nested(action, variable), createEnvironmentMetadata))
	}

	// The provided output path pattern is relative to the output
	// directory of the current configuration and package. Prepend
	// pathname components to make it relative to the input root.
	packageRelativeOutputPathPatternChildren, err := model_command.PathPatternGetChildren(
		ctx,
		actionEncoders.Readers.CommandPathPatternChildren,
		model_core.Nested(action, actionDefinition.GetOutputPathPattern()),
	)
	if err != nil {
		return PatchedTargetActionCommandValue[TMetadata]{}, err
	}
	outputPathPatternChildren := model_core.NewSimplePatchedMessage[TMetadata]((*model_command_pb.PathPattern_ChildrenBuilder)(nil))
	if packageRelativeOutputPathPatternChildren.IsSet() {
		children := &model_command_pb.PathPattern_ChildrenBuilder{}
		for child := range packageRelativeOutputPathPatternChildren.Message.GetChildren().Values() {
			children.AddChildren(model_core.Patch(e, model_core.Nested(packageRelativeOutputPathPatternChildren, child)).Merge(outputPathPatternChildren.Patcher))
		}
		outputPathPatternChildren.Message = children
	}
	// TODO: These objects are part of actions that are sent to
	// workers. Their size should be configured in the same way as
	// other objects belonging to actions.
	inlinedTreeOptions := inlinedtree.Options{
		ReferenceFormat:  c.referenceFormat,
		MaximumSizeBytes: 32 * 1024,
	}
	targetPackage := targetLabel.GetCanonicalPackage()
	packageComponents := strings.FieldsFunc(targetPackage.GetPackagePath(), func(r rune) bool { return r == '/' })
	for i := len(packageComponents) - 1; i >= 0; i-- {
		outputPathPatternChildren, err = model_command.PrependDirectoryToPathPatternChildren(
			ctx,
			packageComponents[i],
			outputPathPatternChildren,
			actionEncoders.Encoder,
			inlinedTreeOptions,
			e,
		)
		if err != nil {
			return PatchedTargetActionCommandValue[TMetadata]{}, err
		}
	}
	configurationReferenceComponent, err := model_starlark.ConfigurationReferenceToComponent(model_core.Nested(id, id.Message.GetVariant().GetConfigurationReference()))
	if err != nil {
		return PatchedTargetActionCommandValue[TMetadata]{}, err
	}
	for _, component := range []string{
		targetPackage.GetCanonicalRepo().String(),
		model_starlark.ComponentStrExternal,
		model_starlark.ComponentStrBin,
		configurationReferenceComponent,
		model_starlark.ComponentStrBazelOut,
	} {
		outputPathPatternChildren, err = model_command.PrependDirectoryToPathPatternChildren(
			ctx,
			component,
			outputPathPatternChildren,
			actionEncoders.Encoder,
			inlinedTreeOptions,
			e,
		)
		if err != nil {
			return PatchedTargetActionCommandValue[TMetadata]{}, err
		}
	}

	// Construct the command of the action.
	command, err := inlinedtree.Build(
		inlinedtree.CandidateList[*model_command_pb.CommandBuilder, TMetadata]{
			// Fields that should always be inlined into the
			// Command message.
			inlinedtree.AlwaysInline(
				model_core.NewReferenceMessagePatcher[TMetadata](),
				func(command model_core.PatchedMessage[*model_command_pb.CommandBuilder, TMetadata]) {
					command.Message.SetDirectoryCreationParameters(model_core.EmbedViewWithoutReferences(directoryCreationParametersMessage.Message.GetDirectoryCreationParameters()))
					command.Message.SetFileCreationParameters(model_core.EmbedViewWithoutReferences(fileCreationParametersMessage.Message.GetFileCreationParameters()))
					command.Message.SetWorkingDirectory((*path.Trace)(nil).GetUNIXString())
				},
			),
			// Fields that can be stored externally if needed.
			{
				ExternalMessage: argumentsList.ToMarshaler(model_format.MessageListMarshaler[*model_command_pb.ArgumentList_ElementBuilder]{}),
				Encoder:         actionEncoders.Encoder,
				ParentAppender: func(
					command model_core.PatchedMessage[*model_command_pb.CommandBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
				) error {
					arguments, err := btree.MaybeMergeNodes(
						argumentsList.Message,
						externalObject,
						command.Patcher,
						argumentsParentNodeComputer,
					)
					if err != nil {
						return err
					}
					for _, argument := range arguments {
						command.Message.AddArguments(argument.Build())
					}
					return nil
				},
			},
			inlinedtree.AlwaysInline(
				environmentVariablesPatcher,
				func(command model_core.PatchedMessage[*model_command_pb.CommandBuilder, TMetadata]) {
					// TODO: This should push out
					// the environment variables if
					// they get too big.
					for _, variable := range environmentVariables {
						command.Message.AddEnvironmentVariables(variable)
					}
				},
			),
			{
				ExternalMessage: model_command.PathPatternChildrenMarshaler(outputPathPatternChildren),
				Encoder:         actionEncoders.Encoder,
				ParentAppender: inlinedtree.Capturing(ctx, e, func(
					command model_core.PatchedMessage[*model_command_pb.CommandBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.MetadataEntry[TMetadata]],
				) {
					command.Message.SetOutputPathPattern(model_command.GetPathPatternWithChildren(
						outputPathPatternChildren,
						externalObject,
						command.Patcher,
					).Build())
				}),
			},
		},
		inlinedTreeOptions,
	)
	if err != nil {
		return PatchedTargetActionCommandValue[TMetadata]{}, err
	}
	createdCommand, err := model_core.MarshalAndEncodeDeterministic(
		command.ToMarshaler(model_format.Builder[*model_command_pb.CommandBuilder]{}),
		referenceFormat,
		actionEncoders.Encoder,
	)

	return model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (*model_analysis_pb.TargetActionCommand_ValueBuilder, error) {
		capturedCommand, err := createdCommand.Value.Capture(ctx, e)
		if err != nil {
			return nil, err
		}
		return (&model_analysis_pb.TargetActionCommand_ValueBuilder{}).
			SetCommandReference(patcher.AddDecodableReference(model_core.CopyDecodable(createdCommand, capturedCommand)).Build()), nil
	})
}

// directoryExpander implements the DirectoryExpander type that is
// provided to the "map_each" callback used by Args.add_*(). It provides
// the ability to expand directories to a list of files.
type directoryExpander[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	context          context.Context
	environment      expandFileIfDirectoryEnvironment[TReference, TMetadata]
	directoryReaders *DirectoryReaders[TReference]
}

var _ eval.HasAttrs = (*directoryExpander[object.LocalReference, model_core.ReferenceMetadata])(nil)

// Repr writes the representation of the value.
func (directoryExpander[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<DirectoryExpander>")
	return nil
}

func (directoryExpander[TReference, TMetadata]) Type() string {
	return "DirectoryExpander"
}

func (directoryExpander[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (de *directoryExpander[TReference, TMetadata]) Attr(thread *eval.Thread, name string) (eval.Value, error) {
	switch name {
	case "expand":
		return eval.NewBuiltin("DirectoryExpander.expand", de.doExpand), nil
	default:
		return nil, eval.NoSuchAttrError{Value: de, Name: name}
	}
}

var directoryExpanderAttrNames = []string{
	"expand",
}

func (directoryExpander[TReference, TMetadata]) AttrNames(*eval.Thread) ([]string, error) {
	return directoryExpanderAttrNames, nil
}

func (de *directoryExpander[TReference, TMetadata]) doExpand(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	var file *model_starlark.File[TReference, TMetadata]
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"file", unpack.Bind(&file, unpack.Type[*model_starlark.File[TReference, TMetadata]]("File")),
	); err != nil {
		return nil, err
	}

	var files []eval.Value
	var errIter error
	for child := range expandFileIfDirectory(
		de.context,
		de.environment,
		de.directoryReaders,
		file,
		&errIter,
	) {
		files = append(files, child)
	}
	if errIter != nil {
		return nil, errIter
	}
	return eval.NewList(files), nil
}
