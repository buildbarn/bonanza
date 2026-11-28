package analysis

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"bonanza.build/pkg/dotbazel"
	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/glob"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/resolve"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/storage/object"
)

func (c *baseComputer[TReference, TMetadata]) ComputePackageValue(ctx context.Context, key model_analysis_pb.Package_KeyView, e PackageEnvironment[TReference, TMetadata]) (PatchedPackageValue[TMetadata], error) {
	analysisEncoders, gotAnalysisEncoders := getAnalysisEncoders(e)
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)

	canonicalPackage, err := label.NewCanonicalPackage(key.GetLabel())
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, fmt.Errorf("invalid package label: %w", err)
	}

	if !gotAnalysisEncoders || !gotStarlarkValueEncoders {
		return PatchedPackageValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	if len(key.GetMacroInstanceName()) > 0 {
		value, err := c.computeMacroInstancePackageValue(ctx, canonicalPackage, key.GetMacroInstanceName(), e, analysisEncoders, starlarkValueEncoders)
		if err != nil && !errors.Is(err, evaluation.ErrMissingDependency) {
			return PatchedPackageValue[TMetadata]{}, fmt.Errorf("macro instance %#v: %w", strings.Join(key.GetMacroInstanceName(), ""), err)
		}
		return value, err
	}
	return c.computeTopLevelPackageValue(ctx, canonicalPackage, e, analysisEncoders, starlarkValueEncoders)
}

// computeTopLevelPackageValue computes the value of the Package key
// for the top level of a package. It evaluates the package's
// BUILD.bazel file to obtain the targets and macro instances declared
// within.
func (c *baseComputer[TReference, TMetadata]) computeTopLevelPackageValue(ctx context.Context, canonicalPackage label.CanonicalPackage, e PackageEnvironment[TReference, TMetadata], analysisEncoders *Encoders[TReference], starlarkValueEncoders *StarlarkValueEncoders[TReference]) (PatchedPackageValue[TMetadata], error) {
	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, err
	}

	canonicalRepo := canonicalPackage.GetCanonicalRepo()

	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	repoDefaultAttrsValue := e.GetRepoDefaultAttrsValue((&model_analysis_pb.RepoDefaultAttrs_KeyBuilder{}).
		SetCanonicalRepo(canonicalRepo.String()))
	fileReader, gotFileReader := e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
	if !allBuiltinsModulesNames.IsSet() || !repoDefaultAttrsValue.IsSet() || !gotFileReader {
		return PatchedPackageValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	builtinsModuleNames := allBuiltinsModulesNames.Message.GetBuiltinsModuleNames()
	valueReaders := &starlarkValueEncoders.Readers
	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, builtinsModuleNames)
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, err
	}
	buildFileBuiltins, err := c.getBuildFileBuiltins(thread, e, valueReaders, builtinsModuleNames)
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, err
	}

	for _, buildFileName := range dotbazel.BuildTargetNames {
		buildFileProperties := e.GetFilePropertiesValue((&model_analysis_pb.FileProperties_KeyBuilder{}).
			SetCanonicalRepo(canonicalRepo.String()).
			SetPath(canonicalPackage.AppendTargetName(buildFileName).GetRepoRelativePath()))
		if !buildFileProperties.IsSet() {
			return PatchedPackageValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		exists := buildFileProperties.Message.GetExists()
		if !exists.IsSet() {
			continue
		}

		buildFileLabel := canonicalPackage.AppendTargetName(buildFileName)
		buildFileContentsEntry, err := model_filesystem.NewFileContentsEntry(
			model_core.Nested(buildFileProperties, buildFileProperties.Message.GetExists().GetContents()),
		)
		if err != nil {
			return PatchedPackageValue[TMetadata]{}, fmt.Errorf("invalid contents for file %#v: %w", buildFileLabel.String(), err)
		}
		buildFileData, err := fileReader.FileReadAll(ctx, buildFileContentsEntry, 1<<20)
		if err != nil {
			return PatchedPackageValue[TMetadata]{}, err
		}

		program, err := loadProgram(e, buildFileLabel, buildFileData, &resolve.BuildDialect, buildFileBuiltins, builtinsModuleNames)
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				return PatchedPackageValue[TMetadata]{}, err
			}
			return PatchedPackageValue[TMetadata]{}, fmt.Errorf("failed to load %#v: %w", buildFileLabel.String(), err)
		}

		thread.SetLocal(model_starlark.CanonicalPackageKey, canonicalPackage)
		valueEncodingOptions := valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil)
		thread.SetLocal(model_starlark.ValueEncodingOptionsKey, valueEncodingOptions)
		thread.SetLocal(model_starlark.GlobExpanderKey, func(includePatterns, excludePatterns []string, includeDirectories bool) ([]string, error) {
			nfa, err := glob.NewNFAFromPatterns(includePatterns, excludePatterns)
			if err != nil {
				return nil, err
			}
			globValue := e.GetGlobValue((&model_analysis_pb.Glob_KeyBuilder{}).
				SetPackage(canonicalPackage.String()).
				SetPattern(nfa.Bytes()).
				SetIncludeDirectories(includeDirectories))
			if !globValue.IsSet() {
				return nil, evaluation.ErrMissingDependency
			}
			return globValue.Message.GetMatchedPaths(), nil
		})
		thread.SetLocal(model_starlark.SubpackagesExpanderKey, func(includePatterns, excludePatterns []string) ([]string, error) {
			nfa, err := glob.NewNFAFromPatterns(includePatterns, excludePatterns)
			if err != nil {
				return nil, err
			}
			packagesAtAndBelowValue := e.GetPackagesAtAndBelowValue((&model_analysis_pb.PackagesAtAndBelow_KeyBuilder{}).
				SetBasePackage(canonicalPackage.String()).
				SetPattern(nfa.Bytes()))
			if !packagesAtAndBelowValue.IsSet() {
				return nil, evaluation.ErrMissingDependency
			}
			// Sort results in the same way as glob().
			packagePaths := slices.Clone(packagesAtAndBelowValue.Message.GetPackagesBelowBasePackage())
			sort.Strings(packagePaths)
			return packagePaths, nil
		})

		targetRegistrar := model_starlark.NewTargetRegistrar(
			ctx,
			starlarkValueEncoders.Encoder,
			c.chunkingParameters.GetInlinedTreeOptions(),
			e,
			model_core.Nested(repoDefaultAttrsValue, repoDefaultAttrsValue.Message.GetInheritableAttrs()),
		)
		defer targetRegistrar.Discard()
		thread.SetLocal(model_starlark.TargetRegistrarKey, targetRegistrar)

		thread.SetLocal(model_starlark.GlobalResolverKey, newGlobalResolver(ctx, e, valueReaders, builtinsModuleNames))

		// Execute the BUILD.bazel file, so that all targets
		// contained within are instantiated.
		module := eval.NewInMemoryModule(buildFileLabel.String(), buildFileBuiltins, newBzlImporter[TReference, TMetadata](ctx, e, valueReaders, builtinsModuleNames))
		if err := eval.ExecFile(thread, program, module); err != nil {
			return PatchedPackageValue[TMetadata]{}, formatStarlarkError(err)
		}

		if err := targetRegistrar.Finalize(canonicalPackage, valueEncodingOptions); err != nil {
			return PatchedPackageValue[TMetadata]{}, err
		}

		// Store all targets and macro instances in B-trees.
		return c.buildPackageDeclarations(ctx, analysisEncoders, e, targetRegistrar, valueEncodingOptions)
	}

	return PatchedPackageValue[TMetadata]{}, errors.New("BUILD.bazel does not exist")
}

// packageTargetNode is a node of a B-tree of targets in a package
// under construction, as stored in the values of Package and
// PackageTargets. In addition to the Package.Value.Target message, it
// holds the range of names of the targets contained in it, which is
// needed to compute parent nodes.
type packageTargetNode struct {
	protorecord.Built[model_analysis_pb.Package_Value_TargetView]

	firstName string
	lastName  string
	isParent  bool
}

// newPackageTargetNodeFromView creates a node of a B-tree of targets
// from an existing Package.Value.Target message that is backed by a
// view.
func newPackageTargetNodeFromView[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](capturer model_core.ExistingObjectCapturer[TReference, TMetadata], target model_core.Message[model_analysis_pb.Package_Value_TargetView, TReference]) model_core.PatchedMessage[packageTargetNode, TMetadata] {
	patchedTarget := model_core.Patch(capturer, target)
	node := packageTargetNode{Built: patchedTarget.Message}
	switch target.Message.WhichLevel() {
	case model_analysis_pb.Package_Value_Target_Leaf_case:
		node.firstName = target.Message.GetLeaf().GetName()
		node.lastName = node.firstName
	case model_analysis_pb.Package_Value_Target_Parent_case:
		parent := target.Message.GetParent()
		node.firstName = parent.GetFirstName()
		node.lastName = parent.GetLastName()
		node.isParent = true
	}
	return model_core.NewPatchedMessage(node, patchedTarget.Patcher)
}

// addPackageTargetNodes adds the nodes of a B-tree of targets to a
// repeated field of type Package.Value.Target.
func addPackageTargetNodes[TBuilder any](nodes []packageTargetNode, addTarget func(protorecord.Built[model_analysis_pb.Package_Value_TargetView]) TBuilder) {
	for _, node := range nodes {
		addTarget(node.Built)
	}
}

// newPackageTargetsTreeBuilder creates a B-tree builder for lists of
// targets, as stored in the values of Package and PackageTargets.
func (c *baseComputer[TReference, TMetadata]) newPackageTargetsTreeBuilder(ctx context.Context, analysisEncoders *Encoders[TReference], capturer model_core.CreatedObjectCapturer[TMetadata]) btree.Builder[packageTargetNode, TMetadata] {
	// TODO: Use a proper encoder!
	return btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			c.chunkingParameters,
			/* isParent = */ func(target packageTargetNode) bool {
				return target.isParent
			},
		),
		btree.NewObjectCreatingNodeMerger(
			analysisEncoders.Encoder,
			c.referenceFormat,
			/* parentNodeComputer = */ btree.Capturing(ctx, capturer, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], childNodes model_core.Message[[]packageTargetNode, object.LocalReference]) model_core.PatchedMessage[packageTargetNode, TMetadata] {
				firstName := childNodes.Message[0].firstName
				lastName := childNodes.Message[len(childNodes.Message)-1].lastName
				patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
				return model_core.NewPatchedMessage(
					packageTargetNode{
						Built: (&model_analysis_pb.Package_Value_TargetBuilder{}).SetParent(
							(&model_analysis_pb.Package_Value_Target_ParentBuilder{}).
								SetReference(patcher.AddDecodableReference(createdObject).Build()).
								SetFirstName(firstName).
								SetLastName(lastName).Build(),
						).Build(),
						firstName: firstName,
						lastName:  lastName,
						isParent:  true,
					},
					patcher,
				)
			}),
		),
	)
}

// buildPackageDeclarations extracts all targets and macro instances
// from a TargetRegistrar, and stores them in B-trees that are sorted by
// name.
func (c *baseComputer[TReference, TMetadata]) buildPackageDeclarations(ctx context.Context, analysisEncoders *Encoders[TReference], capturer model_core.CreatedObjectCapturer[TMetadata], targetRegistrar *model_starlark.TargetRegistrar[TReference, TMetadata], valueEncodingOptions *model_starlark.ValueEncodingOptions[TReference, TMetadata]) (PatchedPackageValue[TMetadata], error) {
	targetsBuilder := c.newPackageTargetsTreeBuilder(ctx, analysisEncoders, capturer)
	defer targetsBuilder.Discard()
	for _, name := range targetRegistrar.GetTargetNames() {
		target := targetRegistrar.GetAndRemoveTarget(name)
		if err := targetsBuilder.PushChild(model_core.NewPatchedMessage(
			packageTargetNode{
				Built: (&model_analysis_pb.Package_Value_TargetBuilder{}).SetLeaf(
					(&model_starlark_pb.TargetBuilder{}).
						SetName(name).
						SetDefinition(target.Message.Build()).Build(),
				).Build(),
				firstName: name,
				lastName:  name,
			},
			target.Patcher,
		)); err != nil {
			return PatchedPackageValue[TMetadata]{}, err
		}
	}
	targets, err := targetsBuilder.FinalizeList()
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, err
	}

	macroExpansionContextsBuilder := model_starlark.NewMacroExpansionContextListBuilder(valueEncodingOptions)
	defer macroExpansionContextsBuilder.Discard()
	for _, name := range targetRegistrar.GetMacroExpansionContextNames() {
		macroExpansionContext := targetRegistrar.GetAndRemoveMacroExpansionContext(name)
		if err := macroExpansionContextsBuilder.PushChild(model_core.NewPatchedMessage(
			model_starlark.MacroExpansionContextEntry{
				MacroExpansionContext_EntryBuilder: (&model_starlark_pb.MacroExpansionContext_EntryBuilder{}).SetLeaf(macroExpansionContext.Message.Build()),
				FirstNameSuffix:                    macroExpansionContext.Message.GetNameSuffix(),
			},
			macroExpansionContext.Patcher,
		)); err != nil {
			targets.Discard()
			return PatchedPackageValue[TMetadata]{}, err
		}
	}
	macroExpansionContexts, err := macroExpansionContextsBuilder.FinalizeList()
	if err != nil {
		targets.Discard()
		return PatchedPackageValue[TMetadata]{}, err
	}

	targets.Patcher.Merge(macroExpansionContexts.Patcher)
	value := &model_analysis_pb.Package_ValueBuilder{}
	addPackageTargetNodes(targets.Message, value.AddTargets)
	for _, macroExpansionContext := range macroExpansionContexts.Message {
		value.AddMacroExpansionContexts(macroExpansionContext.MacroExpansionContext_EntryBuilder.Build())
	}
	return model_core.NewPatchedMessage(value, targets.Patcher), nil
}

// newGlobalResolver creates a function that can be used to look up the
// values of globals declared in .bzl files. It is used to obtain the
// definitions of rules and macros that are referenced by identifier.
func newGlobalResolver[TReference object.BasicReference](ctx context.Context, e CompiledBzlFileValueGetter[TReference], valueReaders *model_starlark.ValueReaders[TReference], builtinsModuleNames []string) model_starlark.GlobalResolver[TReference] {
	return func(identifier label.CanonicalStarlarkIdentifier) (model_core.Message[model_starlark_pb.ValueView, TReference], error) {
		canonicalLabel := identifier.GetCanonicalLabel()
		compiledBzlFile := e.GetCompiledBzlFileValue((&model_analysis_pb.CompiledBzlFile_KeyBuilder{}).
			SetLabel(canonicalLabel.String()).
			SetBuiltinsModuleNames(trimBuiltinModuleNames(builtinsModuleNames, canonicalLabel.GetCanonicalRepo().GetModuleInstance().GetModule())))
		if !compiledBzlFile.IsSet() {
			return model_core.Message[model_starlark_pb.ValueView, TReference]{}, evaluation.ErrMissingDependency
		}
		return model_starlark.GetStructFieldValue(
			ctx,
			valueReaders.ListView,
			model_core.Nested(compiledBzlFile, compiledBzlFile.Message.GetCompiledProgram().GetGlobals()),
			identifier.GetStarlarkIdentifier().String(),
		)
	}
}

// newCompiledProgramResolver creates a function that can be used to
// obtain the compiled programs of .bzl files, which contain the code of
// the functions declared in them.
func newCompiledProgramResolver[TReference object.BasicReference](e CompiledBzlFileValueGetter[TReference], builtinsModuleNames []string) model_starlark.CompiledProgramResolver[TReference] {
	return func(filename label.CanonicalLabel) (model_core.Message[model_starlark_pb.CompiledProgramView, TReference], error) {
		compiledBzlFile := e.GetCompiledBzlFileValue((&model_analysis_pb.CompiledBzlFile_KeyBuilder{}).
			SetLabel(filename.String()).
			SetBuiltinsModuleNames(trimBuiltinModuleNames(builtinsModuleNames, filename.GetCanonicalPackage().GetCanonicalRepo().GetModuleInstance().GetModule())))
		if !compiledBzlFile.IsSet() {
			return model_core.Message[model_starlark_pb.CompiledProgramView, TReference]{}, evaluation.ErrMissingDependency
		}
		return model_core.Nested(compiledBzlFile, compiledBzlFile.Message.GetCompiledProgram()), nil
	}
}

// decodeMacroAttrValue decodes the value of an attribute of a macro
// instance, so that it can be provided to the macro's implementation
// function. As with Bazel, values of configurable attributes are
// provided as select() expressions, even if no select() expression was
// used to construct the value. Values of non-configurable attributes
// and None values are not wrapped.
func decodeMacroAttrValue[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	valueParts model_core.Message[protorecord.Repeated[model_starlark_pb.Select_GroupView], TReference],
	configurable bool,
	concatenationOperator syntax.Token,
	defaultValue model_core.Message[model_starlark_pb.ValueView, TReference],
	thread *eval.Thread,
) (eval.Value, error) {
	if groups := valueParts.Message; groups.Len() == 1 && groups.At(0).GetConditions().IsEmpty() &&
		groups.At(0).WhichNoMatch() == model_starlark_pb.Select_Group_NoMatchValue_case &&
		groups.At(0).GetNoMatchValue().WhichKind() == model_starlark_pb.Value_None_case {
		// No value provided. Use the default value of
		// the attribute.
		if !defaultValue.Message.IsSet() || defaultValue.Message.WhichKind() == model_starlark_pb.Value_None_case {
			return eval.None, nil
		}
		decodedDefaultValue, err := model_starlark.DecodeValue[TReference, TMetadata](thread, defaultValue, nil)
		if err != nil {
			return nil, err
		}
		if !configurable {
			return decodedDefaultValue, nil
		}
		return model_starlark.NewSelect[TReference, TMetadata](
			[]model_starlark.SelectGroup{
				model_starlark.NewSelectGroup(map[label.ResolvedLabel]eval.Value{}, decodedDefaultValue, ""),
			},
			/* concatenationOperator = */ 0,
		), nil
	}

	if !configurable {
		groups := valueParts.Message
		if groups.Len() != 1 || !groups.At(0).GetConditions().IsEmpty() || groups.At(0).WhichNoMatch() != model_starlark_pb.Select_Group_NoMatchValue_case {
			return nil, errors.New("value of attribute that is not configurable depends on select()")
		}
		return model_starlark.DecodeValue[TReference, TMetadata](
			thread, model_core.Nested(valueParts, groups.At(0).GetNoMatchValue()), nil,
		)
	}
	return model_starlark.DecodeSelectGroups[TReference, TMetadata](thread, valueParts, concatenationOperator)
}

// existingRulesResolver is used by native.existing_rule() and
// native.existing_rules() to obtain the targets in a package that
// finalizers may observe.
type existingRulesResolver[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	computer         *baseComputer[TReference, TMetadata]
	context          context.Context
	environment      PackageEnvironment[TReference, TMetadata]
	analysisReaders  *Readers[TReference]
	canonicalPackage label.CanonicalPackage
}

var _ model_starlark.ExistingRulesResolver[object.LocalReference] = (*existingRulesResolver[object.LocalReference, model_core.ReferenceMetadata])(nil)

func (r *existingRulesResolver[TReference, TMetadata]) GetTestSuiteTestReader() model_parser.MessageObjectReader[TReference, protorecord.Repeated[model_starlark_pb.TestSuite_TestView]] {
	return r.analysisReaders.TestSuiteTest
}

func (r *existingRulesResolver[TReference, TMetadata]) LookupExistingRule(targetName label.TargetName) (model_core.Message[model_starlark_pb.Target_DefinitionView, TReference], error) {
	targetValue := r.environment.GetTargetValue((&model_analysis_pb.Target_KeyBuilder{}).
		SetLabel(r.canonicalPackage.AppendTargetName(targetName).String()))
	if !targetValue.IsSet() {
		return model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]{}, evaluation.ErrMissingDependency
	}
	definition := targetValue.Message.GetDefinition()
	if !definition.IsSet() {
		return model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]{}, nil
	}
	return model_core.Nested(targetValue, definition), nil
}

func (r *existingRulesResolver[TReference, TMetadata]) ForEachExistingRule(yield func(targetName label.TargetName, definition model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]) error) error {
	packageTargets := r.environment.GetPackageTargetsValue((&model_analysis_pb.PackageTargets_KeyBuilder{}).
		SetPackage(r.canonicalPackage.String()).
		SetExcludeFinalizers(true))
	if !packageTargets.IsSet() {
		return evaluation.ErrMissingDependency
	}
	var errIter error
	for entry := range btree.AllLeaves(
		r.context,
		r.analysisReaders.PackageValueTarget,
		model_core.Nested(packageTargets, packageTargets.Message.GetTargets()),
		func(entry model_core.Message[model_analysis_pb.Package_Value_TargetView, TReference]) (model_core_pb.DecodableReferenceView, error) {
			return entry.Message.GetParent().GetReference(), nil
		},
		&errIter,
	) {
		level := entry.Message.GetLeaf()
		if !level.IsSet() {
			return errors.New("not a valid leaf entry")
		}
		leaf := entry.Message.GetLeaf()
		name := leaf.GetName()
		targetName, err := label.NewTargetName(name)
		if err != nil {
			return fmt.Errorf("invalid target name %#v: %w", name, err)
		}
		if err := yield(targetName, model_core.Nested(entry, leaf.GetDefinition())); err != nil {
			return err
		}
	}
	return errIter
}

// computeMacroInstancePackageValue computes the value of the Package
// key for a macro instance. It invokes the macro's implementation
// function to obtain the targets and macro instances declared by the
// macro instance.
func (c *baseComputer[TReference, TMetadata]) computeMacroInstancePackageValue(ctx context.Context, canonicalPackage label.CanonicalPackage, macroInstanceNameSuffixes []string, e PackageEnvironment[TReference, TMetadata], analysisEncoders *Encoders[TReference], starlarkValueEncoders *StarlarkValueEncoders[TReference]) (PatchedPackageValue[TMetadata], error) {
	analysisReaders := &analysisEncoders.Readers
	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, err
	}

	macroInstanceName := strings.Join(macroInstanceNameSuffixes, "")

	// Look up the context for expanding the macro instance. Only
	// depending on this, as opposed to the declarations of the
	// macro instance's parent, ensures that changes to the parent
	// don't cause the macro instance to be expanded again.
	macroExpansionContextValue := e.GetMacroExpansionContextValue((&model_analysis_pb.MacroExpansionContext_KeyBuilder{}).
		SetPackage(canonicalPackage.String()).
		SetMacroInstanceName(macroInstanceNameSuffixes))
	if !macroExpansionContextValue.IsSet() {
		return PatchedPackageValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	macroExpansionContextDefinition := model_core.Nested(macroExpansionContextValue, macroExpansionContextValue.Message.GetDefinition())
	rootMacroInstanceDefinition := model_core.Nested(macroExpansionContextDefinition, macroExpansionContextDefinition.Message.GetRootMacroInstanceDefinition())
	if !rootMacroInstanceDefinition.Message.GetInheritableAttrs().GetVisibility().IsSet() {
		return PatchedPackageValue[TMetadata]{}, errors.New("does not have a visibility")
	}
	for _, suffix := range macroExpansionContextDefinition.Message.GetReferencedTargetNameSuffixes() {
		if name := macroInstanceName + suffix; !model_starlark.IsValidMacroDeclarationName(macroInstanceName, name) {
			return PatchedPackageValue[TMetadata]{}, fmt.Errorf("invalid referenced target name suffix %#v", suffix)
		}
	}

	macroIdentifier, err := label.NewCanonicalStarlarkIdentifier(rootMacroInstanceDefinition.Message.GetMacroIdentifier())
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, fmt.Errorf("invalid macro identifier %#v: %w", rootMacroInstanceDefinition.Message.GetMacroIdentifier(), err)
	}
	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	macroValue := e.GetCompiledBzlFileGlobalValue((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).
		SetIdentifier(macroIdentifier.String()))
	if !allBuiltinsModulesNames.IsSet() || !macroValue.IsSet() {
		return PatchedPackageValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	macroDefinition, err := model_starlark.GetMacroDefinition(model_core.Nested(macroValue, macroValue.Message.GetGlobal()))
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, fmt.Errorf("identifier %#v: %w", macroIdentifier.String(), err)
	}

	builtinsModuleNames := allBuiltinsModulesNames.Message.GetBuiltinsModuleNames()
	valueReaders := &starlarkValueEncoders.Readers
	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, builtinsModuleNames)
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, err
	}
	thread.SetLocal(model_starlark.CanonicalPackageKey, canonicalPackage)
	valueEncodingOptions := valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil)
	thread.SetLocal(model_starlark.ValueEncodingOptionsKey, valueEncodingOptions)
	thread.SetLocal(model_starlark.GlobalResolverKey, newGlobalResolver(ctx, e, valueReaders, builtinsModuleNames))
	if rootMacroInstanceDefinition.Message.GetFinalizer() == model_starlark_pb.MacroInstance_FINALIZER {
		// Finalizers may observe the targets in the package
		// that are not declared by finalizers.
		thread.SetLocal(model_starlark.ExistingRulesResolverKey, &existingRulesResolver[TReference, TMetadata]{
			computer:         c,
			context:          ctx,
			environment:      e,
			analysisReaders:  analysisReaders,
			canonicalPackage: canonicalPackage,
		})
	}

	// Targets declared by the macro are registered against a
	// separate TargetRegistrar, which enforces that their names
	// are prefixed by the name of the macro instance. Targets that
	// are referenced by the caller of the macro are registered
	// implicitly.
	targetRegistrar := model_starlark.NewMacroTargetRegistrar(
		ctx,
		starlarkValueEncoders.Encoder,
		c.chunkingParameters.GetInlinedTreeOptions(),
		e,
		macroInstanceName,
		macroIdentifier.GetCanonicalLabel().GetCanonicalPackage(),
		macroExpansionContextDefinition,
	)
	defer targetRegistrar.Discard()
	thread.SetLocal(model_starlark.TargetRegistrarKey, targetRegistrar)

	// Macro instances declared by the caller of the macro whose
	// namespace is contained within the namespace of this macro
	// instance are treated as if this macro instance declared them.
	var errIter error
	for entry := range btree.AllLeaves(
		ctx,
		analysisReaders.MacroInstanceEntry,
		model_core.Nested(macroExpansionContextDefinition, macroExpansionContextDefinition.Message.GetNestedMacroInstances()),
		func(entry model_core.Message[model_starlark_pb.MacroInstance_EntryView, TReference]) (model_core_pb.DecodableReferenceView, error) {
			return entry.Message.GetParent().GetReference(), nil
		},
		&errIter,
	) {
		level := entry.Message.GetLeaf()
		if !level.IsSet() {
			return PatchedPackageValue[TMetadata]{}, errors.New("not a valid leaf entry")
		}
		if err := targetRegistrar.RegisterNestedMacroInstance(model_core.Nested(entry, level)); err != nil {
			return PatchedPackageValue[TMetadata]{}, err
		}
	}
	if errIter != nil {
		return PatchedPackageValue[TMetadata]{}, errIter
	}

	// Construct the arguments of the implementation function.
	kwargs := []eval.NamedArg{
		{Name: "name", Value: eval.String(macroInstanceName)},
		{Name: "visibility", Value: model_starlark.MacroVisibility{}},
	}
	publicAttrValues := rootMacroInstanceDefinition.Message.GetPublicAttrValues()
	publicAttrValuesIndex := 0
	for namedAttr := range macroDefinition.Message.GetAttrs().Values() {
		name := namedAttr.GetName()
		attr := namedAttr.GetAttr()
		if !attr.IsSet() {
			return PatchedPackageValue[TMetadata]{}, fmt.Errorf("attr %#v: missing message", namedAttr.GetName())
		}
		defaultValueView := attr.GetDefault()
		var value eval.Value
		if strings.HasPrefix(name, "_") {
			// Private attributes cannot be set by the
			// caller. Provide the default value.
			value = eval.None
			if defaultValueView.IsSet() {
				value, err = model_starlark.DecodeValue[TReference, TMetadata](
					thread, model_core.Nested(macroDefinition, defaultValueView), nil,
				)
				if err != nil {
					return PatchedPackageValue[TMetadata]{}, fmt.Errorf("attr %#v: %w", name, err)
				}
			}
		} else {
			if publicAttrValuesIndex >= publicAttrValues.Len() {
				return PatchedPackageValue[TMetadata]{}, errors.New("has fewer public attr values than the macro definition has public attrs")
			}
			publicAttrValue := publicAttrValues.At(publicAttrValuesIndex)
			publicAttrValuesIndex++

			attrType, err := model_starlark.DecodeAttrType[TReference, TMetadata](model_core.Nested(macroDefinition, attr))
			if err != nil {
				return PatchedPackageValue[TMetadata]{}, fmt.Errorf("attr %#v: %w", name, err)
			}
			value, err = decodeMacroAttrValue[TReference, TMetadata](
				model_core.Nested(rootMacroInstanceDefinition, publicAttrValue.GetValueParts()),
				attr.GetConfigurable(),
				attrType.GetCanonicalizer(canonicalPackage).GetConcatenationOperator(),
				model_core.Nested(macroDefinition, defaultValueView),
				thread,
			)
			if err != nil {
				return PatchedPackageValue[TMetadata]{}, fmt.Errorf("attr %#v: %w", name, err)
			}
		}
		kwargs = append(kwargs, eval.NamedArg{Name: name, Value: value})
	}
	if publicAttrValuesIndex < publicAttrValues.Len() {
		return PatchedPackageValue[TMetadata]{}, errors.New("has more public attr values than the macro definition has public attrs")
	}

	// Invoke the implementation function, so that all targets and
	// macro instances declared by the macro are registered.
	returnValue, err := eval.Call(thread, model_starlark.DecodeFunction[TReference, TMetadata](model_core.Nested(macroDefinition, macroDefinition.Message.GetImplementation())), eval.Args{Positional: /* args = */ nil, Named: kwargs})
	if err != nil {
		return PatchedPackageValue[TMetadata]{}, formatStarlarkError(err)
	}
	if returnValue != eval.None {
		return PatchedPackageValue[TMetadata]{}, fmt.Errorf("implementation function of macro %#v returned a value of type %s, while macros may not return values", macroIdentifier.String(), returnValue.Type())
	}

	// Test suites declared by the macro that don't list any tests
	// contain the tests declared by the same macro instance.
	if err := targetRegistrar.Finalize(canonicalPackage, valueEncodingOptions); err != nil {
		return PatchedPackageValue[TMetadata]{}, err
	}

	return c.buildPackageDeclarations(ctx, analysisEncoders, e, targetRegistrar, valueEncodingOptions)
}

// PackageEnvironmentForTesting is used to generate mocks for testing
// ComputePackageValue().
type PackageEnvironmentForTesting PackageEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
