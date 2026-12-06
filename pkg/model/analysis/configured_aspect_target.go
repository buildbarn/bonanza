package analysis

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"
)

// getPropagatedAspectsByEdge returns a function that yields the
// aspects that need to be applied to the targets referenced through an
// edge of a given kind (e.g., a label attr of a rule target), given the
// aspects that are applied to the rule target and the aspects that
// propagate along these edges as computed by AspectChain.
func getPropagatedAspectsByEdge[TReference any](
	aspects model_core.Message[[]model_starlark_pb.AppliedAspectView, TReference],
	propagatingAspects model_analysis_pb.AspectChain_Value_PropagatingAspectsView,
) (func(name string) model_core.Message[[]model_starlark_pb.AppliedAspectView, TReference], error) {
	getAspects := func(aspectIndices []uint32) (model_core.Message[[]model_starlark_pb.AppliedAspectView, TReference], error) {
		propagatedAspects := make([]model_starlark_pb.AppliedAspectView, 0, len(aspectIndices))
		for _, aspectIndex := range aspectIndices {
			if aspectIndex >= uint32(len(aspects.Message)) {
				return model_core.Message[[]model_starlark_pb.AppliedAspectView, TReference]{}, fmt.Errorf("aspect index %d is out of range", aspectIndex)
			}
			propagatedAspects = append(propagatedAspects, aspects.Message[int(aspectIndex)])
		}
		return model_core.Nested(aspects, propagatedAspects), nil
	}

	allAspectIndices := propagatingAspects.GetAllAspectIndices().ToSlice()
	allAspects, err := getAspects(allAspectIndices)
	if err != nil {
		return nil, err
	}
	edges := propagatingAspects.GetEdges()
	edgeAspects := make(map[string]model_core.Message[[]model_starlark_pb.AppliedAspectView, TReference], edges.Len())
	for edge := range edges.Values() {
		// Aspects need to be applied in the order in which
		// they are listed, so merge the indices of aspects that
		// propagate along all edges and along this specific edge.
		aspectIndices := slices.Clone(allAspectIndices)
		for aspectIndex := range edge.GetAspectIndices().Values() {
			aspectIndices = append(aspectIndices, aspectIndex)
		}
		slices.Sort(aspectIndices)
		aspectsForEdge, err := getAspects(slices.Compact(aspectIndices))
		if err != nil {
			return nil, err
		}
		edgeAspects[edge.GetName()] = aspectsForEdge
	}
	return func(name string) model_core.Message[[]model_starlark_pb.AppliedAspectView, TReference] {
		if aspectsForEdge, ok := edgeAspects[name]; ok {
			return aspectsForEdge
		}
		return allAspects
	}, nil
}

// computeAspectTargetValue applies the last aspect in the list of
// aspects provided in the key to a rule target, by invoking the
// implementation function of the aspect.
func (c *baseComputer[TReference, TMetadata]) computeAspectTargetValue(
	ctx context.Context,
	key model_core.Message[model_analysis_pb.ConfiguredTarget_KeyView, TReference],
	e ConfiguredTargetEnvironment[TReference, TMetadata],
	targetLabel label.CanonicalLabel,
	ruleTarget model_core.Message[model_starlark_pb.RuleTargetView, TReference],
) (PatchedConfiguredTargetValue[TMetadata], error) {
	aspects := model_core.Nested(key, key.Message.GetVariant().GetAspects().ToSlice())
	lastAspect := aspects.Message[len(aspects.Message)-1]
	aspectIdentifier, err := label.NewCanonicalStarlarkIdentifier(lastAspect.GetIdentifier())
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, fmt.Errorf("invalid aspect identifier: %w", err)
	}
	ruleIdentifier, err := label.NewCanonicalStarlarkIdentifier(ruleTarget.Message.GetRuleIdentifier())
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, fmt.Errorf("invalid rule identifier: %w", err)
	}

	// Request all dependencies that only depend on the key.
	analysisEncoders, gotAnalysisEncoders := getAnalysisEncoders(e)
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)
	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	ruleImplementationWrappers := e.GetRuleImplementationWrappersValue(&model_analysis_pb.RuleImplementationWrappers_KeyBuilder{})
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	fileCreationParameters, gotFileCreationParameters := e.GetFileCreationParametersObject(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
	aspectIdentifiers := make([]string, 0, len(aspects.Message))
	for _, aspect := range aspects.Message {
		aspectIdentifiers = append(aspectIdentifiers, aspect.GetIdentifier())
	}
	aspectChain := e.GetAspectChainValue((&model_analysis_pb.AspectChain_KeyBuilder{}).
		SetAspectIdentifiers(protorecord.BuildRepeatedString(aspectIdentifiers...)))
	configurationReference := model_core.Nested(key, key.Message.GetVariant().GetConfigurationReference())
	patchedConfigurationReference := model_core.Patch(e, configurationReference)
	configuredAspect := e.GetConfiguredAspectValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.ConfiguredAspect_KeyBuilder{}).
				SetIdentifier(aspectIdentifier.String()).
				SetConfigurationReference(patchedConfigurationReference.Message),
			patchedConfigurationReference.Patcher,
		),
	)
	aspectDefinition, aspectDefinitionErr := getAspectDefinition(e, aspectIdentifier)
	ruleDefinition, ruleDefinitionErr := getRuleDefinition(e, ruleIdentifier)
	for _, err := range []error{aspectDefinitionErr, ruleDefinitionErr} {
		if err != nil && !errors.Is(err, evaluation.ErrMissingDependency) {
			return PatchedConfiguredTargetValue[TMetadata]{}, err
		}
	}
	if !gotAnalysisEncoders ||
		!gotStarlarkValueEncoders ||
		!gotActionEncoders ||
		!gotDirectoryCreationParameters ||
		!gotFileCreationParameters ||
		!allBuiltinsModulesNames.IsSet() ||
		!ruleImplementationWrappers.IsSet() ||
		!aspectChain.IsSet() ||
		!configuredAspect.IsSet() ||
		aspectDefinitionErr != nil ||
		ruleDefinitionErr != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// TODO: Add support for these features.
	if aspectDefinition.Message.GetPropagationPredicate().IsSet() {
		return PatchedConfiguredTargetValue[TMetadata]{}, errors.New("aspects with a propagation predicate are not supported yet")
	}

	// The aspect is only applied to targets of rules that advertise
	// the providers that the aspect requires.
	if !model_starlark.ProviderSetsSatisfiedBy(aspectDefinition.Message.GetRequiredProviders(), ruleDefinition.Message.GetProvides().ToSlice()) {
		return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.ConfiguredTarget_ValueBuilder{}), nil
	}

	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}

	// Obtain the providers of the target that are visible to the
	// aspect. These are the providers of the rule target, and those
	// of the preceding aspects that provide the providers that the
	// aspect requires.
	targetProviderSources := []providerInstanceSource[TReference]{}
	missingDependencies := false
	for i, prefixLength := range append([]uint32{0}, aspectChain.Message.GetVisibleAspectIndices().ToSlice()...) {
		if i > 0 {
			prefixLength++
		}
		if prefixLength >= uint32(len(aspects.Message)) {
			return PatchedConfiguredTargetValue[TMetadata]{}, fmt.Errorf("visible aspect index %d is out of range", prefixLength-1)
		}
		prefixConfiguredTarget := e.GetConfiguredTargetValue(
			model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) *model_analysis_pb.ConfiguredTarget_KeyBuilder {
				return (&model_analysis_pb.ConfiguredTarget_KeyBuilder{}).
					SetLabel(targetLabel.String()).
					SetVariant(newTargetVariantBuilderWithAspectsPrefix(
						patcher, e, model_core.Patch(e, configurationReference).Merge(patcher),
						aspects,
						int(prefixLength),
					).Build())
			}),
		)
		if !prefixConfiguredTarget.IsSet() {
			missingDependencies = true
			continue
		}
		description := fmt.Sprintf("target %#v", targetLabel.String())
		if prefixLength > 0 {
			description = fmt.Sprintf("aspect %#v", aspects.Message[int(prefixLength-1)].GetIdentifier())
		}
		targetProviderSources = append(targetProviderSources, providerInstanceSource[TReference]{
			description:       description,
			providerInstances: model_core.Nested(prefixConfiguredTarget, prefixConfiguredTarget.Message.GetProviderInstances()),
		})
	}

	// Configure the attrs of the rule target, applying aspects to
	// the targets referenced by label attrs if they propagate along
	// them. These are provided to the aspect through ctx.rule.
	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, allBuiltinsModulesNames.Message.GetBuiltinsModuleNames().ToSlice())
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	propagatedAspects, err := getPropagatedAspectsByEdge(aspects, aspectChain.Message.GetAttrPropagatingAspects())
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	ruleOutputRegistrar := &targetOutputRegistrar[TReference, TMetadata]{
		variant:     targetVariantWithConfiguration(configurationReference),
		targetLabel: targetLabel,

		outputsByPackageRelativePath: map[string]*targetOutput[TMetadata]{},
		outputsByFile:                map[*model_starlark.File[TReference, TMetadata]]*targetOutput[TMetadata]{},
	}
	defer func() {
		for _, output := range ruleOutputRegistrar.outputsByPackageRelativePath {
			output.definition.Discard()
		}
	}()
	a, _, ruleExecGroups, err := c.configureRuleTargetAttrs(
		ctx,
		e,
		thread,
		starlarkValueEncoders,
		analysisEncoders,
		targetLabel,
		ruleIdentifier,
		ruleDefinition,
		ruleTarget,
		configurationReference,
		ruleOutputRegistrar,
		propagatedAspects,
	)
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}

	// Obtain the toolchains of the rule target, applying aspects to
	// them if they propagate to toolchains of their type. These are
	// provided to the aspect through ctx.rule.toolchains and
	// ctx.rule.exec_groups.
	ruleToolchainTargets, err := getRuleToolchainTargets(
		e,
		aspects,
		aspectChain.Message.GetToolchainPropagatingAspects(),
		configurationReference,
		ruleDefinition.Message.GetExecGroups(),
		ruleExecGroups,
		&missingDependencies,
	)
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}

	// Configure the attrs of the aspect and the subrules it may
	// invoke.
	aspectExecGroupStates := make([]targetContextExecGroupState, 0, configuredAspect.Message.GetExecGroups().Len())
	for execGroup := range configuredAspect.Message.GetExecGroups().Values() {
		aspectExecGroupStates = append(aspectExecGroupStates, targetContextExecGroupState{
			platformPkixPublicKey: execGroup.GetPlatformPkixPublicKey(),
			toolchainIdentifiers:  execGroup.GetToolchainIdentifiers().ToSlice(),
			toolchainInfos:        make([]eval.Value, execGroup.GetToolchainIdentifiers().Len()),
		})
	}
	a.prefetchToolchains(aspectExecGroupStates)
	subrules, err := a.configureSubrules(model_core.Nested(configuredAspect, configuredAspect.Message.GetSubrules()))
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	aspectFiles := newLabelAttrFiles[TReference, TMetadata](ctx, thread, &starlarkValueEncoders.Readers)
	aspectAttrValues, err := configureAspectAttrs(
		ctx,
		e,
		thread,
		analysisEncoders,
		starlarkValueEncoders,
		aspectDefinition,
		model_core.Nested(aspects, lastAspect.GetParameters()),
		model_core.Nested(configuredAspect, configuredAspect.Message.GetLabelAttrs()),
		aspectFiles,
	)
	if err != nil {
		if !errors.Is(err, evaluation.ErrMissingDependency) {
			return PatchedConfiguredTargetValue[TMetadata]{}, err
		}
		missingDependencies = true
	}
	// Like Bazel, the aspect sees the features of the rule target.
	features, err := a.getFeatures()
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	if missingDependencies || a.missingDependencies {
		return PatchedConfiguredTargetValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	aspectIDs, err := getAspectIDs[TReference, TMetadata](ctx, thread, &analysisEncoders.Readers, &starlarkValueEncoders.Readers, aspects)
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}

	// Construct the target that is provided to the implementation
	// function of the aspect.
	targetProviders := targetProviderSources[0].providerInstances
	if len(targetProviderSources) > 1 {
		mergedTargetProviders, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.StructView]], error) {
			instances, err := mergeProviderInstances(
				ctx,
				e,
				&starlarkValueEncoders.Readers,
				valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil),
				targetProviderSources,
				patcher,
			)
			return protorecord.BuildRepeatedMessage(instances...), err
		})
		if err != nil {
			return PatchedConfiguredTargetValue[TMetadata]{}, err
		}
		targetProviders = model_core.UnpatchList(e, mergedTargetProviders).Decay()
	}
	target := model_starlark.NewTargetReference(
		targetLabel.AsResolved(),
		model_starlark.NewConfiguredTargetReference[TReference, TMetadata](targetLabel, targetProviders),
	)

	// Construct ctx.rule, providing access to the attrs and
	// toolchains of the rule target.
	ruleExecGroupsValue := &aspectRuleExecGroups[TReference, TMetadata]{
		namedExecGroups:  ruleDefinition.Message.GetExecGroups(),
		toolchainTargets: ruleToolchainTargets,
	}
	var ruleToolchains eval.Value = eval.None
	if defaultExecGroupIndex, ok := sort.Find(
		ruleExecGroupsValue.namedExecGroups.Len(),
		func(i int) int { return strings.Compare("", ruleExecGroupsValue.namedExecGroups.At(i).GetName()) },
	); ok {
		ruleToolchains = ruleExecGroupsValue.getToolchains(defaultExecGroupIndex)
	}
	rule := model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
		"attr":        model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.attrValues),
		"exec_groups": ruleExecGroupsValue,
		"executable":  model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.files.executableValues),
		"file":        model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.files.fileValues),
		"files":       model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.files.filesValues),
		"kind":        eval.String(ruleIdentifier.GetStarlarkIdentifier().String()),
		"toolchains":  ruleToolchains,
	})

	// Construct ctx for the aspect. Outputs declared by the aspect
	// are placed in the same package as the rule target, but are
	// owned by the aspect.
	aspectOutputRegistrar := &targetOutputRegistrar[TReference, TMetadata]{
		variant:     model_core.Nested(key, key.Message.GetVariant()),
		targetLabel: targetLabel,

		outputsByPackageRelativePath: map[string]*targetOutput[TMetadata]{},
		outputsByFile:                map[*model_starlark.File[TReference, TMetadata]]*targetOutput[TMetadata]{},
	}
	defer func() {
		for _, output := range aspectOutputRegistrar.outputsByPackageRelativePath {
			output.definition.Discard()
		}
	}()
	ac := &aspectContext[TReference, TMetadata]{
		targetContext: &targetContext[TReference, TMetadata]{
			computer:                    c,
			context:                     ctx,
			environment:                 e,
			valueEncodingOptionsFactory: valueEncodingOptionsFactory,
			starlarkValueEncoders:       starlarkValueEncoders,
			analysisEncoders:            analysisEncoders,
			targetLabel:                 targetLabel,
			configurationReference:      configurationReference,
			namedExecGroups:             model_core.Nested(aspectDefinition, aspectDefinition.Message.GetExecGroups()),
			execGroups:                  aspectExecGroupStates,
			executableFileToFilesToRun:  aspectFiles.executableFileToFilesToRun,
			outputRegistrar:             aspectOutputRegistrar,
			actionEncoder:               actionEncoders.Encoder,
			directoryCreationParameters: directoryCreationParameters,
			fileCreationParameters:      fileCreationParameters,
		},
		aspectIDs:  aspectIDs,
		attr:       model_starlark.NewStructFromDict[TReference, TMetadata](nil, aspectAttrValues),
		features:   features,
		executable: model_starlark.NewStructFromDict[TReference, TMetadata](nil, aspectFiles.executableValues),
		file:       model_starlark.NewStructFromDict[TReference, TMetadata](nil, aspectFiles.fileValues),
		files:      model_starlark.NewStructFromDict[TReference, TMetadata](nil, aspectFiles.filesValues),
		rule:       rule,
	}
	defer func() {
		ac.actions.Discard()
	}()

	registerSubruleInvoker(thread, ac.targetContext, aspectDefinition.Message.GetSubruleIdentifiers().ToSlice(), subrules, ruleImplementationWrappers)
	identifierGenerator, err := c.getReferenceEqualIdentifierGenerator(key)
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	thread.SetLocal(model_starlark.ReferenceEqualIdentifierGeneratorKey, identifierGenerator)

	// Invoke the aspect implementation wrapper, providing it the
	// implementation function, the target and ctx.
	returnValue, err := eval.Call(
		thread,
		decodeImplementationWrapper[TReference, TMetadata](model_core.Nested(ruleImplementationWrappers, ruleImplementationWrappers.Message.GetAspect())),
		eval.Args{
			Positional: []eval.Value{
				model_starlark.DecodeFunction[TReference, TMetadata](model_core.Nested(aspectDefinition, aspectDefinition.Message.GetImplementation())),
				target,
				ac,
			},
		},
	)
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, formatStarlarkError(err)
	}
	var providerInstances []*model_starlark.Struct[TReference, TMetadata]
	structUnpackerInto := unpack.Type[*model_starlark.Struct[TReference, TMetadata]]("struct")
	if err := unpack.IfNotNone(
		unpack.Or([]unpack.UnpackerInto[[]*model_starlark.Struct[TReference, TMetadata]]{
			unpack.Singleton(structUnpackerInto),
			unpack.List(structUnpackerInto),
		}),
	).UnpackInto(thread, returnValue, &providerInstances); err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, fmt.Errorf("failed to unpack aspect implementation function return value: %w", err)
	}

	return model_core.BuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) (*model_analysis_pb.ConfiguredTarget_ValueBuilder, error) {
		defaultInfoProviderIdentifierStr := defaultInfoProviderIdentifier.String()
		providersSeen := make(map[string]struct{}, len(providerInstances))
		encodedProviderInstances := make([]encodedProviderInstance, 0, len(providerInstances))
		for i, providerInstance := range providerInstances {
			providerIdentifier, err := providerInstance.GetProviderIdentifier()
			if err != nil {
				return nil, fmt.Errorf("struct returned at index %d: %w", i, err)
			}
			providerIdentifierStr := providerIdentifier.String()
			if providerIdentifierStr == defaultInfoProviderIdentifierStr {
				return nil, errors.New("aspect implementation function returned an instance of DefaultInfo, which is not permitted")
			}
			if _, ok := providersSeen[providerIdentifierStr]; ok {
				return nil, fmt.Errorf("aspect implementation function returned multiple structs for provider %#v", providerIdentifierStr)
			}
			providersSeen[providerIdentifierStr] = struct{}{}

			v, err := providerInstance.Encode(thread, nil, valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil))
			if err != nil {
				return nil, err
			}
			encodedProviderInstances = append(encodedProviderInstances, encodedProviderInstance{
				identifier: providerIdentifierStr,
				value:      v.Merge(patcher).Build(),
			})
		}
		if err := checkProvides(providersSeen, aspectDefinition.Message.GetProvides().ToSlice()); err != nil {
			return nil, err
		}
		slices.SortFunc(encodedProviderInstances, func(a, b encodedProviderInstance) int {
			return strings.Compare(a.identifier, b.identifier)
		})

		value := model_core.NewPatchedMessage(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, patcher)
		providerInstances := make([]protorecord.Built[model_starlark_pb.StructView], 0, len(encodedProviderInstances))
		for _, providerInstance := range encodedProviderInstances {
			providerInstances = append(providerInstances, providerInstance.value)
		}
		value.Message.SetProviderInstances(protorecord.BuildRepeatedMessage(providerInstances...))
		if err := c.encodeTargetOutputsAndActions(ctx, e, analysisEncoders, aspectOutputRegistrar, ac.targetContext, value); err != nil {
			return nil, err
		}
		return value.Message, nil
	})
}

// getAspectParameters returns the values of the public attrs of an
// aspect that are set to values that differ from their default values,
// as stored in AppliedAspect.parameters. These objects are created by
// analysis functions, meaning they need to be read using the analysis
// readers. Objects containing the values of the fields are read using
// the Starlark value readers.
func getAspectParameters[TReference object.BasicReference](
	ctx context.Context,
	analysisReaders *Readers[TReference],
	valueReaders *model_starlark.ValueReaders[TReference],
	parameters model_core.Message[model_core_pb.DecodableReferenceView, TReference],
) (map[string]model_core.Message[model_starlark_pb.ValueView, TReference], error) {
	if !parameters.Message.IsSet() {
		return nil, nil
	}
	fields, err := model_parser.Dereference(ctx, analysisReaders.AspectParameters, parameters)
	if err != nil {
		return nil, fmt.Errorf("failed to read aspect parameters: %w", err)
	}
	parameterValues := map[string]model_core.Message[model_starlark_pb.ValueView, TReference]{}
	var errIter error
	for key, value := range model_starlark.AllStructFields(ctx, valueReaders.ListView, fields, &errIter) {
		parameterValues[key] = value
	}
	if errIter != nil {
		return nil, fmt.Errorf("failed to iterate aspect parameters: %w", errIter)
	}
	return parameterValues, nil
}

// getAspectIDs computes the value of ctx.aspect_ids, which contains
// the IDs of all aspects that are applied to the target, including the
// aspect whose implementation function is invoked, which comes last.
//
// Like Bazel, the ID of an aspect is its identifier, followed by its
// parameters in the form [name1=value1,name2=value2] if it has any.
// Parameters are sorted by name, and their values are rendered using
// repr(). Bazel always renders values as quoted strings, and only
// escapes quotes and backslashes. As Bazel documents that these IDs
// are unique but not parseable, the exact format is not important.
//
// Unlike Bazel, parameters whose values are equal to their defaults
// are omitted, as these are not stored in AppliedAspect.parameters.
func getAspectIDs[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	thread *eval.Thread,
	analysisReaders *Readers[TReference],
	valueReaders *model_starlark.ValueReaders[TReference],
	aspects model_core.Message[[]model_starlark_pb.AppliedAspectView, TReference],
) (eval.Value, error) {
	aspectIDs := make([]eval.Value, 0, len(aspects.Message))
	for _, aspect := range aspects.Message {
		parameterValues, err := getAspectParameters(ctx, analysisReaders, valueReaders, model_core.Nested(aspects, aspect.GetParameters()))
		if err != nil {
			return nil, fmt.Errorf("aspect %#v: %w", aspect.GetIdentifier(), err)
		}
		var aspectID strings.Builder
		aspectID.WriteString(aspect.GetIdentifier())
		if len(parameterValues) > 0 {
			aspectID.WriteByte('[')
			for i, name := range slices.Sorted(maps.Keys(parameterValues)) {
				value, err := model_starlark.DecodeValue[TReference, TMetadata](thread, parameterValues[name], nil)
				if err != nil {
					return nil, fmt.Errorf("aspect %#v: parameter %#v: %w", aspect.GetIdentifier(), name, err)
				}
				valueStr, err := eval.Repr(thread, value)
				if err != nil {
					return nil, fmt.Errorf("aspect %#v: parameter %#v: %w", aspect.GetIdentifier(), name, err)
				}
				if i > 0 {
					aspectID.WriteByte(',')
				}
				aspectID.WriteString(name)
				aspectID.WriteByte('=')
				aspectID.WriteString(valueStr)
			}
			aspectID.WriteByte(']')
		}
		aspectIDs = append(aspectIDs, eval.String(aspectID.String()))
	}
	return eval.NewImmutableList(aspectIDs), nil
}

// configureAspectAttrs computes the values of the attrs of an aspect,
// which are provided to the aspect implementation function through
// ctx.attr. Public attrs are parameters of the aspect, whose values are
// stored in AppliedAspect.parameters if they differ from their default
// values. Private attrs always use their default value. The labels
// contained in private label attrs have already been resolved by
// ConfiguredAspect.
func configureAspectAttrs[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	e configuredTargetReferenceCreatorEnvironment[TReference, TMetadata],
	thread *eval.Thread,
	analysisEncoders *Encoders[TReference],
	starlarkValueEncoders *StarlarkValueEncoders[TReference],
	aspectDefinition model_core.Message[model_starlark_pb.Aspect_DefinitionView, TReference],
	parameters model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	configuredLabelAttrs model_core.Message[protorecord.RepeatedMessage[model_analysis_pb.IndexedConfiguredLabelAttrView], TReference],
	files *labelAttrFiles[TReference, TMetadata],
) (map[string]any, error) {
	parameterValues, err := getAspectParameters(ctx, &analysisEncoders.Readers, &starlarkValueEncoders.Readers, parameters)
	if err != nil {
		return nil, err
	}

	namedAttrs := aspectDefinition.Message.GetAttrs()
	attrValues := make(map[string]any, namedAttrs.Len())
	var labelAttrs []model_starlark_pb.NamedAttrView
	var labelAttrConfigurations []model_analysis_pb.ConfiguredLabelAttrView
	remainingConfiguredLabelAttrs := configuredLabelAttrs.Message
	remainingConfiguredLabelAttrsIndex := 0
	for attrIndex, namedAttr := range namedAttrs.All() {
		if _, _, isLabelAttr := getLabelAttrOptions(namedAttr.GetAttr()); isLabelAttr {
			if remainingConfiguredLabelAttrsIndex >= remainingConfiguredLabelAttrs.Len() || remainingConfiguredLabelAttrs.At(remainingConfiguredLabelAttrsIndex).GetAttrIndex() != uint32(attrIndex) {
				return nil, fmt.Errorf("configured aspect does not contain a value for label attr %#v", namedAttr.GetName())
			}
			labelAttrs = append(labelAttrs, namedAttr)
			labelAttrConfigurations = append(labelAttrConfigurations, remainingConfiguredLabelAttrs.At(remainingConfiguredLabelAttrsIndex).GetConfigured())
			remainingConfiguredLabelAttrsIndex++
			continue
		}

		// Attrs that are not label attrs use the value of the
		// parameter if set, or their default value otherwise.
		var value eval.Value
		var err error
		if parameterValue, ok := parameterValues[namedAttr.GetName()]; ok && !strings.HasPrefix(namedAttr.GetName(), "_") {
			delete(parameterValues, namedAttr.GetName())
			value, err = model_starlark.DecodeValue[TReference, TMetadata](thread, parameterValue, nil)
		} else {
			defaultValue := namedAttr.GetAttr().GetDefault()
			if !defaultValue.IsSet() {
				return nil, fmt.Errorf("missing value for mandatory attr %#v", namedAttr.GetName())
			}
			value, err = model_starlark.DecodeValue[TReference, TMetadata](thread, model_core.Nested(aspectDefinition, defaultValue), nil)
		}
		if err != nil {
			return nil, fmt.Errorf("attr %#v: %w", namedAttr.GetName(), err)
		}
		attrValues[namedAttr.GetName()] = value
	}
	for name := range parameterValues {
		return nil, fmt.Errorf("aspect parameter %#v does not correspond to a public attr of the aspect", name)
	}
	if remainingConfiguredLabelAttrsIndex < remainingConfiguredLabelAttrs.Len() {
		return nil, fmt.Errorf("configured aspect contains a value for attr index %d, which does not refer to a label attr", remainingConfiguredLabelAttrs.At(remainingConfiguredLabelAttrsIndex).GetAttrIndex())
	}

	kwargs, err := configureResolvedLabelAttrs[TReference, TMetadata](
		ctx,
		e,
		thread,
		starlarkValueEncoders,
		model_core.Nested(aspectDefinition, slices.Values(labelAttrs)),
		model_core.Nested(configuredLabelAttrs, slices.Values(labelAttrConfigurations)),
		files,
	)
	if err != nil {
		return nil, err
	}
	for _, kwarg := range kwargs {
		attrValues[kwarg.Name] = kwarg.Value
	}
	return attrValues, nil
}

// aspectContext is the ctx object that is provided to the
// implementation function of an aspect.
type aspectContext[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	*targetContext[TReference, TMetadata]

	aspectIDs  eval.Value
	attr       eval.Value
	features   model_starlark.FeatureSet
	executable eval.Value
	file       eval.Value
	files      eval.Value
	rule       eval.Value
}

var _ eval.HasAttrs = (*aspectContext[object.GlobalReference, model_core.ReferenceMetadata])(nil)

// Repr writes the representation of the value.
func (ac *aspectContext[TReference, TMetadata]) Repr(_ *eval.Thread, printer *eval.Printer) error {
	printer.WriteString(fmt.Sprintf("<aspect ctx for %s>", ac.targetLabel.String()))
	return nil
}

func (aspectContext[TReference, TMetadata]) Type() string {
	return "ctx"
}

func (aspectContext[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (ac *aspectContext[TReference, TMetadata]) Attr(thread *eval.Thread, name string) (eval.Value, error) {
	switch name {
	case "actions":
		return &targetContextActions[TReference, TMetadata]{
			targetContext: ac.targetContext,
		}, nil
	case "aspect_ids":
		return ac.aspectIDs, nil
	case "attr":
		return ac.attr, nil
	case "bin_dir":
		configurationComponent, err := model_starlark.ConfigurationReferenceToComponent(ac.configurationReference)
		if err != nil {
			return nil, err
		}
		return model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
			"path": eval.String(model_starlark.ComponentStrBazelOut + "/" + configurationComponent + "/" + model_starlark.ComponentStrBin),
		}), nil
	case "disabled_features":
		return stringsToStarlarkList(ac.features.GetDisabled()), nil
	case "exec_groups":
		return &targetContextExecGroups[TReference, TMetadata]{
			targetContext: ac.targetContext,
		}, nil
	case "executable":
		return ac.executable, nil
	case "features":
		return stringsToStarlarkList(ac.features.GetEnabled()), nil
	case "file":
		return ac.file, nil
	case "files":
		return ac.files, nil
	case "label":
		return model_starlark.NewLabel[TReference, TMetadata](ac.targetLabel.AsResolved()), nil
	case "rule":
		return ac.rule, nil
	default:
		return nil, eval.NoSuchAttrError{Value: ac, Name: name}
	}
}

var aspectContextAttrNames = []string{
	"actions",
	"aspect_ids",
	"attr",
	"bin_dir",
	"disabled_features",
	"exec_groups",
	"executable",
	"features",
	"file",
	"files",
	"label",
	"rule",
}

func (aspectContext[TReference, TMetadata]) AttrNames(*eval.Thread) ([]string, error) {
	return aspectContextAttrNames, nil
}

// getRuleToolchainTargets obtains the toolchains that were resolved for
// all exec groups of a rule target, to which an aspect is applied. The
// toolchains are returned as targets, so that the aspect can access the
// providers of the aspects that propagate to them. Aspects propagate to
// a toolchain if their toolchains_aspects contains its toolchain type.
//
// Like Bazel, toolchains are configured in the same configuration as
// the rule target. Toolchains that were optional and not found are
// returned as None.
func getRuleToolchainTargets[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	e configuredTargetReferenceCreatorEnvironment[TReference, TMetadata],
	aspects model_core.Message[[]model_starlark_pb.AppliedAspectView, TReference],
	toolchainPropagatingAspects model_analysis_pb.AspectChain_Value_PropagatingAspectsView,
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	namedExecGroups protorecord.RepeatedMessage[model_starlark_pb.NamedExecGroupView],
	execGroups []targetContextExecGroupState,
	missingDependencies *bool,
) ([][]eval.Value, error) {
	if len(execGroups) != namedExecGroups.Len() {
		return nil, fmt.Errorf("rule has %d exec groups, while %d exec groups were configured", namedExecGroups.Len(), len(execGroups))
	}
	propagatedAspects, err := getPropagatedAspectsByEdge(aspects, toolchainPropagatingAspects)
	if err != nil {
		return nil, err
	}

	toolchainTargets := make([][]eval.Value, 0, len(execGroups))
	for execGroupIndex, execGroup := range execGroups {
		toolchains := namedExecGroups.At(execGroupIndex).GetExecGroup().GetToolchains()
		if len(execGroup.toolchainIdentifiers) != toolchains.Len() {
			return nil, fmt.Errorf("exec group %#v has %d toolchains, while %d toolchains were resolved", namedExecGroups.At(execGroupIndex).GetName(), toolchains.Len(), len(execGroup.toolchainIdentifiers))
		}
		execGroupToolchainTargets := make([]eval.Value, 0, toolchains.Len())
		for toolchainIndex, toolchainIdentifier := range execGroup.toolchainIdentifiers {
			if toolchainIdentifier == "" {
				// Toolchain was optional, and no matching
				// toolchain was found.
				execGroupToolchainTargets = append(execGroupToolchainTargets, eval.None)
				continue
			}
			toolchainLabel, err := label.NewCanonicalLabel(toolchainIdentifier)
			if err != nil {
				return nil, fmt.Errorf("invalid toolchain label %#v: %w", toolchainIdentifier, err)
			}

			targetProviders := e.GetTargetProvidersValue(
				model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) *model_analysis_pb.TargetProviders_KeyBuilder {
					return (&model_analysis_pb.TargetProviders_KeyBuilder{}).
						SetLabel(toolchainIdentifier).
						SetVariant(newTargetVariant(
							patcher, e, model_core.Patch(e, configurationReference).Merge(patcher),
							propagatedAspects(toolchains.At(toolchainIndex).GetToolchainType()),
						).Build())
				}),
			)
			if !targetProviders.IsSet() {
				*missingDependencies = true
				execGroupToolchainTargets = append(execGroupToolchainTargets, eval.None)
				continue
			}
			execGroupToolchainTargets = append(
				execGroupToolchainTargets,
				model_starlark.NewTargetReference(
					toolchainLabel.AsResolved(),
					model_starlark.NewConfiguredTargetReference[TReference, TMetadata](
						toolchainLabel,
						model_core.Nested(targetProviders, targetProviders.Message.GetProviderInstances()),
					),
				),
			)
		}
		toolchainTargets = append(toolchainTargets, execGroupToolchainTargets)
	}
	return toolchainTargets, nil
}

// aspectRuleExecGroups is the value of ctx.rule.exec_groups, providing
// access to the toolchains of all exec groups of the rule target to
// which an aspect is applied.
type aspectRuleExecGroups[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	namedExecGroups  protorecord.RepeatedMessage[model_starlark_pb.NamedExecGroupView]
	toolchainTargets [][]eval.Value
}

var _ eval.Mapping = (*aspectRuleExecGroups[object.GlobalReference, model_core.ReferenceMetadata])(nil)

func (aspectRuleExecGroups[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<ctx.rule.exec_groups>")
	return nil
}

func (aspectRuleExecGroups[TReference, TMetadata]) Type() string {
	return "ctx.rule.exec_groups"
}

func (aspectRuleExecGroups[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (eg *aspectRuleExecGroups[TReference, TMetadata]) Get(thread *eval.Thread, key eval.Value) (eval.Value, bool, error) {
	var execGroupName string
	if err := unpack.String.UnpackInto(thread, key, &execGroupName); err != nil {
		return nil, false, err
	}
	execGroupIndex, ok := sort.Find(
		eg.namedExecGroups.Len(),
		func(i int) int { return strings.Compare(execGroupName, eg.namedExecGroups.At(i).GetName()) },
	)
	if !ok {
		return nil, false, nil
	}
	return model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
		"toolchains": eg.getToolchains(execGroupIndex),
	}), true, nil
}

func (eg *aspectRuleExecGroups[TReference, TMetadata]) getToolchains(execGroupIndex int) eval.Value {
	return &aspectRuleToolchains[TReference, TMetadata]{
		toolchains:       eg.namedExecGroups.At(execGroupIndex).GetExecGroup().GetToolchains(),
		toolchainTargets: eg.toolchainTargets[execGroupIndex],
	}
}

// aspectRuleToolchains is the value of ctx.rule.toolchains and
// ctx.rule.exec_groups[name].toolchains. Unlike ctx.toolchains, which
// yields ToolchainInfo providers, it yields the toolchains as targets.
// This allows the aspect to access the providers of the aspects that
// propagate to the toolchains.
type aspectRuleToolchains[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	toolchains       protorecord.RepeatedMessage[model_starlark_pb.ToolchainTypeView]
	toolchainTargets []eval.Value
}

var _ eval.Mapping = (*aspectRuleToolchains[object.GlobalReference, model_core.ReferenceMetadata])(nil)

func (aspectRuleToolchains[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<ctx.rule.toolchains>")
	return nil
}

func (aspectRuleToolchains[TReference, TMetadata]) Type() string {
	return "ctx.rule.toolchains"
}

func (aspectRuleToolchains[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (tc *aspectRuleToolchains[TReference, TMetadata]) Get(thread *eval.Thread, v eval.Value) (eval.Value, bool, error) {
	currentFilePackage, err := model_starlark.CurrentFilePackage(thread)
	if err != nil {
		return nil, false, err
	}
	labelUnpackerInto := unpack.Stringer(model_starlark.NewLabelOrStringUnpackerInto[TReference, TMetadata](currentFilePackage))
	var toolchainType string
	if err := labelUnpackerInto.UnpackInto(thread, v, &toolchainType); err != nil {
		return nil, false, err
	}
	toolchainIndex, ok := sort.Find(
		tc.toolchains.Len(),
		func(i int) int { return strings.Compare(toolchainType, tc.toolchains.At(i).GetToolchainType()) },
	)
	if !ok {
		// Exec group does not depend on the toolchain type.
		return nil, false, nil
	}
	return tc.toolchainTargets[toolchainIndex], true, nil
}
