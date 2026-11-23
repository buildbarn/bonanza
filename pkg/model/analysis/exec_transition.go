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
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"
)

type createInitialConfigurationEnvironment[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	valueEncodingEnvironment[TReference, TMetadata]
	labelResolverEnvironment[TReference]
	getExpectedTransitionOutputEnvironment[TReference, TMetadata]
}

// initialConfigurationBuildSetting contains all of the values that were
// provided for a single build setting. Depending on whether the build
// setting type is repeatable, either the last or all values are used to
// determine the build setting's definitive value.
type initialConfigurationBuildSetting[TReference any] struct {
	expectedOutput expectedTransitionOutput[TReference]
	values         []string
}

func (c *baseComputer[TReference, TMetadata]) createInitialConfiguration(
	ctx context.Context,
	e createInitialConfigurationEnvironment[TReference, TMetadata],
	analysisEncoders *Encoders[TReference],
	starlarkValueEncoders *StarlarkValueEncoders[TReference],
	thread *eval.Thread,
	rootPackage label.CanonicalPackage,
	configuration model_analysis_pb.BuildResult_Key_ConfigurationView,
) (model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata], error) {
	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, err
	}

	// Walk over all provided build setting overrides and group all
	// values belonging to the same build setting together.
	var buildSettings []initialConfigurationBuildSetting[TReference]
	originalBuildSettingLabelIndices := map[string]int{}
	visibleBuildSettingLabelIndices := map[string]int{}
	missingDependencies := false
	for buildSettingOverride := range configuration.GetBuildSettingOverrides().Values() {
		index, ok := originalBuildSettingLabelIndices[buildSettingOverride.GetLabel()]
		if !ok {
			apparentBuildSettingLabel, err := rootPackage.AppendLabel(buildSettingOverride.GetLabel())
			if err != nil {
				return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, fmt.Errorf("invalid build setting label %#v: %w", buildSettingOverride.GetLabel(), err)
			}
			expectedOutput, err := getExpectedTransitionOutput[TReference, TMetadata](e, rootPackage, apparentBuildSettingLabel)
			if err != nil {
				if errors.Is(err, evaluation.ErrMissingDependency) {
					missingDependencies = true
					continue
				}
			}
			if !expectedOutput.isFlag {
				return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, fmt.Errorf("build setting with label %#v is not callable on the command line", expectedOutput.label)
			}
			index, ok = visibleBuildSettingLabelIndices[expectedOutput.label]
			if !ok {
				index = len(buildSettings)
				buildSettings = append(buildSettings, initialConfigurationBuildSetting[TReference]{
					expectedOutput: expectedOutput,
				})
				visibleBuildSettingLabelIndices[expectedOutput.label] = index
			}
			originalBuildSettingLabelIndices[buildSettingOverride.GetLabel()] = index
		}
		buildSettings[index].values = append(buildSettings[index].values, buildSettingOverride.GetValue())
	}
	if missingDependencies {
		return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Sort all build settings by label, as that's the order in
	// which applyTransition expects them to be to insert them into
	// the resulting configuration.
	slices.SortFunc(buildSettings, func(a, b initialConfigurationBuildSetting[TReference]) int {
		return strings.Compare(a.expectedOutput.label, b.expectedOutput.label)
	})

	labelResolver := newLabelResolver(e)
	buildSettingValuesToApply := make([]buildSettingValueToApply[TReference], 0, len(buildSettings))
	for _, buildSetting := range buildSettings {
		expectedOutput := &buildSetting.expectedOutput
		canonicalizedValue, err := expectedOutput.canonicalizer.CanonicalizeStringList(buildSetting.values, labelResolver)
		if err != nil {
			return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, fmt.Errorf("invalid values for build setting label %#v: %w", expectedOutput.label, err)
		}
		buildSettingValuesToApply = append(buildSettingValuesToApply, buildSettingValueToApply[TReference]{
			label:              expectedOutput.label,
			canonicalizedValue: canonicalizedValue,
			defaultValue:       expectedOutput.defaultValue,
		})
	}

	return c.applyTransition(
		ctx,
		thread,
		e,
		analysisEncoders,
		model_core.NewSimpleMessage[TReference](model_core_pb.DecodableReferenceView{}),
		buildSettingValuesToApply,
		/* keepExistingOverride = */ nil,
		valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil),
	)
}

func (c *baseComputer[TReference, TMetadata]) ComputeExecTransitionValue(ctx context.Context, key model_core.Message[model_analysis_pb.ExecTransition_KeyView, TReference], e ExecTransitionEnvironment[TReference, TMetadata]) (PatchedExecTransitionValue[TMetadata], error) {
	analysisEncoders, gotAnalysisEncoders := getAnalysisEncoders(e)
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)
	fileReader, gotFileReader := getFileReader(e)

	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, err
	}

	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	rootModuleValue := e.GetRootModuleValue(&model_analysis_pb.RootModule_KeyBuilder{})
	if !allBuiltinsModulesNames.IsSet() || !rootModuleValue.IsSet() || !gotAnalysisEncoders || !gotStarlarkValueEncoders || !gotFileReader {
		return PatchedExecTransitionValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	analysisReaders := &analysisEncoders.Readers
	valueReaders := &starlarkValueEncoders.Readers

	rootModuleName, err := label.NewModule(rootModuleValue.Message.GetRootModuleName())
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, fmt.Errorf("invalid root module name: %w", err)
	}
	rootPackage := rootModuleName.ToModuleInstance(nil).GetBareCanonicalRepo().GetRootPackage()

	// Determine the new target platform.
	apparentTargetPlatform, err := label.NewApparentLabel(key.Message.GetPlatformLabel())
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, fmt.Errorf("invalid target platform: %w", err)
	}
	canonicalTargetPlatform, err := label.Canonicalize(
		newLabelResolver(e),
		rootPackage.GetCanonicalRepo(),
		apparentTargetPlatform,
	)
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, fmt.Errorf("failed to resolve target platform %#v: %w", apparentTargetPlatform.String(), err)
	}

	// Determine which user defined build settings retain their
	// value in the exec configuration. Missing dependencies are
	// reported after invoking the exec transition, so that they are
	// all discovered at once.
	inputConfigurationReference := model_core.Nested(key, key.Message.GetInputConfigurationReference())
	propagatingBuildSettings, errPropagating := getExecPropagatingBuildSettings(ctx, e, analysisReaders, inputConfigurationReference)
	if errPropagating != nil && !errors.Is(errPropagating, evaluation.ErrMissingDependency) {
		return PatchedExecTransitionValue[TMetadata]{}, errPropagating
	}

	// Obtain the identifier of the Starlark transition that is used
	// for exec transitions.
	execConfigCommandLineOption := "@@bazel_tools+//command_line_option:experimental_exec_config"
	execConfigValue, err := c.getBuildSettingValue(
		ctx,
		e,
		analysisReaders,
		valueReaders,
		rootPackage,
		execConfigCommandLineOption,
		inputConfigurationReference,
	)
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, err
	}
	execConfigStr, ok, err := getStringValue(ctx, fileReader, execConfigValue)
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, fmt.Errorf("value of build setting %s: %w", execConfigCommandLineOption, err)
	}
	if !ok {
		return PatchedExecTransitionValue[TMetadata]{}, fmt.Errorf("value of build setting %s is not a string", execConfigCommandLineOption)
	}

	// Invoke the exec transition.
	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, allBuiltinsModulesNames.Message.GetBuiltinsModuleNames().ToSlice())
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, err
	}
	expectedOutputs, outputsDict, err := c.performUserDefinedTransition(
		ctx,
		e,
		analysisReaders,
		valueReaders,
		thread,
		model_core.NewSimpleMessage[TReference](protorecord.ToView((&model_starlark_pb.Transition_UserDefinedBuilder{}).SetIdentifier(execConfigStr).Build())),
		inputConfigurationReference,
		stubbedTransitionAttr{},
	)
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, err
	}
	if errPropagating != nil {
		return PatchedExecTransitionValue[TMetadata]{}, errPropagating
	}

	if l := len(outputsDict); l > 1 {
		return PatchedExecTransitionValue[TMetadata]{}, fmt.Errorf("exec transition yielded %d configurations, while exactly 1 was expected", l)
	}
	buildSettingValuesToApply, err := getCanonicalTransitionOutputValuesFromDict(thread, expectedOutputs, slices.Collect(maps.Values(outputsDict))[0])
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, err
	}

	// Inject --platforms into build setting values, as the exec
	// transition does not set it for us.
	commandLineOptionPlatformsLabelStr := commandLineOptionPlatformsLabel.String()
	platformsInsertionIndex, hasExistingPlatforms := sort.Find(
		len(buildSettingValuesToApply),
		func(i int) int {
			return strings.Compare(commandLineOptionPlatformsLabelStr, buildSettingValuesToApply[i].label)
		},
	)
	if hasExistingPlatforms {
		return PatchedExecTransitionValue[TMetadata]{}, fmt.Errorf("exec transition is overriding build setting %#v, which is not expected", commandLineOptionPlatformsLabelStr)
	}
	buildSettingValuesToApply = append(
		append(
			buildSettingValuesToApply[:platformsInsertionIndex:platformsInsertionIndex],
			buildSettingValueToApply[TReference]{
				label: commandLineOptionPlatformsLabelStr,
				canonicalizedValue: eval.NewList([]eval.Value{
					model_starlark.NewLabel[TReference, TMetadata](canonicalTargetPlatform.AsResolved()),
				}),
				// TODO: This is not correct, but likely not harmful.
				defaultValue: model_core.NewSimpleMessage[TReference](model_starlark_pb.ValueView{}),
			},
		),
		buildSettingValuesToApply[platformsInsertionIndex:]...,
	)

	// Create new configuration to include any build settings
	// yielded by the exec transition. All other build settings are
	// reset to their default values, except for user defined build
	// settings that propagate into the exec configuration.
	outputConfigurationReference, err := c.applyTransition(
		ctx,
		thread,
		e,
		analysisEncoders,
		inputConfigurationReference,
		buildSettingValuesToApply,
		func(label string) bool {
			_, ok := propagatingBuildSettings[label]
			return ok
		},
		valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil),
	)
	if err != nil {
		return PatchedExecTransitionValue[TMetadata]{}, err
	}

	return model_core.NewPatchedMessage(
		(&model_analysis_pb.ExecTransition_ValueBuilder{}).SetOutputConfigurationReference(outputConfigurationReference.Message.Build()),
		outputConfigurationReference.Patcher,
	), nil
}

// getExecPropagatingBuildSettings returns the labels of the user defined
// build settings (i.e., ones not belonging to
// @bazel_tools//command_line_option) in a configuration whose values
// need to be retained when transitioning to an exec configuration.
// These are the ones declared with scope = "universal".
//
// TODO: Build settings declared with scope = "target" should be set to
// the value of "on_leave_scope" if provided, as opposed to being reset
// to their default value.
//
// TODO: Add support for scope = "project" and scope = "exec:--<label>".
// The latter also applies to build settings that are not set in the
// input configuration.
func getExecPropagatingBuildSettings[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	e ExecTransitionEnvironment[TReference, TMetadata],
	analysisReaders *Readers[TReference],
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
) (map[string]struct{}, error) {
	commandLineOptionPackage := commandLineOptionPlatformsLabel.GetCanonicalPackage()
	propagatingBuildSettings := map[string]struct{}{}
	missingDependencies := false
	var errIter error
	for override := range btree.AllLeaves(
		ctx,
		analysisReaders.BuildSettingOverride,
		getBuildSettingOverridesFromReference(configurationReference),
		&errIter,
	) {
		overrideLabel := override.Message.GetLabel()
		buildSettingLabel, err := label.NewCanonicalLabel(overrideLabel)
		if err != nil {
			return nil, fmt.Errorf("invalid build setting label %#v: %w", overrideLabel, err)
		}
		if buildSettingLabel.GetCanonicalPackage() == commandLineOptionPackage {
			// Native options are set by the exec transition
			// itself.
			continue
		}

		targetValue := e.GetTargetValue((&model_analysis_pb.Target_KeyBuilder{}).SetLabel(overrideLabel))
		if !targetValue.IsSet() {
			missingDependencies = true
			continue
		}
		var scope model_starlark_pb.BuildSettingScopeView
		switch definition := targetValue.Message.GetDefinition(); definition.WhichKind() {
		case model_starlark_pb.Target_Definition_LabelSetting_case:
			scope = definition.GetLabelSetting().GetScope()
		case model_starlark_pb.Target_Definition_RuleTarget_case:
			buildSetting := definition.GetRuleTarget().GetBuildSetting()
			if !buildSetting.IsSet() {
				return nil, fmt.Errorf("target %#v is not a build setting", overrideLabel)
			}
			scope = buildSetting.GetScope()
		default:
			return nil, fmt.Errorf("target %#v is not a build setting", overrideLabel)
		}
		if scope.WhichKind() == model_starlark_pb.BuildSettingScope_Universal_case {
			propagatingBuildSettings[overrideLabel] = struct{}{}
		}
	}
	if errIter != nil {
		return nil, errIter
	}
	if missingDependencies {
		return nil, evaluation.ErrMissingDependency
	}
	return propagatingBuildSettings, nil
}
