package analysis

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_format "bonanza.build/pkg/model/format"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

var commandLineOptionRepoRootPackage = util.Must(label.NewCanonicalPackage("@@bazel_tools+"))

// expectedTransitionOutput contains information about a declared output
// of a transition for which the implementation function of the
// transition is expected to yield a value.
type expectedTransitionOutput[TReference any] struct {
	label         string
	canonicalizer model_starlark.BuildSettingCanonicalizer
	defaultValue  model_core.Message[model_starlark_pb.ValueView, TReference]
	isFlag        bool
}

type getExpectedTransitionOutputEnvironment[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	labelResolverEnvironment[TReference]

	CompiledBzlFileGlobalValueGetter[TReference]
	TargetValueGetter[TReference]
	VisibleTargetValueGetter[TReference, TMetadata]
}

// stringToStarlarkLabelOrNone converts a string containing a resolved
// label value to a Protobuf message of a Starlark Label object. If the
// string is empty, it is converted to None.
//
// This function can, for example, be used to convert a label setting's
// build_setting_default to a Starlark value.
func stringToStarlarkLabelOrNone(v string) *model_starlark_pb.ValueBuilder {
	builder := &model_starlark_pb.ValueBuilder{}
	if v == "" {
		return builder.SetNone((&wellknown.EmptyBuilder{}).Build())
	}
	return builder.SetLabel(v)
}

func getExpectedTransitionOutput[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](e getExpectedTransitionOutputEnvironment[TReference, TMetadata], transitionPackage label.CanonicalPackage, apparentBuildSettingLabel label.ApparentLabel) (expectedTransitionOutput[TReference], error) {
	// Resolve the actual build setting target corresponding
	// to the string value provided as part of the
	// transition definition.
	canonicalBuildSettingLabel, err := label.Canonicalize(newLabelResolver(e), transitionPackage.GetCanonicalRepo(), apparentBuildSettingLabel)
	if err != nil {
		return expectedTransitionOutput[TReference]{}, err
	}
	visibleTargetValue := e.GetVisibleTargetValue(
		model_core.NewSimplePatchedMessage[TMetadata](
			(&model_analysis_pb.VisibleTarget_KeyBuilder{}).
				SetFromPackage(canonicalBuildSettingLabel.GetCanonicalPackage().String()).
				SetToLabel(canonicalBuildSettingLabel.String()).
				SetStopAtLabelSetting(true),
		),
	)
	if !visibleTargetValue.IsSet() {
		return expectedTransitionOutput[TReference]{}, evaluation.ErrMissingDependency
	}
	visibleBuildSettingLabel := visibleTargetValue.Message.GetLabel()

	// Determine how values associated with this build
	// setting need to be canonicalized.
	targetValue := e.GetTargetValue((&model_analysis_pb.Target_KeyBuilder{}).
		SetLabel(visibleBuildSettingLabel))
	if !targetValue.IsSet() {
		return expectedTransitionOutput[TReference]{}, evaluation.ErrMissingDependency
	}
	definition := targetValue.Message.GetDefinition()
	if !definition.IsSet() {
		return expectedTransitionOutput[TReference]{}, fmt.Errorf("build setting %#v does not exist", visibleBuildSettingLabel)
	}
	targetKind := targetValue.Message.GetDefinition()
	switch targetKind.WhichKind() {
	case model_starlark_pb.Target_Definition_LabelSetting_case:
		// Build setting is a label_setting() or label_flag().
		return expectedTransitionOutput[TReference]{
			label: visibleBuildSettingLabel,
			canonicalizer: model_starlark.NewLabelBuildSettingCanonicalizer[TReference, TMetadata](
				transitionPackage,
				targetKind.GetLabelSetting().GetSingletonList(),
			),
			defaultValue: model_core.NewSimpleMessage[TReference](
				protorecord.ToView(stringToStarlarkLabelOrNone(targetKind.GetLabelSetting().GetBuildSettingDefault()).Build()),
			),
			isFlag: targetKind.GetLabelSetting().GetFlag(),
		}, nil
	case model_starlark_pb.Target_Definition_RuleTarget_case:
		// Build setting is written in Starlark.
		if !definition.GetRuleTarget().GetBuildSetting().IsSet() {
			return expectedTransitionOutput[TReference]{}, fmt.Errorf("rule %#v used by label setting %#v does not have \"build_setting\" set", definition.GetRuleTarget().GetRuleIdentifier(), visibleBuildSettingLabel)
		}
		ruleValue := e.GetCompiledBzlFileGlobalValue((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).
			SetIdentifier(targetKind.GetRuleTarget().GetRuleIdentifier()))
		if !ruleValue.IsSet() {
			return expectedTransitionOutput[TReference]{}, evaluation.ErrMissingDependency
		}
		rule := ruleValue.Message.GetGlobal().GetRule()
		if !rule.IsSet() {
			return expectedTransitionOutput[TReference]{}, fmt.Errorf("identifier %#v used by build setting %#v is not a rule", definition.GetRuleTarget().GetRuleIdentifier(), visibleBuildSettingLabel)
		}
		ruleDefinition := rule.GetDefinition()
		if !ruleDefinition.IsSet() {
			return expectedTransitionOutput[TReference]{}, fmt.Errorf("rule %#v used by build setting %#v does not have a definition", definition.GetRuleTarget().GetRuleIdentifier(), visibleBuildSettingLabel)
		}
		buildSetting := rule.GetDefinition().GetBuildSetting()
		if !buildSetting.IsSet() {
			return expectedTransitionOutput[TReference]{}, fmt.Errorf("rule %#v used by build setting %#v does not have \"build_setting\" set", targetKind.GetRuleTarget().GetRuleIdentifier(), visibleBuildSettingLabel)
		}
		buildSettingType, err := model_starlark.DecodeBuildSettingType[TReference, TMetadata](buildSetting)
		if err != nil {
			return expectedTransitionOutput[TReference]{}, fmt.Errorf("failed to decode build setting type for rule %#v used by build setting %#v: %w", targetKind.GetRuleTarget().GetRuleIdentifier(), visibleBuildSettingLabel, err)
		}
		return expectedTransitionOutput[TReference]{
			label:         visibleBuildSettingLabel,
			canonicalizer: buildSettingType.GetCanonicalizer(transitionPackage),
			defaultValue:  model_core.Nested(targetValue, targetKind.GetRuleTarget().GetBuildSetting().GetDefault()),
			isFlag:        buildSetting.GetFlag(),
		}, nil
	default:
		return expectedTransitionOutput[TReference]{}, fmt.Errorf("target %#v is not a label setting or rule target", visibleBuildSettingLabel)
	}
}

// getApparentBuildSettingLabel converts a string containing a build
// setting label to an apparent label. Bazel provides a fictive
// //command_line_option package to refer to refer to integrated command
// line options. We map it to a package under @bazel_tools containing
// regular user defined build settings.
func getApparentBuildSettingLabel(transitionPackage label.CanonicalPackage, buildSettingLabel string) (label.ApparentLabel, error) {
	pkg := transitionPackage
	if strings.HasPrefix(buildSettingLabel, "//command_line_option:") {
		pkg = commandLineOptionRepoRootPackage
	}
	return pkg.AppendLabel(buildSettingLabel)
}

func getBuildSettingOverridesFromReference[TReference any](configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference]) model_core.Message[protorecord.Repeated[model_analysis_pb.BuildSettingOverrideView], TReference] {
	if !configurationReference.Message.IsSet() {
		return model_core.Nested(configurationReference, protorecord.Repeated[model_analysis_pb.BuildSettingOverrideView]{})
	}
	// Construct a list containing a single parent node, referring
	// to the root of the configuration. Indices of references are
	// retained, so that the list can share the outgoing references
	// of the configuration reference.
	reference := configurationReference.Message
	override := protorecord.ToView(
		(&model_analysis_pb.BuildSettingOverrideBuilder{}).SetParent(
			(&model_analysis_pb.BuildSettingOverride_ParentBuilder{}).SetReference(
				protorecord.EmbedVerbatim(reference),
			).Build(),
		).Build(),
	)
	return model_core.Nested(configurationReference, protorecord.NewRepeatedFromSlice([]model_analysis_pb.BuildSettingOverrideView{override}))
}

// namedExpectedTransitionOutput contains information about a declared
// output of a transition for which the implementation function of the
// transition is expected to yield a value. It also includes the key at
// which the value is stored in the dictionary returned by the
// implementation function.
type namedExpectedTransitionOutput[TReference any] struct {
	dictKey        string
	expectedOutput expectedTransitionOutput[TReference]
}

func getCanonicalTransitionOutputValuesFromDict[TReference any](thread *eval.Thread, namedExpectedOutputs []namedExpectedTransitionOutput[TReference], outputs map[string]eval.Value) ([]buildSettingValueToApply[TReference], error) {
	if len(outputs) != len(namedExpectedOutputs) {
		return nil, fmt.Errorf("output dictionary contains %d keys, while the transition's definition only has %d outputs", len(outputs), len(namedExpectedOutputs))
	}

	values := make([]buildSettingValueToApply[TReference], 0, len(namedExpectedOutputs))
	for _, namedExpectedOutput := range namedExpectedOutputs {
		label := namedExpectedOutput.expectedOutput.label
		literalValue, ok := outputs[namedExpectedOutput.dictKey]
		if !ok {
			return nil, fmt.Errorf("no value for output %#v has been provided", label)
		}
		canonicalizedValue, err := namedExpectedOutput.expectedOutput.canonicalizer.Canonicalize(thread, literalValue)
		if err != nil {
			return nil, fmt.Errorf("failed to canonicalize output %#v: %w", label, err)
		}
		values = append(values, buildSettingValueToApply[TReference]{
			label:              label,
			canonicalizedValue: canonicalizedValue,
			defaultValue:       namedExpectedOutput.expectedOutput.defaultValue,
		})
	}
	return values, nil
}

// buildSettingValueToApply contains the value of a build setting that
// has to be inserted into the configuration. The default value of the
// build setting is also included, so that the override can be
// suppressed in case the desired value is equal to the default.
type buildSettingValueToApply[TReference any] struct {
	label              string
	canonicalizedValue eval.Value
	defaultValue       model_core.Message[model_starlark_pb.ValueView, TReference]
}

type buildSettingOverrideNode struct {
	*model_analysis_pb.BuildSettingOverrideBuilder
	firstLabel string
}

func (c *baseComputer[TReference, TMetadata]) applyTransition(
	ctx context.Context,
	thread *eval.Thread,
	e model_core.ObjectCapturer[TReference, TMetadata],
	analysisEncoders *Encoders[TReference],
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	buildSettingValuesToApply []buildSettingValueToApply[TReference],
	valueEncodingOptions *model_starlark.ValueEncodingOptions[TReference, TMetadata],
) (model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata], error) {
	analysisReaders := &analysisEncoders.Readers
	var errIter error
	existingIter, existingIterStop := iter.Pull(btree.AllLeaves(
		ctx,
		analysisReaders.BuildSettingOverride,
		getBuildSettingOverridesFromReference(configurationReference),
		func(override model_core.Message[model_analysis_pb.BuildSettingOverrideView, TReference]) (model_core_pb.DecodableReferenceView, error) {
			return override.Message.GetParent().GetReference(), nil
		},
		&errIter,
	))
	defer existingIterStop()

	treeBuilder := btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			c.chunkingParameters,
			/* isParent = */ func(node buildSettingOverrideNode) bool { return node.HasParent() },
		),
		btree.NewObjectCreatingNodeMerger(
			analysisEncoders.Encoder,
			c.referenceFormat,
			btree.Capturing(ctx, e, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], childNodes model_core.Message[[]buildSettingOverrideNode, object.LocalReference]) model_core.PatchedMessage[buildSettingOverrideNode, TMetadata] {
				firstLabel := childNodes.Message[0].firstLabel
				return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) buildSettingOverrideNode {
					return buildSettingOverrideNode{
						BuildSettingOverrideBuilder: (&model_analysis_pb.BuildSettingOverrideBuilder{}).
							SetParent((&model_analysis_pb.BuildSettingOverride_ParentBuilder{}).
								SetReference(patcher.AddDecodableReference(createdObject).Build()).
								SetFirstLabel(firstLabel).Build()),
						firstLabel: firstLabel,
					}
				})
			}),
		),
	)
	defer treeBuilder.Discard()

	existingOverride, existingOverrideOK := existingIter()
	for existingOverrideOK || len(buildSettingValuesToApply) > 0 {
		var cmp int
		if !existingOverrideOK {
			cmp = 1
		} else if len(buildSettingValuesToApply) == 0 {
			cmp = -1
		} else {
			level := existingOverride.Message.GetLeaf()
			if !level.IsSet() {
				return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, errors.New("build setting override is not a valid leaf")
			}
			cmp = strings.Compare(level.GetLabel(), buildSettingValuesToApply[0].label)
		}
		if cmp < 0 {
			// Preserve existing build setting.
			leaf := existingOverride.Message.GetLeaf()
			if !leaf.IsSet() {
				return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, errors.New("build setting override is not a valid leaf")
			}
			patchedLeaf := model_core.Patch(e, model_core.Nested(existingOverride, leaf))
			if err := treeBuilder.PushChild(model_core.NewPatchedMessage(
				buildSettingOverrideNode{
					BuildSettingOverrideBuilder: (&model_analysis_pb.BuildSettingOverrideBuilder{}).SetLeaf(patchedLeaf.Message),
					firstLabel:                  leaf.GetLabel(),
				}, patchedLeaf.Patcher,
			)); err != nil {
				return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, err
			}
		} else {
			// Either replace or remove an existing build
			// setting override, or inject a new one.
			buildSettingValueToApply := buildSettingValuesToApply[0]
			buildSettingValuesToApply = buildSettingValuesToApply[1:]
			encodedValue, err := model_starlark.EncodeValue(
				thread,
				buildSettingValueToApply.canonicalizedValue,
				/* path = */ nil,
				/* identifier = */ nil,
				valueEncodingOptions,
			)
			if err != nil {
				return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, fmt.Errorf("failed to encode \"build_setting_default\": %w", err)
			}

			// Only store the build setting override if its
			// value differs from the default value. This
			// ensures that the configuration remains
			// canonical.
			sortedEncodedValue, _ := model_core.SortAndSetReferences(encodedValue)
			encodedView := sortedEncodedValue.Decay()
			if !model_core.ViewsEqual(encodedView, buildSettingValueToApply.defaultValue) {
				if err := treeBuilder.PushChild(model_core.NewPatchedMessage(
					buildSettingOverrideNode{
						BuildSettingOverrideBuilder: (&model_analysis_pb.BuildSettingOverrideBuilder{}).
							SetLeaf((&model_analysis_pb.BuildSettingOverride_LeafBuilder{}).
								SetLabel(buildSettingValueToApply.label).
								SetValue(encodedValue.Message).Build()),
						firstLabel: buildSettingValueToApply.label,
					}, encodedValue.Patcher,
				)); err != nil {
					return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, err
				}
			} else {
				encodedValue.Discard()
			}
		}
		if cmp <= 0 {
			existingOverride, existingOverrideOK = existingIter()
		}
	}
	if errIter != nil {
		return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, errIter
	}
	buildSettingOverrides, err := treeBuilder.FinalizeList()
	if err != nil {
		return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, fmt.Errorf("failed to finalize build setting overrides: %w", err)
	}
	if len(buildSettingOverrides.Message) == 0 {
		return model_core.NewSimplePatchedMessage[TMetadata, *model_core_pb.DecodableReferenceBuilder](nil), nil
	}

	createdConfiguration, err := model_core.MarshalAndEncodeDeterministic(
		buildSettingOverrides.ToMarshaler(model_format.MessageListMarshaler[buildSettingOverrideNode]{}),
		c.referenceFormat,
		analysisEncoders.Encoder,
	)
	if err != nil {
		return model_core.PatchedMessage[*model_core_pb.DecodableReferenceBuilder, TMetadata]{}, fmt.Errorf("failed to marshal configuration: %w", err)
	}
	return model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (*model_core_pb.DecodableReferenceBuilder, error) {
		capturedConfiguration, err := createdConfiguration.Value.Capture(ctx, e)
		if err != nil {
			return nil, err
		}
		return patcher.AddDecodableReference(model_core.CopyDecodable(createdConfiguration, capturedConfiguration)), nil
	})
}

type getBuildSettingValueEnvironment[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	model_core.ExistingObjectCapturer[TReference, TMetadata]
	TargetProviderValueGetter[TReference, TMetadata]
	TargetValueGetter[TReference]
	VisibleTargetValueGetter[TReference, TMetadata]
}

var featureFlagInfoProviderIdentifier = util.Must(label.NewCanonicalStarlarkIdentifier("@@builtins_core+//:exports.bzl%FeatureFlagInfo"))

func (*baseComputer[TReference, TMetadata]) getBuildSettingValue(ctx context.Context, e getBuildSettingValueEnvironment[TReference, TMetadata], analysisReaders *Readers[TReference], valueReaders *model_starlark.ValueReaders[TReference], fromPackage label.CanonicalPackage, buildSettingLabel string, configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference]) (model_core.Message[model_starlark_pb.ValueView, TReference], error) {
	patchedConfigurationReference := model_core.Patch(e, configurationReference)
	visibleTargetValue := e.GetVisibleTargetValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.VisibleTarget_KeyBuilder{}).
				SetConfigurationReference(patchedConfigurationReference.Message).
				SetFromPackage(fromPackage.String()).
				SetToLabel(buildSettingLabel).
				SetStopAtLabelSetting(true),
			patchedConfigurationReference.Patcher,
		),
	)
	if !visibleTargetValue.IsSet() {
		return model_core.Message[model_starlark_pb.ValueView, TReference]{}, evaluation.ErrMissingDependency
	}
	visibleBuildSettingLabel := visibleTargetValue.Message.GetLabel()

	// Determine the current value of the build setting.
	if buildSettingOverride, err := btree.Find(
		ctx,
		analysisReaders.BuildSettingOverride,
		getBuildSettingOverridesFromReference(configurationReference),
		func(entry model_core.Message[model_analysis_pb.BuildSettingOverrideView, TReference]) (int, model_core_pb.DecodableReferenceView) {
			switch entry.Message.WhichLevel() {
			case model_analysis_pb.BuildSettingOverride_Leaf_case:
				return strings.Compare(visibleBuildSettingLabel, entry.Message.GetLeaf().GetLabel()), model_core_pb.DecodableReferenceView{}
			case model_analysis_pb.BuildSettingOverride_Parent_case:
				parent := entry.Message.GetParent()
				return strings.Compare(visibleBuildSettingLabel, parent.GetFirstLabel()), parent.GetReference()
			default:
				return 0, model_core_pb.DecodableReferenceView{}
			}
		},
	); err != nil {
		return model_core.Message[model_starlark_pb.ValueView, TReference]{}, err
	} else if buildSettingOverride.IsSet() {
		// Configuration contains an override for the
		// build setting. Use the value contained in the
		// configuration.
		level := buildSettingOverride.Message.GetLeaf()
		if !level.IsSet() {
			return model_core.Message[model_starlark_pb.ValueView, TReference]{}, fmt.Errorf("build setting override for label setting %#v is not a valid leaf", visibleBuildSettingLabel)
		}
		return model_core.Nested(buildSettingOverride, level.GetValue()), nil
	}

	// No override present. Obtain the default value
	// of the build setting.
	targetValue := e.GetTargetValue((&model_analysis_pb.Target_KeyBuilder{}).
		SetLabel(visibleBuildSettingLabel))
	if !targetValue.IsSet() {
		return model_core.Message[model_starlark_pb.ValueView, TReference]{}, evaluation.ErrMissingDependency
	}
	if !targetValue.Message.GetDefinition().IsSet() {
		return model_core.Message[model_starlark_pb.ValueView, TReference]{}, fmt.Errorf("build setting %#v does not exist", visibleBuildSettingLabel)
	}
	targetKind := targetValue.Message.GetDefinition()
	switch targetKind.WhichKind() {
	case model_starlark_pb.Target_Definition_LabelSetting_case:
		// Build setting is a label_setting() or
		// label_flag().
		buildSettingDefault := stringToStarlarkLabelOrNone(targetKind.GetLabelSetting().GetBuildSettingDefault())
		if targetKind.GetLabelSetting().GetSingletonList() {
			buildSettingDefault = (&model_starlark_pb.ValueBuilder{}).
				SetList((&model_starlark_pb.ListBuilder{}).
					AddElements((&model_starlark_pb.List_ElementBuilder{}).SetLeaf(buildSettingDefault.Build()).Build()).Build())
		}
		return model_core.NewSimpleMessage[TReference](protorecord.ToView(buildSettingDefault.Build())), nil
	case model_starlark_pb.Target_Definition_RuleTarget_case:
		if bs := targetKind.GetRuleTarget().GetBuildSetting(); bs.IsSet() {
			// Build setting that is written in Starlark.
			// TODO: Process build setting definitions using views.
			return model_core.Nested(targetValue, bs.GetDefault()), nil
		}

		// Not a build setting, but the target may provide
		// FeatureFlagInfo if configured.
		featureFlagInfoProviderIdentifierStr := featureFlagInfoProviderIdentifier.String()
		featureFlagProvider := e.GetTargetProviderValue(
			model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) *model_analysis_pb.TargetProvider_KeyBuilder {
				return (&model_analysis_pb.TargetProvider_KeyBuilder{}).
					SetLabel(visibleBuildSettingLabel).
					SetVariant(newTargetVariant(patcher, e, model_core.Patch(e, configurationReference).Merge(patcher), model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference]{}).Build()).
					SetProviderIdentifier(featureFlagInfoProviderIdentifierStr)
			}),
		)
		if !featureFlagProvider.IsSet() {
			return model_core.Message[model_starlark_pb.ValueView, TReference]{}, evaluation.ErrMissingDependency
		}
		featureFlagProviderFields := featureFlagProvider.Message.GetFields()
		if !featureFlagProviderFields.IsSet() {
			return model_core.Message[model_starlark_pb.ValueView, TReference]{}, fmt.Errorf("rule %#v used by build setting %#v does not have \"build_setting\" set, nor does it yield provider FeatureFlagInfo", targetKind.GetRuleTarget().GetRuleIdentifier(), visibleBuildSettingLabel)
		}
		featureFlagValue, err := model_starlark.GetStructFieldValue(
			ctx,
			valueReaders.ListView,
			model_core.Nested(featureFlagProvider, featureFlagProviderFields),
			"value",
		)
		if err != nil {
			return model_core.Message[model_starlark_pb.ValueView, TReference]{}, fmt.Errorf("failed to obtain field \"value\" of FeatureFlagInfo provider of target %#v: %w", visibleBuildSettingLabel, err)
		}
		return featureFlagValue, nil
	default:
		return model_core.Message[model_starlark_pb.ValueView, TReference]{}, fmt.Errorf("target %#v is not a build setting or rule target", visibleBuildSettingLabel)
	}
}

type performUserDefinedTransitionEnvironment[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] interface {
	model_core.ObjectManager[TReference, TMetadata]
	FileCreationParametersObjectGetter
	getBuildSettingValueEnvironment[TReference, TMetadata]
	getExpectedTransitionOutputEnvironment[TReference, TMetadata]
	loadBzlGlobalsEnvironment[TReference]
}

func (c *baseComputer[TReference, TMetadata]) performUserDefinedTransition(
	ctx context.Context,
	e performUserDefinedTransitionEnvironment[TReference, TMetadata],
	analysisReaders *Readers[TReference],
	valueReaders *model_starlark.ValueReaders[TReference],
	thread *eval.Thread,
	transition model_core.Message[model_starlark_pb.Transition_UserDefinedView, TReference],
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	attrParameter eval.Value,
) ([]namedExpectedTransitionOutput[TReference], map[string]map[string]eval.Value, error) {
	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	if !allBuiltinsModulesNames.IsSet() {
		return nil, nil, evaluation.ErrMissingDependency
	}

	var transitionDefinition model_core.Message[model_starlark_pb.Transition_UserDefined_DefinitionView, TReference]
	switch transition.Message.WhichKind() {
	case model_starlark_pb.Transition_UserDefined_Identifier_case:
		transitionIdentifier, err := label.NewCanonicalStarlarkIdentifier(transition.Message.GetIdentifier())
		if err != nil {
			return nil, nil, fmt.Errorf("invalid transition identifier: %w", err)
		}

		transitionValue := e.GetCompiledBzlFileGlobalValue((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).
			SetIdentifier(transitionIdentifier.String()))
		if !transitionValue.IsSet() {
			return nil, nil, evaluation.ErrMissingDependency
		}
		global := transitionValue.Message.GetGlobal()
		if global.WhichKind() != model_starlark_pb.Value_Transition_case {
			return nil, nil, fmt.Errorf("%#v is not a transition", transitionIdentifier.String())
		}
		globalTransition := global.GetTransition()
		if globalTransition.WhichKind() != model_starlark_pb.Transition_UserDefined_case {
			return nil, nil, fmt.Errorf("%#v is not a user-defined transition", transitionIdentifier.String())
		}
		userDefined := globalTransition.GetUserDefined()
		if userDefined.WhichKind() != model_starlark_pb.Transition_UserDefined_Definition_case {
			return nil, nil, fmt.Errorf("%#v is not a user-defined transition definition", transitionIdentifier.String())
		}
		transitionDefinition = model_core.Nested(transitionValue, userDefined.GetDefinition())
	case model_starlark_pb.Transition_UserDefined_Definition_case:
		transitionDefinition = model_core.Nested(transition, transition.Message.GetDefinition())
	default:
		return nil, nil, errors.New("user-defined transition has an unknown type")
	}

	transitionPackageStr := transitionDefinition.Message.GetCanonicalPackage()
	transitionPackage, err := label.NewCanonicalPackage(transitionPackageStr)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid canonical package %#v: %w", transitionPackageStr, err)
	}
	transitionRepo := transitionPackage.GetCanonicalRepo()

	// Collect inputs to provide to the implementation function.
	missingDependencies := false
	inputs := eval.NewDict()
	for _, input := range transitionDefinition.Message.GetInputs() {
		// Resolve the actual build setting target corresponding
		// to the string value provided as part of the
		// transition definition.
		apparentBuildSettingLabel, err := getApparentBuildSettingLabel(transitionPackage, input)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid build setting label %#v: %w", input, err)
		}
		canonicalBuildSettingLabel, err := label.Canonicalize(newLabelResolver(e), transitionRepo, apparentBuildSettingLabel)
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				missingDependencies = true
				continue
			}
			return nil, nil, err
		}

		encodedValue, err := c.getBuildSettingValue(
			ctx,
			e,
			analysisReaders,
			valueReaders,
			// TODO: Is this the right package? Shouldn't we
			// use the package in which the transition is
			// declared?
			canonicalBuildSettingLabel.GetCanonicalPackage(),
			canonicalBuildSettingLabel.String(),
			configurationReference,
		)
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				missingDependencies = true
				continue
			}
			return nil, nil, err
		}

		v, err := model_starlark.DecodeValue[TReference, TMetadata](
			thread, encodedValue,
			/* currentIdentifier = */ nil,
		)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to decode value for input %#v: %w", input, err)
		}
		if err := inputs.SetKey(thread, eval.String(input), v); err != nil {
			return nil, nil, err
		}
	}

	// Preprocess the outputs that we expect to see.
	expectedOutputs := make([]namedExpectedTransitionOutput[TReference], 0, len(transitionDefinition.Message.GetOutputs()))
	expectedOutputLabels := make(map[string]string, len(transitionDefinition.Message.GetOutputs()))
	for _, output := range transitionDefinition.Message.GetOutputs() {
		apparentBuildSettingLabel, err := getApparentBuildSettingLabel(transitionPackage, output)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid build setting label %#v: %w", output, err)
		}
		expectedOutput, err := getExpectedTransitionOutput[TReference, TMetadata](
			e,
			transitionPackage,
			apparentBuildSettingLabel,
		)
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				missingDependencies = true
				continue
			}
		}
		if existing, ok := expectedOutputLabels[expectedOutput.label]; ok {
			return nil, nil, fmt.Errorf("outputs %#v and %#v both refer to build setting %#v", existing, output, expectedOutput.label)
		}
		expectedOutputLabels[expectedOutput.label] = output
		expectedOutputs = append(expectedOutputs, namedExpectedTransitionOutput[TReference]{
			dictKey:        output,
			expectedOutput: expectedOutput,
		})
	}
	slices.SortFunc(expectedOutputs, func(a, b namedExpectedTransitionOutput[TReference]) int {
		return strings.Compare(a.expectedOutput.label, b.expectedOutput.label)
	})

	if missingDependencies {
		return nil, nil, evaluation.ErrMissingDependency
	}

	// Invoke transition implementation function.
	outputs, err := eval.Call(thread, model_starlark.DecodeFunction[TReference, TMetadata](model_core.Nested(transitionDefinition, transitionDefinition.Message.GetImplementation())), eval.Args{Positional: /* args = */ []eval.Value{
		inputs,
		attrParameter,
	}, Named:/* kwargs = */ nil})
	if err != nil {
		if errors.Is(err, errTransitionDependsOnAttrs) {
			return nil, nil, err
		}
		return nil, nil, formatStarlarkError(err)
	}

	// Process return value of transition implementation function.
	var outputsDict map[string]map[string]eval.Value
	switch typedOutputs := outputs.(type) {
	case eval.List, eval.Tuple:
		// 1:2+ transition in the form of a list.
		var outputsList []map[string]eval.Value
		if err := unpack.List(unpack.Dict(unpack.String, unpack.Any)).UnpackInto(thread, typedOutputs, &outputsList); err != nil {
			return nil, nil, err
		}
		outputsDict = make(map[string]map[string]eval.Value, len(outputsList))
		for i, outputs := range outputsList {
			outputsDict[strconv.FormatInt(int64(i), 10)] = outputs
		}
	case eval.Dict:
		// If the implementation function returns a dict, this
		// can either be a 1:1 transition or a 1:2+ transition
		// in the form of a dictionary of dictionaries. Check
		// whether the return value is a dict of dicts.
		gotEntries := false
		dictOfDicts := true
		var errIter error
		for _, value := range typedOutputs.Items(thread, &errIter) {
			gotEntries = true
			if _, ok := value.(eval.Dict); !ok {
				dictOfDicts = false
				break
			}
		}
		if errIter != nil {
			return nil, nil, errIter
		}
		if gotEntries && dictOfDicts {
			// 1:2+ transition in the form of a dictionary.
			if err := unpack.Dict(unpack.String, unpack.Dict(unpack.String, unpack.Any)).UnpackInto(thread, typedOutputs, &outputsDict); err != nil {
				return nil, nil, err
			}
		} else {
			// 1:1 transition. These are implicitly converted to a
			// singleton list.
			var outputs map[string]eval.Value
			if err := unpack.Dict(unpack.String, unpack.Any).UnpackInto(thread, typedOutputs, &outputs); err != nil {
				return nil, nil, err
			}
			outputsDict = map[string]map[string]eval.Value{
				"0": outputs,
			}
		}
	default:
		return nil, nil, errors.New("transition did not yield a list or dict")
	}
	return expectedOutputs, outputsDict, nil
}

type performAndApplyUserDefinedTransitionResult[TMetadata model_core.ReferenceMetadata] = model_core.PatchedMessage[*model_analysis_pb.UserDefinedTransition_Value_SuccessBuilder, TMetadata]

func (c *baseComputer[TReference, TMetadata]) performAndApplyUserDefinedTransition(ctx context.Context, e performUserDefinedTransitionEnvironment[TReference, TMetadata], analysisEncoders *Encoders[TReference], starlarkValueEncoders *StarlarkValueEncoders[TReference], transition model_core.Message[model_starlark_pb.Transition_UserDefinedView, TReference], configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference], attrParameter eval.Value) (performAndApplyUserDefinedTransitionResult[TMetadata], error) {
	analysisReaders := &analysisEncoders.Readers
	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return performAndApplyUserDefinedTransitionResult[TMetadata]{}, err
	}

	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	if !allBuiltinsModulesNames.IsSet() {
		return performAndApplyUserDefinedTransitionResult[TMetadata]{}, evaluation.ErrMissingDependency
	}
	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, allBuiltinsModulesNames.Message.GetBuiltinsModuleNames())
	if err != nil {
		return performAndApplyUserDefinedTransitionResult[TMetadata]{}, err
	}

	expectedOutputs, outputsDict, err := c.performUserDefinedTransition(ctx, e, analysisReaders, &starlarkValueEncoders.Readers, thread, transition, configurationReference, attrParameter)
	if err != nil {
		return performAndApplyUserDefinedTransitionResult[TMetadata]{}, err
	}

	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	success := &model_analysis_pb.UserDefinedTransition_Value_SuccessBuilder{}
	for i, key := range slices.Sorted(maps.Keys(outputsDict)) {
		buildSettingValuesToApply, err := getCanonicalTransitionOutputValuesFromDict(thread, expectedOutputs, outputsDict[key])
		if err != nil {
			return performAndApplyUserDefinedTransitionResult[TMetadata]{}, fmt.Errorf("key %#v: %w", i, err)
		}
		outputConfigurationReference, err := c.applyTransition(
			ctx,
			thread,
			e,
			analysisEncoders,
			configurationReference,
			buildSettingValuesToApply,
			valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil),
		)
		if err != nil {
			return performAndApplyUserDefinedTransitionResult[TMetadata]{}, fmt.Errorf("key %#v: %w", i, err)
		}
		success.AddEntries((&model_analysis_pb.UserDefinedTransition_Value_Success_EntryBuilder{}).
			SetKey(key).
			SetOutputConfigurationReference(outputConfigurationReference.Merge(patcher).Build()).Build())
	}
	return model_core.NewPatchedMessage(success, patcher), nil
}

type performUserDefinedTransitionCachedEnvironment[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] interface {
	performUserDefinedTransitionEnvironment[TReference, TMetadata]

	UserDefinedTransitionValueGetter[TReference, TMetadata]
}

type transitionResult[TReference any] = model_core.Message[model_analysis_pb.UserDefinedTransition_Value_SuccessView, TReference]

func singleTransitionResult[TReference any](reference model_core.Message[model_core_pb.DecodableReferenceView, TReference]) transitionResult[TReference] {
	// The outgoing reference table is shared with the input, so the
	// embedded configuration reference keeps its indices.
	success := (&model_analysis_pb.UserDefinedTransition_Value_SuccessBuilder{}).
		AddEntries((&model_analysis_pb.UserDefinedTransition_Value_Success_EntryBuilder{}).
			SetOutputConfigurationReference(protorecord.EmbedVerbatim(reference.Message)).Build())
	return model_core.Nested(reference, protorecord.ToView(success.Build()))
}

func (c *baseComputer[TReference, TMetadata]) performUserDefinedTransitionCached(
	ctx context.Context,
	e performUserDefinedTransitionCachedEnvironment[TReference, TMetadata],
	analysisEncoders *Encoders[TReference],
	starlarkValueEncoders *StarlarkValueEncoders[TReference],
	transition model_core.Message[model_starlark_pb.Transition_UserDefinedView, TReference],
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	attrParameter eval.Value,
) (transitionResult[TReference], error) {
	switch transition.Message.WhichKind() {
	case model_starlark_pb.Transition_UserDefined_Identifier_case:
		// First attempt to call into the UserDefinedTransition
		// function. This function is capable of computing transitions
		// that don't depend on the "attr" parameter.
		patchedConfigurationReference := model_core.Patch(e, configurationReference)
		transitionValue := e.GetUserDefinedTransitionValue(
			model_core.NewPatchedMessage(
				(&model_analysis_pb.UserDefinedTransition_KeyBuilder{}).
					SetTransitionIdentifier(transition.Message.GetIdentifier()).
					SetInputConfigurationReference(patchedConfigurationReference.Message),
				patchedConfigurationReference.Patcher,
			),
		)
		if !transitionValue.IsSet() {
			return transitionResult[TReference]{}, evaluation.ErrMissingDependency
		}

		result := transitionValue.Message
		switch result.WhichResult() {
		case model_analysis_pb.UserDefinedTransition_Value_TransitionDependsOnAttrs_case:
			// It turns out this user defined transition
			// accesses the "attr" parameter. This prevents
			// it from getting cached.
		case model_analysis_pb.UserDefinedTransition_Value_Success_case:
			return model_core.Nested(transitionValue, result.GetSuccess()), nil
		default:
			return transitionResult[TReference]{}, errors.New("unexpected user defined transition result type")
		}
	case model_starlark_pb.Transition_UserDefined_Definition_case:
		// User defined transition was declared inline, meaning
		// it does not have an identifier. This prevents us from
		// calling the UserDefinedTransition function, as it
		// expects an identifier.
	default:
		return transitionResult[TReference]{}, errors.New("user-defined transition has an unknown type")
	}

	success, err := c.performAndApplyUserDefinedTransition(
		ctx,
		e,
		analysisEncoders,
		starlarkValueEncoders,
		transition,
		configurationReference,
		attrParameter,
	)
	if err != nil {
		return transitionResult[TReference]{}, err
	}
	return model_core.Unpatch(e, model_core.BuildPatched(success)).Decay(), nil
}

type performTransitionEnvironment[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] interface {
	performUserDefinedTransitionCachedEnvironment[TReference, TMetadata]

	ExecTransitionValueGetter[TReference, TMetadata]
}

func (c *baseComputer[TReference, TMetadata]) performTransition(
	ctx context.Context,
	e performTransitionEnvironment[TReference, TMetadata],
	analysisEncoders *Encoders[TReference],
	starlarkValueEncoders *StarlarkValueEncoders[TReference],
	transition model_core.Message[model_starlark_pb.TransitionView, TReference],
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	attrParameter eval.Value,
	execGroupPlatformLabels map[string]string,
) (transitionResult[TReference], bool, error) {
	if transition.Message.WhichKind() == model_starlark_pb.Transition_UserDefined_case {
		configurationReferences, err := c.performUserDefinedTransitionCached(
			ctx,
			e,
			analysisEncoders,
			starlarkValueEncoders,
			model_core.Nested(transition, transition.Message.GetUserDefined()),
			configurationReference,
			attrParameter,
		)
		return configurationReferences, true, err
	}
	configurationReferences, err := performBuiltinTransition(e, transition, configurationReference, execGroupPlatformLabels)
	return configurationReferences, false, err
}

type performBuiltinTransitionEnvironment[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] interface {
	model_core.ObjectManager[TReference, TMetadata]
	ExecTransitionValueGetter[TReference, TMetadata]
}

// performBuiltinTransition applies a transition that is not user
// defined (e.g., "exec", "target", config.none()). These transitions
// never yield more than one configuration, and don't depend on the
// values of any attrs.
func performBuiltinTransition[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	e performBuiltinTransitionEnvironment[TReference, TMetadata],
	transition model_core.Message[model_starlark_pb.TransitionView, TReference],
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	execGroupPlatformLabels map[string]string,
) (transitionResult[TReference], error) {
	switch transition.Message.WhichKind() {
	case model_starlark_pb.Transition_ExecGroup_case:
		execGroup := transition.Message.GetExecGroup()
		platformLabel, ok := execGroupPlatformLabels[execGroup]
		if !ok {
			return transitionResult[TReference]{}, fmt.Errorf("unknown exec group %#v", execGroup)
		}

		inputConfigurationReference := model_core.Patch(e, configurationReference)
		execTransition := e.GetExecTransitionValue(
			model_core.NewPatchedMessage(
				(&model_analysis_pb.ExecTransition_KeyBuilder{}).
					SetPlatformLabel(platformLabel).
					SetInputConfigurationReference(inputConfigurationReference.Message),
				inputConfigurationReference.Patcher,
			),
		)
		if !execTransition.IsSet() {
			return transitionResult[TReference]{}, evaluation.ErrMissingDependency
		}

		return singleTransitionResult(model_core.Nested(execTransition, execTransition.Message.GetOutputConfigurationReference())), nil
	case model_starlark_pb.Transition_None_case:
		// Use the empty configuration.
		return singleTransitionResult(model_core.NewSimpleMessage[TReference](model_core_pb.DecodableReferenceView{})), nil
	case model_starlark_pb.Transition_Target_case:
		// Don't transition. Use the current target.
		return singleTransitionResult(configurationReference), nil
	case model_starlark_pb.Transition_Unconfigured_case:
		// Leave targets unconfigured.
		return model_core.NewSimpleMessage[TReference](model_analysis_pb.UserDefinedTransition_Value_SuccessView{}), nil
	case model_starlark_pb.Transition_UserDefined_case:
		return transitionResult[TReference]{}, errors.New("user-defined transitions cannot be used in this context")
	default:
		return transitionResult[TReference]{}, errors.New("unknown transition type")
	}
}

func (c *baseComputer[TReference, TMetadata]) ComputeUserDefinedTransitionValue(ctx context.Context, key model_core.Message[model_analysis_pb.UserDefinedTransition_KeyView, TReference], e UserDefinedTransitionEnvironment[TReference, TMetadata]) (PatchedUserDefinedTransitionValue[TMetadata], error) {
	analysisEncoders, gotAnalysisEncoders := getAnalysisEncoders(e)
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)

	if !gotAnalysisEncoders || !gotStarlarkValueEncoders {
		return PatchedUserDefinedTransitionValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	entries, err := c.performAndApplyUserDefinedTransition(
		ctx,
		e,
		analysisEncoders,
		starlarkValueEncoders,
		model_core.NewSimpleMessage[TReference](protorecord.ToView((&model_starlark_pb.Transition_UserDefinedBuilder{}).
			SetIdentifier(key.Message.GetTransitionIdentifier()).Build())),
		model_core.Nested(key, key.Message.GetInputConfigurationReference()),
		stubbedTransitionAttr{},
	)
	if err != nil {
		if errors.Is(err, errTransitionDependsOnAttrs) {
			// Can't compute the transition indepently of
			// the rule in which it is referenced. Return
			// this to the caller, so that it can apply the
			// transition directly.
			return model_core.NewSimplePatchedMessage[TMetadata](
				(&model_analysis_pb.UserDefinedTransition_ValueBuilder{}).SetTransitionDependsOnAttrs((&wellknown.EmptyBuilder{}).Build()),
			), nil
		}
		return PatchedUserDefinedTransitionValue[TMetadata]{}, err
	}

	return model_core.NewPatchedMessage(
		(&model_analysis_pb.UserDefinedTransition_ValueBuilder{}).SetSuccess(entries.Message.Build()),
		entries.Patcher,
	), nil
}

type stubbedTransitionAttr struct{}

var _ eval.HasAttrs = stubbedTransitionAttr{}

// Repr writes the representation of the value.
func (stubbedTransitionAttr) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<transition_attr>")
	return nil
}

func (stubbedTransitionAttr) Type() string {
	return "transition_attr"
}

func (stubbedTransitionAttr) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

var errTransitionDependsOnAttrs = errors.New("transition depends on rule attrs, which are not available in this context")

func (stubbedTransitionAttr) Attr(*eval.Thread, string) (eval.Value, error) {
	return nil, errTransitionDependsOnAttrs
}

func (stubbedTransitionAttr) AttrNames(*eval.Thread) ([]string, error) {
	return nil, errTransitionDependsOnAttrs
}
