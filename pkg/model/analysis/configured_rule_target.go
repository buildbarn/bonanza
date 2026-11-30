package analysis

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sort"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_command "bonanza.build/pkg/model/command"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/inlinedtree"
	model_encoding "bonanza.build/pkg/model/encoding"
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
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem"
	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/buildbarn/go-cdc"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
)

// ruleTargetAnalysis holds the state that is used while analyzing a
// rule target. The analysis is performed in multiple phases, each of
// which may detect that dependencies are missing. Phases continue
// processing all attrs if dependencies are missing, so that all
// missing dependencies are requested in as few restarts as possible.
type ruleTargetAnalysis[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	computer               *baseComputer[TReference, TMetadata]
	context                context.Context
	environment            ConfiguredTargetEnvironment[TReference, TMetadata]
	thread                 *eval.Thread
	starlarkValueEncoders  *StarlarkValueEncoders[TReference]
	analysisEncoders       *Encoders[TReference]
	targetLabel            label.CanonicalLabel
	ruleIdentifier         label.CanonicalStarlarkIdentifier
	ruleDefinition         model_core.Message[model_starlark_pb.Rule_DefinitionView, TReference]
	ruleTarget             model_core.Message[model_starlark_pb.RuleTargetView, TReference]
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference]
	outputRegistrar        *targetOutputRegistrar[TReference, TMetadata]

	missingDependencies bool

	// Values that are provided to transitions and the rule
	// implementation function.
	attrValues               map[string]any
	edgeTransitionAttrValues map[string]any
	files                    *labelAttrFiles[TReference, TMetadata]

	// If set, aspects that are being applied to the rule target,
	// and need to be propagated to the targets referenced by its
	// label attrs, keyed by attr name.
	propagatedAspects func(attrName string) model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference]
	outputsValues     map[string]any
	splitAttrValues   map[string]any
}

// getPropagatedAspects returns the aspects that need to be applied to
// the targets referenced by a label attr of the rule.
func (a *ruleTargetAnalysis[TReference, TMetadata]) getPropagatedAspects(attrName string) model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference] {
	if a.propagatedAspects == nil {
		return model_core.NewSimpleMessage[TReference](protorecord.Repeated[model_starlark_pb.AppliedAspectView]{})
	}
	return a.propagatedAspects(attrName)
}

// getAspectParameters computes the parameters of an aspect that is
// applied to the targets referenced by a label attr of the rule. The
// values are taken from the attrs of the rule target with the same
// names as the public attrs of the aspect.
func (a *ruleTargetAnalysis[TReference, TMetadata]) getAspectParameters(
	aspect model_core.Message[model_analysis_pb.LabelAttrAspects_Value_AspectView, TReference],
	valueEncodingOptions *model_starlark.ValueEncodingOptions[TReference, TMetadata],
) (*model_core.Decodable[model_core.CreatedObject[TMetadata]], error) {
	return encodeAspectParameters(
		a.thread,
		a.computer.referenceFormat,
		a.analysisEncoders.Encoder,
		valueEncodingOptions,
		aspect,
		func(publicAttr model_starlark_pb.NamedAttrView) (eval.Value, error) {
			attrValue, ok := a.attrValues[publicAttr.GetName()]
			if !ok {
				return nil, fmt.Errorf("aspect %#v requires rule %#v to have attr %#v", aspect.Message.GetIdentifier(), a.ruleIdentifier.String(), publicAttr.GetName())
			}
			value, ok := attrValue.(eval.Value)
			if !ok {
				return nil, fmt.Errorf("value of attr %#v is not a Starlark value", publicAttr.GetName())
			}
			return value, nil
		},
	)
}

// getLabelAttrAspects returns the aspects that need to be applied to
// the targets referenced by a label attr of the rule. These are the
// aspects that are propagated along the attr, followed by the aspects
// listed in attr.label(aspects = ...). Aspects that occur multiple
// times with identical parameters are only applied once.
func (a *ruleTargetAnalysis[TReference, TMetadata]) getLabelAttrAspects(namedAttr model_starlark_pb.NamedAttrView) (model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference], error) {
	propagatedAspects := a.getPropagatedAspects(namedAttr.GetName())
	labelOptions, _, _ := getLabelAttrOptions(namedAttr.GetAttr())
	attrAspectIdentifiers := labelOptions.GetAspects()
	if len(attrAspectIdentifiers) == 0 {
		return propagatedAspects, nil
	}

	e := a.environment
	labelAttrAspects := e.GetLabelAttrAspectsValue((&model_analysis_pb.LabelAttrAspects_KeyBuilder{}).
		SetAspectIdentifiers(attrAspectIdentifiers))
	valueEncodingOptionsFactory, err := a.computer.newValueEncodingOptionsFactory(e, a.starlarkValueEncoders)
	if err != nil {
		return model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference]{}, err
	}
	if !labelAttrAspects.IsSet() {
		return model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference]{}, evaluation.ErrMissingDependency
	}

	// Compute the parameters of the aspects listed by the attr.
	valueEncodingOptions := valueEncodingOptionsFactory.newValueEncodingOptions(a.context, nil)
	attrAspectParameters := make([]*model_core.Decodable[model_core.CreatedObject[TMetadata]], 0, labelAttrAspects.Message.GetAspects().Len())
	for aspect := range labelAttrAspects.Message.GetAspects().Values() {
		parameters, err := a.getAspectParameters(model_core.Nested(labelAttrAspects, aspect), valueEncodingOptions)
		if err != nil {
			return model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference]{}, err
		}
		attrAspectParameters = append(attrAspectParameters, parameters)
	}

	patchedAspects, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (protorecord.Built[protorecord.Repeated[model_starlark_pb.AppliedAspectView]], error) {
		aspects := make([]protorecord.Built[model_starlark_pb.AppliedAspectView], 0, propagatedAspects.Message.Len()+len(attrAspectParameters))
		createMetadata := model_core.NewExistingObjectMetadataCreator(propagatedAspects.OutgoingReferences, e)
		for aspect := range propagatedAspects.Message.Values() {
			aspects = append(aspects, model_core.EmbedView(patcher, model_core.Nested(propagatedAspects, aspect), createMetadata))
		}
		for i, aspect := range labelAttrAspects.Message.GetAspects().All() {
			appliedAspect := (&model_starlark_pb.AppliedAspectBuilder{}).SetIdentifier(aspect.GetIdentifier())
			if parameters := attrAspectParameters[i]; parameters != nil {
				captured, err := parameters.Value.Capture(a.context, e)
				if err != nil {
					return protorecord.Built[protorecord.Repeated[model_starlark_pb.AppliedAspectView]]{}, err
				}
				appliedAspect.SetParameters(patcher.AddDecodableReference(model_core.CopyDecodable(*parameters, captured)).Build())
			}
			aspects = append(aspects, appliedAspect.Build())
		}
		return protorecord.BuildList(aspects), nil
	})
	if err != nil {
		return model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference]{}, err
	}
	aspects := model_core.Unpatch(e, patchedAspects).Decay()

	// Remove duplicate aspects. It is an error for an aspect to
	// occur multiple times with different parameters.
	type seenAspect struct {
		hasParameters bool
		parameters    model_core.Decodable[TReference]
	}
	seenAspects := make(map[string]seenAspect, aspects.Message.Len())
	deduplicatedAspects := make([]model_starlark_pb.AppliedAspectView, 0, aspects.Message.Len())
	for _, aspect := range aspects.Message.All() {
		var current seenAspect
		if aspectParameters := aspect.GetParameters(); aspectParameters.IsSet() {
			parameters, err := model_core.FlattenDecodableReference(model_core.Nested(aspects, aspectParameters))
			if err != nil {
				return model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference]{}, fmt.Errorf("invalid parameters of aspect %#v: %w", aspect.GetIdentifier(), err)
			}
			current = seenAspect{hasParameters: true, parameters: parameters}
		}
		if previous, ok := seenAspects[aspect.GetIdentifier()]; ok {
			if previous.hasParameters != current.hasParameters ||
				(current.hasParameters &&
					(previous.parameters.Value.GetLocalReference() != current.parameters.Value.GetLocalReference() ||
						!bytes.Equal(previous.parameters.GetDecodingParameters(), current.parameters.GetDecodingParameters()))) {
				return model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference]{}, fmt.Errorf("aspect %#v is applied multiple times with different parameters", aspect.GetIdentifier())
			}
			continue
		}
		seenAspects[aspect.GetIdentifier()] = current
		deduplicatedAspects = append(deduplicatedAspects, aspect)
	}
	return model_core.Nested(aspects, protorecord.NewRepeatedFromSlice(deduplicatedAspects)), nil
}

// attrs iterates over all attrs of the rule, providing the value of the
// attr in the rule target if the attr is public.
func (a *ruleTargetAnalysis[TReference, TMetadata]) attrs() iter.Seq2[model_starlark_pb.NamedAttrView, model_core.Message[model_starlark_pb.RuleTarget_PublicAttrValueView, TReference]] {
	return func(yield func(model_starlark_pb.NamedAttrView, model_core.Message[model_starlark_pb.RuleTarget_PublicAttrValueView, TReference]) bool) {
		// The number of public attr values has already been
		// validated by getConfigurationFreeAttrValues().
		publicAttrValues := a.ruleTarget.Message.GetPublicAttrValues()
		publicAttrValuesIndex := 0
		for namedAttr := range a.ruleDefinition.Message.GetAttrs().Values() {
			var publicAttrValue model_starlark_pb.RuleTarget_PublicAttrValueView
			if !strings.HasPrefix(namedAttr.GetName(), "_") {
				publicAttrValue = publicAttrValues.At(publicAttrValuesIndex)
				publicAttrValuesIndex++
			}
			if !yield(namedAttr, model_core.Nested(a.ruleTarget, publicAttrValue)) {
				return
			}
		}
	}
}

// configureNonLabelAttrs computes the values of attrs that are not
// label attrs, but whose values depend on the configuration due to them
// using select(). Values of output attrs are registered as outputs of
// the target.
func (a *ruleTargetAnalysis[TReference, TMetadata]) configureNonLabelAttrs() error {
	targetPackage := a.targetLabel.GetCanonicalPackage()
	thread := a.thread
	for namedAttr, publicAttrValue := range a.attrs() {
		if _, ok := a.attrValues[namedAttr.GetName()]; ok {
			// Attr was already computed previously.
			continue
		}
		if _, _, isLabelAttr := getLabelAttrOptions(namedAttr.GetAttr()); isLabelAttr {
			continue
		}

		valueParts, _, err := getAttrValueParts(
			a.environment,
			a.configurationReference,
			targetPackage,
			model_core.Nested(a.ruleDefinition, namedAttr),
			publicAttrValue,
		)
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				a.missingDependencies = true
				continue
			}
			return err
		}

		var attrValueBuilder model_starlark.AttrValueBuilder
		var attrOutputs []eval.Value
		for _, valuePart := range valueParts {
			decodedPart, err := model_starlark.DecodeAttrValuePart[TReference, TMetadata](
				thread, valuePart,
				a.starlarkValueEncoders.newValueDecodingOptions(func(resolvedLabel label.ResolvedLabel) (eval.Value, error) {
					switch namedAttr.GetAttr().WhichType() {
					case model_starlark_pb.Attr_Output_case, model_starlark_pb.Attr_OutputList_case:
						canonicalLabel, err := resolvedLabel.AsCanonical()
						if err != nil {
							return nil, err
						}
						canonicalPackage := canonicalLabel.GetCanonicalPackage()
						if canonicalPackage != targetPackage {
							return nil, fmt.Errorf("output attr %#v contains to label %#v, which refers to a different package", namedAttr.GetName(), canonicalLabel.String())
						}
						f, err := a.outputRegistrar.registerOutput(canonicalLabel.GetTargetName(), nil, model_starlark_pb.File_Owner_FILE)
						if err != nil {
							return nil, fmt.Errorf("output attr %#v: %w", namedAttr.GetName(), err)
						}
						attrOutputs = append(attrOutputs, f)
						return model_starlark.NewLabel[TReference, TMetadata](resolvedLabel), nil
					default:
						return nil, fmt.Errorf("value of attr %#v contains labels, which is not expected for this type", namedAttr.GetName())
					}
				}),
			)
			if err != nil {
				return err
			}
			if err := attrValueBuilder.Add(thread, decodedPart); err != nil {
				return err
			}
		}
		attrValue, err := attrValueBuilder.Build(thread)
		if err != nil {
			return err
		}
		a.attrValues[namedAttr.GetName()] = attrValue
		a.edgeTransitionAttrValues[namedAttr.GetName()] = attrValue

		switch namedAttr.GetAttr().WhichType() {
		case model_starlark_pb.Attr_Output_case:
			switch len(attrOutputs) {
			case 0:
				a.outputsValues[namedAttr.GetName()] = eval.None
			case 1:
				a.outputsValues[namedAttr.GetName()] = attrOutputs[0]
			default:
				return fmt.Errorf("value of attr %#v contains multiple labels, which is not expected for attrs of type output", namedAttr.GetName())
			}
		case model_starlark_pb.Attr_OutputList_case:
			a.outputsValues[namedAttr.GetName()] = eval.NewList(attrOutputs)
		}
	}
	return nil
}

// stringsToStarlarkList converts a list of Go strings to a Starlark
// list of strings.
func stringsToStarlarkList(l []string) eval.Value {
	values := make([]eval.Value, 0, len(l))
	for _, s := range l {
		values = append(values, eval.String(s))
	}
	return eval.NewList(values)
}

var commandLineOptionFeaturesLabel = "@@bazel_tools+//command_line_option:features"

// getFeatures computes the features that are enabled and disabled for
// the rule target, which are exposed through ctx.features and
// ctx.disabled_features. This is done by merging the features provided
// on the command line, through repo() and package(), and through the
// target's "features" attr. Rules that don't have a "features" attr
// don't have any features enabled or disabled.
func (a *ruleTargetAnalysis[TReference, TMetadata]) getFeatures() (model_starlark.FeatureSet, error) {
	targetFeaturesValue, ok := a.attrValues["features"]
	if !ok {
		return model_starlark.FeatureSet{}, nil
	}
	var targetFeatures []string
	if err := unpack.List(unpack.String).UnpackInto(a.thread, targetFeaturesValue.(eval.Value), &targetFeatures); err != nil {
		return model_starlark.FeatureSet{}, fmt.Errorf("attr \"features\": %w", err)
	}

	valueReaders := &a.starlarkValueEncoders.Readers
	commandLineFeaturesValue, err := a.computer.getBuildSettingValue(
		a.context,
		a.environment,
		&a.analysisEncoders.Readers,
		valueReaders,
		a.targetLabel.GetCanonicalPackage(),
		commandLineOptionFeaturesLabel,
		a.configurationReference,
	)
	if err != nil {
		if errors.Is(err, evaluation.ErrMissingDependency) {
			a.missingDependencies = true
			return model_starlark.FeatureSet{}, nil
		}
		return model_starlark.FeatureSet{}, fmt.Errorf("build setting %s: %w", commandLineOptionFeaturesLabel, err)
	}
	commandLineFeaturesList := commandLineFeaturesValue.Message.GetList()
	if !commandLineFeaturesList.IsSet() {
		return model_starlark.FeatureSet{}, fmt.Errorf("value of build setting %s is not a list", commandLineOptionFeaturesLabel)
	}
	var commandLineFeatures []string
	var errIter error
	for element := range model_starlark.AllListLeafElements(
		a.context,
		valueReaders.ListView,
		model_core.Nested(commandLineFeaturesValue, commandLineFeaturesValue.Message.GetList().GetElements()),
		&errIter,
	) {
		feature, ok, err := model_starlark.GetString(a.context, valueReaders.FileReader, element, maximumLargeStringSizeBytes)
		if err != nil {
			return model_starlark.FeatureSet{}, fmt.Errorf("value of build setting %s: %w", commandLineOptionFeaturesLabel, err)
		}
		if !ok {
			return model_starlark.FeatureSet{}, fmt.Errorf("value of build setting %s contains an element that is not a string", commandLineOptionFeaturesLabel)
		}
		commandLineFeatures = append(commandLineFeatures, feature)
	}
	if errIter != nil {
		return model_starlark.FeatureSet{}, fmt.Errorf("value of build setting %s: %w", commandLineOptionFeaturesLabel, errIter)
	}

	inheritableAttrs := a.ruleTarget.Message.GetInheritableAttrs()
	inheritedFeatures, err := model_starlark.NewFeatureSet(inheritableAttrs.GetEnabledFeatures(), inheritableAttrs.GetDisabledFeatures())
	if err != nil {
		return model_starlark.FeatureSet{}, fmt.Errorf("features provided to repo() and package(): %w", err)
	}
	return model_starlark.ParseFeatures(commandLineFeatures).
		Merge(inheritedFeatures).
		Merge(model_starlark.ParseFeatures(targetFeatures)), nil
}

// configureLabelAttrs computes the values of all label attrs. Outgoing
// edge transitions and the labels in default values are obtained from
// ConfiguredRuleUsage and ConfiguredRule if possible. Otherwise they
// are computed for this target specifically.
//
// usageLabelAttrs is empty if ConfiguredRuleUsage was not needed.
func (a *ruleTargetAnalysis[TReference, TMetadata]) configureLabelAttrs(
	ruleLabelAttrs model_core.Message[protorecord.Repeated[model_analysis_pb.IndexedConfiguredLabelAttrView], TReference],
	usageLabelAttrs model_core.Message[protorecord.Repeated[model_analysis_pb.IndexedConfiguredLabelAttrView], TReference],
	execGroupPlatformLabels map[string]string,
) error {
	ruleLabelAttrsCursor := newIndexedConfiguredLabelAttrCursor(ruleLabelAttrs)
	usageLabelAttrsCursor := newIndexedConfiguredLabelAttrCursor(usageLabelAttrs)
	edgeTransitionAttrValuesStruct := model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.edgeTransitionAttrValues)
	attrIndex := -1
	for namedAttr, publicAttrValue := range a.attrs() {
		attrIndex++
		labelOptions, isScalar, isLabelAttr := getLabelAttrOptions(namedAttr.GetAttr())
		if !isLabelAttr {
			continue
		}
		if !labelOptions.IsSet() {
			return fmt.Errorf("attr %#v does not have label options", namedAttr.GetName())
		}
		usageLabelAttr, hasUsageLabelAttr, err := usageLabelAttrsCursor.get(attrIndex)
		if err != nil {
			return fmt.Errorf("configured rule usage: %w", err)
		}
		ruleLabelAttr, hasRuleLabelAttr, err := ruleLabelAttrsCursor.get(attrIndex)
		if err != nil {
			return fmt.Errorf("configured rule: %w", err)
		}

		// Both ConfiguredRuleUsage and ConfiguredRule may contain
		// an entry for the same attr. In that case the entry in
		// ConfiguredRuleUsage has the labels in the default value
		// resolved, so it takes precedence.
		var configuration labelAttrConfiguration[TReference]
		if hasUsageLabelAttr {
			// Outgoing edge transition was applied, or labels
			// in the default value were resolved as part of
			// ConfiguredRuleUsage.
			configuration = newLabelAttrConfigurationFromProto(usageLabelAttr, labelOptions.GetCfg())
		} else if hasRuleLabelAttr {
			// Outgoing edge transition was applied as part of
			// ConfiguredRule.
			configuration = newLabelAttrConfigurationFromProto(ruleLabelAttr, labelOptions.GetCfg())
		} else {
			// Outgoing edge transition depends on attrs that
			// are explicitly set by this target. User defined
			// transitions get access to all non-label attr
			// values.
			transitionResult, mayHaveMultipleConfigurations, err := a.computer.performTransition(
				a.context,
				a.environment,
				a.analysisEncoders,
				a.starlarkValueEncoders,
				model_core.Nested(a.ruleDefinition, labelOptions.GetCfg()),
				a.configurationReference,
				edgeTransitionAttrValuesStruct,
				execGroupPlatformLabels,
			)
			if err != nil {
				if errors.Is(err, evaluation.ErrMissingDependency) {
					a.missingDependencies = true
					continue
				}
				return fmt.Errorf("attr %#v: %w", namedAttr.GetName(), err)
			}
			configuration = newLabelAttrConfigurationFromTransition(
				transitionResult,
				mayHaveMultipleConfigurations,
			)
		}

		if err := a.configureLabelAttr(namedAttr, isScalar, publicAttrValue, &configuration); err != nil {
			return err
		}
	}
	if err := usageLabelAttrsCursor.finish(); err != nil {
		return fmt.Errorf("configured rule usage: %w", err)
	}
	if err := ruleLabelAttrsCursor.finish(); err != nil {
		return fmt.Errorf("configured rule: %w", err)
	}
	return nil
}

// configureLabelAttr computes the value of a single label attr, and
// the corresponding values of ctx.executable, ctx.file, ctx.files and
// ctx.split_attr.
func (a *ruleTargetAnalysis[TReference, TMetadata]) configureLabelAttr(
	namedAttr model_starlark_pb.NamedAttrView,
	isScalar bool,
	publicAttrValue model_core.Message[model_starlark_pb.RuleTarget_PublicAttrValueView, TReference],
	configuration *labelAttrConfiguration[TReference],
) error {
	filesCollector := a.files.newAttr(namedAttr)
	aspects, err := a.getLabelAttrAspects(namedAttr)
	if err != nil {
		if errors.Is(err, evaluation.ErrMissingDependency) {
			a.missingDependencies = true
			return nil
		}
		return fmt.Errorf("attr %#v: %w", namedAttr.GetName(), err)
	}

	requirements, err := newLabelAttrRequirements[TReference, TMetadata](a.context, a.thread, &a.starlarkValueEncoders.Readers, namedAttr.GetAttr())
	if err != nil {
		return fmt.Errorf("attr %#v: %w", namedAttr.GetName(), err)
	}

	thread := a.thread
	targetPackage := a.targetLabel.GetCanonicalPackage()
	missingDependencies := false
	var attrValueBuilder model_starlark.AttrValueBuilder
	var splitAttrEntries [][2]eval.Value
	if len(configuration.entries) == 0 {
		// Leave targets unconfigured. Perform select() without
		// a configuration.
		valueParts, _, err := getAttrValueParts(
			a.environment,
			model_core.NewSimpleMessage[TReference](model_core_pb.DecodableReferenceView{}),
			targetPackage,
			model_core.Nested(a.ruleDefinition, namedAttr),
			publicAttrValue,
		)
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				a.missingDependencies = true
				return nil
			}
			return err
		}
		for _, valuePart := range valueParts {
			decodedPart, err := model_starlark.DecodeAttrValuePart[TReference, TMetadata](
				thread, valuePart,
				a.starlarkValueEncoders.newValueDecodingOptions(newUnconfiguredTargetReference[TReference, TMetadata]),
			)
			if err != nil {
				return err
			}
			if err := attrValueBuilder.Add(thread, decodedPart); err != nil {
				return err
			}
		}
	} else {
		filesCollector.setConfigured()
		if configuration.defaultValueLabelsResolved {
			defaultValue := namedAttr.GetAttr().GetDefault()
			if !defaultValue.IsSet() {
				return fmt.Errorf("missing value for mandatory attr %#v", namedAttr.GetName())
			}
			if err := setLabelAttrConfigurationDefaultValue(a.context, configuration, &a.starlarkValueEncoders.Readers, model_core.Nested(a.ruleDefinition, defaultValue)); err != nil {
				return fmt.Errorf("attr %#v: %w", namedAttr.GetName(), err)
			}
		}
		for i := range configuration.entries {
			entry := &configuration.entries[i]
			var valueParts []model_core.Message[model_starlark_pb.ValueView, TReference]
			var usedDefaultValue bool
			if configuration.defaultValueLabelsResolved {
				// The attr is left at its default value,
				// and all labels contained in it have
				// already been resolved.
				defaultValue := namedAttr.GetAttr().GetDefault()
				if !defaultValue.IsSet() {
					return fmt.Errorf("missing value for mandatory attr %#v", namedAttr.GetName())
				}
				valueParts = []model_core.Message[model_starlark_pb.ValueView, TReference]{model_core.Nested(a.ruleDefinition, defaultValue)}
				usedDefaultValue = true
			} else {
				var err error
				valueParts, usedDefaultValue, err = getAttrValueParts(
					a.environment,
					entry.outputConfigurationReference,
					targetPackage,
					model_core.Nested(a.ruleDefinition, namedAttr),
					publicAttrValue,
				)
				if err != nil {
					if errors.Is(err, evaluation.ErrMissingDependency) {
						a.missingDependencies = true
						return nil
					}
					return err
				}
			}

			// Whether an explicit value or a default attr value
			// is used determines how visibility is computed. For
			// explicit values, visibility is computed relative
			// to the package declaring the target. For default
			// values, the package declaring the rule is used.
			visibilityFromPackage := targetPackage
			if usedDefaultValue {
				visibilityFromPackage = a.ruleIdentifier.GetCanonicalLabel().GetCanonicalPackage()
			}

			valueDecodingOptions := a.starlarkValueEncoders.newValueDecodingOptions(
				newConfiguredTargetReferenceCreator[TReference, TMetadata](
					a.environment,
					configuration,
					entry,
					visibilityFromPackage,
					requirements,
					aspects,
					&missingDependencies,
					filesCollector.addTarget,
				),
			)
			var splitAttrEntryBuilder model_starlark.AttrValueBuilder
			for i, valuePart := range valueParts {
				decodedPart, err := model_starlark.DecodeAttrValuePart[TReference, TMetadata](
					thread, valuePart,
					valueDecodingOptions,
				)
				if err != nil {
					return fmt.Errorf("decoding attr %#v transition %#v value part %d: %w", namedAttr.GetName(), entry.key, i, err)
				}
				if isScalar && configuration.mayHaveMultipleConfigurations {
					decodedPart, err = decodedPart.AsList(thread /* omitNone = */, true)
					if err != nil {
						return err
					}
				}
				if err := attrValueBuilder.Add(thread, decodedPart); err != nil {
					return fmt.Errorf("concatenate attr value parts: %w", err)
				}
				if configuration.mayHaveMultipleConfigurations {
					if err := splitAttrEntryBuilder.Add(thread, decodedPart); err != nil {
						return fmt.Errorf("concatenate split attr value parts: %w", err)
					}
				}
			}

			if configuration.mayHaveMultipleConfigurations {
				splitAttrEntry, err := splitAttrEntryBuilder.Build(thread)
				if err != nil {
					return err
				}
				splitAttrEntries = append(splitAttrEntries, [2]eval.Value{eval.String(entry.key), splitAttrEntry})
			}
		}
	}
	if missingDependencies {
		a.missingDependencies = true
		return nil
	}

	attrValue, err := attrValueBuilder.Build(thread)
	if err != nil {
		return err
	}
	a.attrValues[namedAttr.GetName()] = attrValue

	if configuration.mayHaveMultipleConfigurations {
		immutableSplitAttrValue, err := eval.NewImmutableDict(thread, splitAttrEntries)
		if err != nil {
			return err
		}
		a.splitAttrValues[namedAttr.GetName()] = immutableSplitAttrValue
	}

	return filesCollector.finish()
}

// configureSubrules computes the values of the attrs of all subrules
// that may be invoked by the rule implementation function. Doing this
// eagerly prevents restarts of the implementation function when
// subrules are invoked.
func (a *ruleTargetAnalysis[TReference, TMetadata]) configureSubrules(configuredSubrules model_core.Message[protorecord.Repeated[model_analysis_pb.ConfiguredSubruleView], TReference]) (map[string]configuredSubrule[TReference], error) {
	subrules := make(map[string]configuredSubrule[TReference], configuredSubrules.Message.Len())
	for configuredSubruleValue := range configuredSubrules.Message.Values() {
		subruleDefinition, err := getSubruleDefinition(a.environment, configuredSubruleValue.GetIdentifier())
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				a.missingDependencies = true
				continue
			}
			return nil, err
		}
		kwargs, err := configureResolvedLabelAttrs[TReference, TMetadata](
			a.context,
			a.environment,
			a.thread,
			a.starlarkValueEncoders,
			model_core.Nested(subruleDefinition, subruleDefinition.Message.GetAttrs()),
			model_core.Nested(configuredSubrules, configuredSubruleValue.GetAttrs()),
			/* files = */ nil,
		)
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				a.missingDependencies = true
				continue
			}
			return nil, fmt.Errorf("subrule %#v: %w", configuredSubruleValue.GetIdentifier(), err)
		}
		subrules[configuredSubruleValue.GetIdentifier()] = configuredSubrule[TReference]{
			definition: subruleDefinition,
			kwargs:     kwargs,
		}
	}
	return subrules, nil
}

// prefetchToolchains requests the ToolchainInfo providers of all
// resolved toolchains, so that accessing ctx.toolchains does not cause
// any restarts of the implementation function. Any errors are reported
// when the toolchain is accessed.
func (a *ruleTargetAnalysis[TReference, TMetadata]) prefetchToolchains(execGroups []targetContextExecGroupState) {
	for _, execGroup := range execGroups {
		for _, toolchainIdentifier := range execGroup.toolchainIdentifiers {
			if toolchainIdentifier != "" {
				if _, err := getProviderFromConfiguredTarget(
					a.environment,
					toolchainIdentifier,
					a.configurationReference,
					toolchainInfoProviderIdentifier,
				); errors.Is(err, evaluation.ErrMissingDependency) {
					a.missingDependencies = true
				}
			}
		}
	}
}

// registerSubruleInvoker registers a callback in the Starlark thread
// that is invoked when the implementation function of a rule or aspect
// calls into a subrule. permittedSubruleIdentifiers contains the
// identifiers of the subrules that the rule or aspect declares.
func registerSubruleInvoker[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	thread *eval.Thread,
	tc *targetContext[TReference, TMetadata],
	permittedSubruleIdentifiers []string,
	subrules map[string]configuredSubrule[TReference],
	ruleImplementationWrappers model_core.Message[model_analysis_pb.RuleImplementationWrappers_ValueView, TReference],
) {
	// Subrules may only invoke subrules that they declare
	// themselves. Keep track of the stack of (sub)rules that are
	// currently being invoked.
	permittedSubruleIdentifiersStack := [][]string{permittedSubruleIdentifiers}
	thread.SetLocal(model_starlark.SubruleInvokerKey, func(subruleIdentifier label.CanonicalStarlarkIdentifier, args eval.Args) (eval.Value, error) {
		subruleIdentifierStr := subruleIdentifier.String()
		if !slices.Contains(permittedSubruleIdentifiersStack[len(permittedSubruleIdentifiersStack)-1], subruleIdentifierStr) {
			return nil, fmt.Errorf("subrule %#v cannot be invoked from within the current rule, aspect or subrule", subruleIdentifierStr)
		}
		subrule, ok := subrules[subruleIdentifierStr]
		if !ok {
			return nil, fmt.Errorf("subrule %#v was not configured", subruleIdentifierStr)
		}

		implementationArgs := append(
			[]eval.Value{
				model_starlark.DecodeFunction[TReference, TMetadata](model_core.Nested(subrule.definition, subrule.definition.Message.GetImplementation())),
				&subruleContext[TReference, TMetadata]{targetContext: tc},
			},
			args.Positional...,
		)
		implementationKwargs := append(
			append(
				make([]eval.NamedArg, 0, len(args.Named)+len(subrule.kwargs)),
				args.Named...,
			),
			subrule.kwargs...,
		)

		permittedSubruleIdentifiersStack = append(permittedSubruleIdentifiersStack, subrule.definition.Message.GetSubruleIdentifiers())
		defer func() {
			permittedSubruleIdentifiersStack = permittedSubruleIdentifiersStack[:len(permittedSubruleIdentifiersStack)-1]
		}()
		return eval.Call(thread, decodeImplementationWrapper[TReference, TMetadata](model_core.Nested(ruleImplementationWrappers, ruleImplementationWrappers.Message.GetSubrule())), eval.Args{Positional: implementationArgs, Named: implementationKwargs})
	})
}

// invokeImplementation invokes the rule implementation function, and
// returns the provider instances that it returned.
func (a *ruleTargetAnalysis[TReference, TMetadata]) invokeImplementation(
	rc *ruleContext[TReference, TMetadata],
	ruleImplementationWrappers model_core.Message[model_analysis_pb.RuleImplementationWrappers_ValueView, TReference],
) ([]*model_starlark.Struct[TReference, TMetadata], error) {
	// Instead of calling the implementation function directly, we
	// call the rule implementation wrapper function, having both the
	// actual implementation function and ctx as arguments.
	thread := a.thread
	ruleDefinition := a.ruleDefinition
	returnValue, err := eval.Call(thread, decodeImplementationWrapper[TReference, TMetadata](model_core.Nested(ruleImplementationWrappers, ruleImplementationWrappers.Message.GetRule())), eval.Args{Positional: /* args = */ []eval.Value{
		eval.NewBuiltin("current_ctx_capturer", func(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
			// The rule implementation wrapper function may
			// augment ctx. Capture it, so that we can let
			// native.current_ctx() return it.
			var currentCtx eval.Value
			if err := eval.UnpackArgs(
				thread, b.Name(), args,
				"ctx", &currentCtx,
			); err != nil {
				return nil, err
			}
			thread.SetLocal(model_starlark.CurrentCtxKey, currentCtx)

			return eval.Call(
				thread,
				model_starlark.DecodeFunction[TReference, TMetadata](model_core.Nested(ruleDefinition, ruleDefinition.Message.GetImplementation())),
				args,
			)
		}),
		rc,
	}})
	if err != nil {
		return nil, formatStarlarkError(err)
	}

	// Bazel permits returning either a single provider, or a list of
	// providers.
	var providerInstances []*model_starlark.Struct[TReference, TMetadata]
	structUnpackerInto := unpack.Type[*model_starlark.Struct[TReference, TMetadata]]("struct")
	if err := unpack.IfNotNone(
		unpack.Or([]unpack.UnpackerInto[[]*model_starlark.Struct[TReference, TMetadata]]{
			unpack.Singleton(structUnpackerInto),
			unpack.List(structUnpackerInto),
		}),
	).UnpackInto(thread, returnValue, &providerInstances); err != nil {
		return nil, fmt.Errorf("failed to unpack implementation function return value: %w", err)
	}
	return providerInstances, nil
}

// configureRuleTargetAttrs computes the values of the attrs of a rule
// target, and the state of its exec groups. This is used both when
// analyzing the rule target itself, and when applying aspects to it, as
// aspects have access to the attrs of the rule target through
// ctx.rule.attr. In the latter case, propagatedAspects can be used to
// apply aspects to the targets referenced by label attrs.
//
// The ToolchainInfo providers of the toolchains of the exec groups are
// not requested, as aspects access the toolchains of the rule target
// as targets through ctx.rule.toolchains. Callers that need these
// providers should call prefetchToolchains().
//
// Dependencies that are missing either cause ErrMissingDependency to be
// returned, or the missingDependencies field of the returned
// ruleTargetAnalysis to be set. The latter allows callers to request
// additional dependencies before restarting.
func (c *baseComputer[TReference, TMetadata]) configureRuleTargetAttrs(
	ctx context.Context,
	e ConfiguredTargetEnvironment[TReference, TMetadata],
	thread *eval.Thread,
	starlarkValueEncoders *StarlarkValueEncoders[TReference],
	analysisEncoders *Encoders[TReference],
	targetLabel label.CanonicalLabel,
	ruleIdentifier label.CanonicalStarlarkIdentifier,
	ruleDefinition model_core.Message[model_starlark_pb.Rule_DefinitionView, TReference],
	ruleTarget model_core.Message[model_starlark_pb.RuleTargetView, TReference],
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	outputRegistrar *targetOutputRegistrar[TReference, TMetadata],
	propagatedAspects func(attrName string) model_core.Message[protorecord.Repeated[model_starlark_pb.AppliedAspectView], TReference],
) (*ruleTargetAnalysis[TReference, TMetadata], model_core.Message[model_analysis_pb.ConfiguredRule_ValueView, TReference], []targetContextExecGroupState, error) {
	attrValues, edgeTransitionAttrValues, err := getConfigurationFreeAttrValues[TReference, TMetadata](
		thread,
		starlarkValueEncoders,
		targetLabel,
		ruleTarget,
		ruleDefinition,
	)
	if err != nil {
		return nil, model_core.Message[model_analysis_pb.ConfiguredRule_ValueView, TReference]{}, nil, err
	}

	a := &ruleTargetAnalysis[TReference, TMetadata]{
		computer:               c,
		context:                ctx,
		environment:            e,
		thread:                 thread,
		starlarkValueEncoders:  starlarkValueEncoders,
		analysisEncoders:       analysisEncoders,
		targetLabel:            targetLabel,
		ruleIdentifier:         ruleIdentifier,
		ruleDefinition:         ruleDefinition,
		ruleTarget:             ruleTarget,
		configurationReference: configurationReference,
		outputRegistrar:        outputRegistrar,

		attrValues:               attrValues,
		edgeTransitionAttrValues: edgeTransitionAttrValues,
		files:                    newLabelAttrFiles[TReference, TMetadata](ctx, thread, &starlarkValueEncoders.Readers),
		outputsValues:            map[string]any{},
		splitAttrValues:          map[string]any{},
		propagatedAspects:        propagatedAspects,
	}

	// Obtain properties of the rule that are shared with other
	// targets, and the values of non-label attrs that use
	// select(). These are all independent of each other, so
	// request them at the same time.
	missingConfiguredRuleUsage := false
	var usageLabelAttrs model_core.Message[protorecord.Repeated[model_analysis_pb.IndexedConfiguredLabelAttrView], TReference]
	if explicitPublicAttrIndices, needed := getConfiguredRuleUsageExplicitPublicAttrIndices(ruleDefinition.Message, ruleTarget.Message.GetPublicAttrValues()); needed {
		patchedConfigurationReference := model_core.Patch(e, configurationReference)
		configuredRuleUsage := e.GetConfiguredRuleUsageValue(
			model_core.NewPatchedMessage(
				(&model_analysis_pb.ConfiguredRuleUsage_KeyBuilder{}).
					SetIdentifier(ruleIdentifier.String()).
					SetConfigurationReference(patchedConfigurationReference.Message).
					SetExplicitPublicAttrIndices(explicitPublicAttrIndices),
				patchedConfigurationReference.Patcher,
			),
		)
		if configuredRuleUsage.IsSet() {
			usageLabelAttrs = model_core.Nested(configuredRuleUsage, configuredRuleUsage.Message.GetLabelAttrs())
		} else {
			missingConfiguredRuleUsage = true
		}
	}
	patchedConfigurationReference := model_core.Patch(e, configurationReference)
	configuredRule := e.GetConfiguredRuleValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.ConfiguredRule_KeyBuilder{}).
				SetIdentifier(ruleIdentifier.String()).
				SetConfigurationReference(patchedConfigurationReference.Message),
			patchedConfigurationReference.Patcher,
		),
	)
	if err := a.configureNonLabelAttrs(); err != nil {
		return nil, model_core.Message[model_analysis_pb.ConfiguredRule_ValueView, TReference]{}, nil, err
	}
	if missingConfiguredRuleUsage || !configuredRule.IsSet() || a.missingDependencies {
		return nil, model_core.Message[model_analysis_pb.ConfiguredRule_ValueView, TReference]{}, nil, evaluation.ErrMissingDependency
	}

	execGroupPlatformLabels, err := getExecGroupPlatformLabels(ruleDefinition.Message, configuredRule)
	if err != nil {
		return nil, model_core.Message[model_analysis_pb.ConfiguredRule_ValueView, TReference]{}, nil, err
	}
	execGroups := make([]targetContextExecGroupState, 0, configuredRule.Message.GetExecGroups().Len())
	for execGroup := range configuredRule.Message.GetExecGroups().Values() {
		execGroups = append(execGroups, targetContextExecGroupState{
			platformPkixPublicKey: execGroup.GetPlatformPkixPublicKey(),
			toolchainIdentifiers:  execGroup.GetToolchainIdentifiers(),
			toolchainInfos:        make([]eval.Value, len(execGroup.GetToolchainIdentifiers())),
		})
	}

	// Obtain the values of label attrs.
	if err := a.configureLabelAttrs(
		model_core.Nested(configuredRule, configuredRule.Message.GetLabelAttrs()),
		usageLabelAttrs,
		execGroupPlatformLabels,
	); err != nil {
		return nil, model_core.Message[model_analysis_pb.ConfiguredRule_ValueView, TReference]{}, nil, err
	}
	if err := a.checkAttrsNonEmpty(); err != nil {
		return nil, model_core.Message[model_analysis_pb.ConfiguredRule_ValueView, TReference]{}, nil, err
	}
	return a, configuredRule, execGroups, nil
}

// checkAttrsNonEmpty returns an error if any of the attrs declared
// with allow_empty = False has an empty value. This check is performed
// after select() has been resolved, as that is the earliest point at
// which the value of a configurable attr is known.
func (a *ruleTargetAnalysis[TReference, TMetadata]) checkAttrsNonEmpty() error {
	for namedAttr := range a.ruleDefinition.Message.GetAttrs().Values() {
		compositeOptions, ok := model_starlark.GetAttrCompositeOptions(namedAttr.GetAttr())
		if !ok || compositeOptions.GetAllowEmpty() {
			continue
		}
		attrValue, ok := a.attrValues[namedAttr.GetName()].(interface {
			Len(*eval.Thread) (int, error)
		})
		if !ok {
			// Value was not computed due to missing
			// dependencies, or it is None.
			continue
		}
		n, err := attrValue.Len(a.thread)
		if err != nil {
			return fmt.Errorf("attr %#v: %w", namedAttr.GetName(), err)
		}
		if n == 0 {
			return fmt.Errorf("attr %#v must be non empty", namedAttr.GetName())
		}
	}
	return nil
}

// computeRuleTargetValue analyzes a rule target by invoking the rule's
// implementation function.
func (c *baseComputer[TReference, TMetadata]) computeRuleTargetValue(
	ctx context.Context,
	key model_core.Message[model_analysis_pb.ConfiguredTarget_KeyView, TReference],
	e ConfiguredTargetEnvironment[TReference, TMetadata],
	targetLabel label.CanonicalLabel,
	ruleTarget model_core.Message[model_starlark_pb.RuleTargetView, TReference],
	analysisEncoders *Encoders[TReference],
	starlarkValueEncoders *StarlarkValueEncoders[TReference],
	valueEncodingOptionsFactory *valueEncodingOptionsFactory[TReference, TMetadata],
	emptyDefaultInfo model_core.Message[model_starlark_pb.StructView, TReference],
) (PatchedConfiguredTargetValue[TMetadata], error) {
	ruleIdentifier, err := label.NewCanonicalStarlarkIdentifier(ruleTarget.Message.GetRuleIdentifier())
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}

	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	directoryCreationParameters, gotDirectoryCreationParameters := e.GetDirectoryCreationParametersObject(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{})
	fileCreationParameters, gotFileCreationParameters := e.GetFileCreationParametersObject(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
	ruleDefinition, ruleDefinitionErr := getRuleDefinition(e, ruleIdentifier)
	ruleImplementationWrappers := e.GetRuleImplementationWrappersValue(&model_analysis_pb.RuleImplementationWrappers_KeyBuilder{})
	if ruleDefinitionErr != nil && !errors.Is(ruleDefinitionErr, evaluation.ErrMissingDependency) {
		return PatchedConfiguredTargetValue[TMetadata]{}, ruleDefinitionErr
	}
	if ruleDefinitionErr != nil ||
		!allBuiltinsModulesNames.IsSet() ||
		!gotActionEncoders ||
		!gotDirectoryCreationParameters ||
		!gotFileCreationParameters ||
		!ruleImplementationWrappers.IsSet() {
		return PatchedConfiguredTargetValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, allBuiltinsModulesNames.Message.GetBuiltinsModuleNames())
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	configurationReference := model_core.Nested(key, key.Message.GetVariant().GetConfigurationReference())
	outputRegistrar := &targetOutputRegistrar[TReference, TMetadata]{
		variant:     model_core.Nested(key, key.Message.GetVariant()),
		targetLabel: targetLabel,

		outputsByPackageRelativePath: map[string]*targetOutput[TMetadata]{},
		outputsByFile:                map[*model_starlark.File[TReference, TMetadata]]*targetOutput[TMetadata]{},
	}
	defer func() {
		for _, output := range outputRegistrar.outputsByPackageRelativePath {
			output.definition.Discard()
		}
	}()

	a, configuredRule, execGroups, err := c.configureRuleTargetAttrs(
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
		outputRegistrar,
		/* propagatedAspects = */ nil,
	)
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	a.prefetchToolchains(execGroups)
	subrules, err := a.configureSubrules(model_core.Nested(configuredRule, configuredRule.Message.GetSubrules()))
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	features, err := a.getFeatures()
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	if a.missingDependencies {
		return PatchedConfiguredTargetValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	rc := &ruleContext[TReference, TMetadata]{
		targetContext: &targetContext[TReference, TMetadata]{
			computer:                    c,
			context:                     ctx,
			environment:                 e,
			valueEncodingOptionsFactory: valueEncodingOptionsFactory,
			starlarkValueEncoders:       starlarkValueEncoders,
			analysisEncoders:            analysisEncoders,
			targetLabel:                 targetLabel,
			configurationReference:      configurationReference,
			namedExecGroups:             model_core.Nested(ruleDefinition, ruleDefinition.Message.GetExecGroups()),
			execGroups:                  execGroups,
			executableFileToFilesToRun:  a.files.executableFileToFilesToRun,
			outputRegistrar:             outputRegistrar,
			actionEncoder:               actionEncoders.Encoder,
			directoryCreationParameters: directoryCreationParameters,
			fileCreationParameters:      fileCreationParameters,
		},
		ruleIdentifier: ruleIdentifier,
		ruleDefinition: ruleDefinition,
		ruleTarget:     ruleTarget,
		features:       features,
		attr:           model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.attrValues),
		splitAttr:      model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.splitAttrValues),
		executable:     model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.files.executableValues),
		file:           model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.files.fileValues),
		files:          model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.files.filesValues),
		outputs:        model_starlark.NewStructFromDict[TReference, TMetadata](nil, a.outputsValues),
	}
	defer func() {
		rc.actions.Discard()
	}()

	registerSubruleInvoker(thread, rc.targetContext, ruleDefinition.Message.GetSubruleIdentifiers(), subrules, ruleImplementationWrappers)
	identifierGenerator, err := c.getReferenceEqualIdentifierGenerator(key)
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	thread.SetLocal(model_starlark.ReferenceEqualIdentifierGeneratorKey, identifierGenerator)

	providerInstances, err := a.invokeImplementation(rc, ruleImplementationWrappers)
	if err != nil {
		return PatchedConfiguredTargetValue[TMetadata]{}, err
	}
	return c.encodeRuleTargetValue(ctx, e, thread, analysisEncoders, valueEncodingOptionsFactory, emptyDefaultInfo, providerInstances, ruleDefinition.Message.GetProvides(), outputRegistrar, rc.targetContext)
}

// checkProvides checks whether the implementation function of a rule
// returned instances of all providers that the rule advertises through
// rule(provides = ...).
func checkProvides(providersSeen map[string]struct{}, provides []string) error {
	var missing []string
	for _, providerIdentifier := range provides {
		if _, ok := providersSeen[providerIdentifier]; !ok {
			missing = append(missing, providerIdentifier)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("implementation function did not return providers %s, even though they are listed in provides", strings.Join(missing, ", "))
	}
	return nil
}

// encodedProviderInstance is a provider instance returned by the
// implementation function of a rule or aspect, which has been encoded.
type encodedProviderInstance struct {
	identifier string
	value      protorecord.Built[model_starlark_pb.StructView]
}

// configuredTargetOutputNode is a node of the B-tree of outputs of a
// configured target that is under construction. As the path of the
// first output cannot be obtained from the builder, it is stored
// separately for the purpose of computing parent nodes.
type configuredTargetOutputNode struct {
	*model_analysis_pb.ConfiguredTarget_Value_OutputBuilder

	firstPackageRelativePath string
	isParent                 bool
}

// configuredTargetActionNode is a node of the B-tree of actions of a
// configured target that is under construction.
type configuredTargetActionNode struct {
	*model_analysis_pb.ConfiguredTarget_Value_ActionBuilder

	firstID  []byte
	isParent bool
}

// encodeTargetOutputsAndActions converts the outputs and actions that
// were declared by the implementation function of a rule or aspect to
// B-trees, and adds them to a ConfiguredTarget value.
func (c *baseComputer[TReference, TMetadata]) encodeTargetOutputsAndActions(
	ctx context.Context,
	e model_core.CreatedObjectCapturer[TMetadata],
	analysisEncoders *Encoders[TReference],
	outputRegistrar *targetOutputRegistrar[TReference, TMetadata],
	tc *targetContext[TReference, TMetadata],
	value model_core.PatchedMessage[*model_analysis_pb.ConfiguredTarget_ValueBuilder, TMetadata],
) error {
	// Construct list of outputs of the target.
	outputsTreeBuilder := btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			c.chunkingParameters,
			/* isParent = */ func(output configuredTargetOutputNode) bool {
				return output.isParent
			},
		),
		btree.NewObjectCreatingNodeMerger(
			analysisEncoders.Encoder,
			c.referenceFormat,
			/* parentNodeComputer = */ btree.Capturing(ctx, e, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], childNodes model_core.Message[[]configuredTargetOutputNode, object.LocalReference]) model_core.PatchedMessage[configuredTargetOutputNode, TMetadata] {
				firstPackageRelativePath := childNodes.Message[0].firstPackageRelativePath
				patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
				return model_core.NewPatchedMessage(
					configuredTargetOutputNode{
						ConfiguredTarget_Value_OutputBuilder: (&model_analysis_pb.ConfiguredTarget_Value_OutputBuilder{}).SetParent(
							(&model_analysis_pb.ConfiguredTarget_Value_Output_ParentBuilder{}).
								SetReference(patcher.AddDecodableReference(createdObject).Build()).
								SetFirstPackageRelativePath(firstPackageRelativePath).Build(),
						),
						firstPackageRelativePath: firstPackageRelativePath,
						isParent:                 true,
					},
					patcher,
				)
			}),
		),
	)
	defer outputsTreeBuilder.Discard()

	outputsByPackageRelativePath := outputRegistrar.outputsByPackageRelativePath
	for _, packageRelativePath := range slices.Sorted(maps.Keys(outputsByPackageRelativePath)) {
		output := outputsByPackageRelativePath[packageRelativePath]
		if !output.definition.IsSet() {
			return fmt.Errorf("file %#v is not an output of any action", packageRelativePath)
		}
		definition := output.definition.Move()
		if err := outputsTreeBuilder.PushChild(
			model_core.NewPatchedMessage(
				configuredTargetOutputNode{
					ConfiguredTarget_Value_OutputBuilder: (&model_analysis_pb.ConfiguredTarget_Value_OutputBuilder{}).SetLeaf(
						(&model_analysis_pb.ConfiguredTarget_Value_Output_LeafBuilder{}).
							SetPackageRelativePath(packageRelativePath).
							SetDefinition(definition.Message.Build()).Build(),
					),
					firstPackageRelativePath: packageRelativePath,
				},
				definition.Patcher,
			),
		); err != nil {
			return err
		}
	}
	outputsList, err := outputsTreeBuilder.FinalizeList()
	if err != nil {
		return err
	}
	for _, output := range outputsList.Message {
		value.Message.AddOutputs(output.ConfiguredTarget_Value_OutputBuilder.Build())
	}
	value.Patcher.Merge(outputsList.Patcher)

	// Construct list of actions of the target.
	actionsTreeBuilder := btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			c.chunkingParameters,
			/* isParent = */ func(action configuredTargetActionNode) bool {
				return action.isParent
			},
		),
		btree.NewObjectCreatingNodeMerger(
			analysisEncoders.Encoder,
			c.referenceFormat,
			/* parentNodeComputer = */ btree.Capturing(ctx, e, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], childNodes model_core.Message[[]configuredTargetActionNode, object.LocalReference]) model_core.PatchedMessage[configuredTargetActionNode, TMetadata] {
				firstID := childNodes.Message[0].firstID
				patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
				return model_core.NewPatchedMessage(
					configuredTargetActionNode{
						ConfiguredTarget_Value_ActionBuilder: (&model_analysis_pb.ConfiguredTarget_Value_ActionBuilder{}).SetParent(
							(&model_analysis_pb.ConfiguredTarget_Value_Action_ParentBuilder{}).
								SetReference(patcher.AddDecodableReference(createdObject).Build()).
								SetFirstId(firstID).Build(),
						),
						firstID:  firstID,
						isParent: true,
					},
					patcher,
				)
			}),
		),
	)
	defer actionsTreeBuilder.Discard()

	slices.SortFunc(tc.actions, func(a, b model_core.PatchedMessage[*model_analysis_pb.ConfiguredTarget_Value_Action_LeafBuilder, TMetadata]) int {
		return bytes.Compare(a.Message.GetId(), b.Message.GetId())
	})
	for i := range tc.actions {
		action := tc.actions[i].Move()
		if err := actionsTreeBuilder.PushChild(
			model_core.NewPatchedMessage(
				configuredTargetActionNode{
					ConfiguredTarget_Value_ActionBuilder: (&model_analysis_pb.ConfiguredTarget_Value_ActionBuilder{}).SetLeaf(action.Message.Build()),
					firstID:                              action.Message.GetId(),
				},
				action.Patcher,
			),
		); err != nil {
			return err
		}
	}
	actionsList, err := actionsTreeBuilder.FinalizeList()
	if err != nil {
		return err
	}
	for _, action := range actionsList.Message {
		value.Message.AddActions(action.ConfiguredTarget_Value_ActionBuilder.Build())
	}
	value.Patcher.Merge(actionsList.Patcher)
	return nil
}

// encodeRuleTargetValue converts the provider instances returned by
// the rule implementation function, and the outputs and actions that
// were declared by it, to a ConfiguredTarget value.
func (c *baseComputer[TReference, TMetadata]) encodeRuleTargetValue(
	ctx context.Context,
	e ConfiguredTargetEnvironment[TReference, TMetadata],
	thread *eval.Thread,
	analysisEncoders *Encoders[TReference],
	valueEncodingOptionsFactory *valueEncodingOptionsFactory[TReference, TMetadata],
	emptyDefaultInfo model_core.Message[model_starlark_pb.StructView, TReference],
	providerInstances []*model_starlark.Struct[TReference, TMetadata],
	provides []string,
	outputRegistrar *targetOutputRegistrar[TReference, TMetadata],
	tc *targetContext[TReference, TMetadata],
) (PatchedConfiguredTargetValue[TMetadata], error) {
	return model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (*model_analysis_pb.ConfiguredTarget_ValueBuilder, error) {
		// Convert list of providers to a map where the provider
		// identifier is the key.
		providersSeen := make(map[string]struct{}, len(providerInstances)+1)
		encodedProviderInstances := make([]encodedProviderInstance, 0, len(providerInstances)+1)
		for i, providerInstance := range providerInstances {
			providerIdentifier, err := providerInstance.GetProviderIdentifier()
			if err != nil {
				return nil, fmt.Errorf("struct returned at index %d: %w", i, err)
			}
			providerIdentifierStr := providerIdentifier.String()
			if _, ok := providersSeen[providerIdentifierStr]; ok {
				return nil, fmt.Errorf("implementation function returned multiple structs for provider %#v", providerIdentifierStr)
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

		// If the rule did not return an instance of
		// DefaultInfo, inject an empty instance.
		defaultInfoProviderIdentifierStr := defaultInfoProviderIdentifier.String()
		if _, ok := providersSeen[defaultInfoProviderIdentifierStr]; !ok {
			encodedProviderInstances = append(encodedProviderInstances, encodedProviderInstance{
				identifier: defaultInfoProviderIdentifierStr,
				value:      model_core.Patch(e, emptyDefaultInfo).Merge(patcher),
			})
			providersSeen[defaultInfoProviderIdentifierStr] = struct{}{}
		}

		// Like Bazel, check the advertised providers after
		// DefaultInfo has been injected, meaning that rules
		// listing DefaultInfo don't need to return it.
		if err := checkProvides(providersSeen, provides); err != nil {
			return nil, err
		}

		slices.SortFunc(encodedProviderInstances, func(a, b encodedProviderInstance) int {
			return strings.Compare(a.identifier, b.identifier)
		})

		value := model_core.NewPatchedMessage(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, patcher)
		for _, providerInstance := range encodedProviderInstances {
			value.Message.AddProviderInstances(providerInstance.value)
		}
		if err := c.encodeTargetOutputsAndActions(ctx, e, analysisEncoders, outputRegistrar, tc, value); err != nil {
			return nil, err
		}
		return value.Message, nil
	})
}

func getAttrValueParts[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	e getValueFromSelectGroupEnvironment[TReference, TMetadata],
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	ruleTargetPackage label.CanonicalPackage,
	namedAttr model_core.Message[model_starlark_pb.NamedAttrView, TReference],
	publicAttrValue model_core.Message[model_starlark_pb.RuleTarget_PublicAttrValueView, TReference],
) (valueParts []model_core.Message[model_starlark_pb.ValueView, TReference], usedDefaultValue bool, err error) {
	if !strings.HasPrefix(namedAttr.Message.GetName(), "_") {
		// Attr is public. Extract the value from the rule target.
		selectGroups := publicAttrValue.Message.GetValueParts()
		if selectGroups.IsEmpty() {
			return nil, false, fmt.Errorf("attr %#v has no select groups", namedAttr.Message.GetName())
		}

		valueParts := make([]model_core.Message[model_starlark_pb.ValueView, TReference], 0, selectGroups.Len())
		missingDependencies := false
		for selectGroup := range selectGroups.Values() {
			valuePart, err := getValueFromSelectGroup(
				e,
				configurationReference,
				ruleTargetPackage,
				model_core.Nested(publicAttrValue, selectGroup),
				false,
			)
			if err == nil {
				valueParts = append(valueParts, valuePart)
			} else if errors.Is(err, evaluation.ErrMissingDependency) {
				missingDependencies = true
			} else {
				return nil, false, err
			}
		}
		if missingDependencies {
			return nil, false, evaluation.ErrMissingDependency
		}

		// Use the value from the rule target if it's not None.
		if len(valueParts) > 1 || valueParts[0].Message.WhichKind() != model_starlark_pb.Value_None_case {
			return valueParts, false, nil
		}
	}

	// No value provided. Use the default value from the rule definition.
	defaultValue := namedAttr.Message.GetAttr().GetDefault()
	if !defaultValue.IsSet() {
		return nil, false, fmt.Errorf("missing value for mandatory attr %#v", namedAttr.Message.GetName())
	}
	return []model_core.Message[model_starlark_pb.ValueView, TReference]{model_core.Nested(namedAttr, defaultValue)}, true, nil
}

// getConfigurationFreeAttrValues computes the values of the attrs of
// a rule target that don't depend on any configuration. It returns two
// maps:
//
//   - The attr values that can already be provided to ctx.attr. This
//     includes the common attrs "name", "tags" and "testonly", and
//     excludes label and output attrs, as these depend on the
//     configuration.
//
//   - The attr values that are provided to user-defined edge
//     transitions. This includes label and output attrs, whose values
//     are provided as plain labels.
func getConfigurationFreeAttrValues[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	thread *eval.Thread,
	starlarkValueEncoders *StarlarkValueEncoders[TReference],
	targetLabel label.CanonicalLabel,
	ruleTarget model_core.Message[model_starlark_pb.RuleTargetView, TReference],
	ruleDefinition model_core.Message[model_starlark_pb.Rule_DefinitionView, TReference],
) (attrValues, edgeTransitionAttrValues map[string]any, err error) {
	// Set all common attrs.
	attrValues = make(map[string]any, ruleDefinition.Message.GetAttrs().Len()+2)
	attrValues["name"] = eval.String(targetLabel.GetTargetName().String())

	tags := make([]eval.Value, 0, len(ruleTarget.Message.GetTags()))
	for _, tag := range ruleTarget.Message.GetTags() {
		tags = append(tags, eval.String(tag))
	}
	attrValues["tags"] = eval.NewList(tags)

	attrValues["testonly"] = eval.Bool(ruleTarget.Message.GetInheritableAttrs().GetTestonly())

	edgeTransitionAttrValues = make(map[string]any, ruleDefinition.Message.GetAttrs().Len()+2)
	for k, v := range attrValues {
		edgeTransitionAttrValues[k] = v
	}

	ruleTargetPublicAttrValues := ruleTarget.Message.GetPublicAttrValues()
	ruleTargetPublicAttrValuesIndex := 0
GetConfigurationFreeAttrValues:
	for namedAttr := range ruleDefinition.Message.GetAttrs().Values() {
		var publicAttrValue model_starlark_pb.RuleTarget_PublicAttrValueView
		if !strings.HasPrefix(namedAttr.GetName(), "_") {
			if ruleTargetPublicAttrValuesIndex >= ruleTargetPublicAttrValues.Len() {
				return nil, nil, errors.New("rule target has fewer public attr values than the rule definition has public attrs")
			}
			publicAttrValue = ruleTargetPublicAttrValues.At(ruleTargetPublicAttrValuesIndex)
			ruleTargetPublicAttrValuesIndex++
		}

		var valueParts []model_core.Message[model_starlark_pb.ValueView, TReference]
		if !strings.HasPrefix(namedAttr.GetName(), "_") {
			// Attr is public. Extract the value from the
			// rule target.
			selectGroups := publicAttrValue.GetValueParts()
			if selectGroups.IsEmpty() {
				return nil, nil, fmt.Errorf("attr %#v has no select groups", namedAttr.GetName())
			}
			for selectGroup := range selectGroups.Values() {
				if !selectGroup.GetConditions().IsEmpty() {
					// Conditions are present, meaning the
					// value depends on a configuration.
					continue GetConfigurationFreeAttrValues
				}
				noMatch := selectGroup.GetNoMatchValue()
				if !noMatch.IsSet() {
					// No default value provided.
					continue GetConfigurationFreeAttrValues
				}
				valueParts = append(valueParts, model_core.Nested(ruleTarget, selectGroup.GetNoMatchValue()))
			}

			// If the value is None, fall back to the default
			// value from the rule definition.
			if len(valueParts) == 1 {
				if valueParts[0].Message.GetNone().IsSet() {
					valueParts = valueParts[:0]
				}
			}
		}

		// No value provided. Use the default value from the rule
		// definition.
		if len(valueParts) == 0 {
			defaultValue := namedAttr.GetAttr().GetDefault()
			if !defaultValue.IsSet() {
				return nil, nil, fmt.Errorf("missing value for mandatory attr %#v", namedAttr.GetName())
			}
			valueParts = append(valueParts, model_core.Nested(ruleDefinition, defaultValue))
		}

		var attrValueBuilder model_starlark.AttrValueBuilder
		for _, valuePart := range valueParts {
			decodedPart, err := model_starlark.DecodeAttrValuePart[TReference, TMetadata](
				thread, valuePart,
				starlarkValueEncoders.newValueDecodingOptions(func(resolvedLabel label.ResolvedLabel) (eval.Value, error) {
					return model_starlark.NewLabel[TReference, TMetadata](resolvedLabel), nil
				}),
			)
			if err != nil {
				return nil, nil, err
			}
			if err := attrValueBuilder.Add(thread, decodedPart); err != nil {
				return nil, nil, err
			}
		}
		attrValue, err := attrValueBuilder.Build(thread)
		if err != nil {
			return nil, nil, err
		}

		switch namedAttr.GetAttr().WhichType() {
		case model_starlark_pb.Attr_Label_case, model_starlark_pb.Attr_LabelKeyedStringDict_case, model_starlark_pb.Attr_LabelList_case,
			model_starlark_pb.Attr_StringKeyedLabelDict_case, model_starlark_pb.Attr_Output_case, model_starlark_pb.Attr_OutputList_case:
			// Don't set these, as they depend on the
			// configuration.
		default:
			attrValues[namedAttr.GetName()] = attrValue
		}

		edgeTransitionAttrValues[namedAttr.GetName()] = attrValue
	}
	if l := ruleTargetPublicAttrValues.Len() - ruleTargetPublicAttrValuesIndex; l != 0 {
		return nil, nil, fmt.Errorf("rule target has %d more public attr values than the rule definition has public attrs", l)
	}
	return attrValues, edgeTransitionAttrValues, nil
}

type targetOutput[TMetadata model_core.ReferenceMetadata] struct {
	// Constant fields.
	packageRelativePath label.TargetName
	fileType            model_starlark_pb.File_Owner_Type

	// Variable fields.
	definition model_core.PatchedMessage[*model_analysis_pb.TargetOutputDefinitionBuilder, TMetadata]
}

func (o *targetOutput[TMetadata]) setDefinition(definition model_core.PatchedMessage[*model_analysis_pb.TargetOutputDefinitionBuilder, TMetadata]) error {
	if o.definition.IsSet() {
		return fmt.Errorf("file %#v is an output of multiple actions", o.packageRelativePath.String())
	}
	o.definition = definition
	return nil
}

type targetOutputRegistrar[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	// The variant of the target that declares the outputs, as stored
	// in File.Owner.variant. If outputs are declared by an aspect, it
	// contains the aspects that are applied to the target.
	variant     model_core.Message[model_starlark_pb.TargetVariantView, TReference]
	targetLabel label.CanonicalLabel

	outputsByPackageRelativePath map[string]*targetOutput[TMetadata]
	outputsByFile                map[*model_starlark.File[TReference, TMetadata]]*targetOutput[TMetadata]

	// The File objects that were returned when declaring outputs,
	// so that declaring the same output again returns the same
	// object. This map is created lazily.
	filesByPackageRelativePath map[string]*model_starlark.File[TReference, TMetadata]
}

// getFileTypeDescription returns a human readable description of a type
// of file, for use in error messages.
func getFileTypeDescription(fileType model_starlark_pb.File_Owner_Type) string {
	switch fileType {
	case model_starlark_pb.File_Owner_FILE:
		return "regular file"
	case model_starlark_pb.File_Owner_DIRECTORY:
		return "directory"
	case model_starlark_pb.File_Owner_SYMLINK:
		return "symbolic link"
	default:
		return fileType.String()
	}
}

func (or *targetOutputRegistrar[TReference, TMetadata]) registerOutput(filename label.TargetName, sibling *model_starlark.File[TReference, TMetadata], fileType model_starlark_pb.File_Owner_Type) (eval.Value, error) {
	// If a sibling is provided, path resolution needs to start in
	// the directory containing the sibling.
	if sibling != nil {
		siblingLabelStr := sibling.GetDefinition().Message.GetLabel()
		siblingLabel, err := label.NewCanonicalLabel(siblingLabelStr)
		if err != nil {
			return nil, fmt.Errorf("invalid label for sibling %#v: %w", siblingLabelStr, err)
		}
		if siblingLabel.GetCanonicalPackage() != or.targetLabel.GetCanonicalPackage() {
			return nil, fmt.Errorf("sibling %#v is not declared in the same package", siblingLabel.String())
		}
		filename = siblingLabel.GetTargetName().GetSibling(filename)
	}

	// Like Bazel, declaring the same output multiple times yields
	// the same file, as long as its type is the same.
	filenameStr := filename.String()
	if existingOutput, ok := or.outputsByPackageRelativePath[filenameStr]; ok {
		if existingOutput.fileType != fileType {
			return nil, fmt.Errorf("file %#v has already been declared as a %s, not a %s", filenameStr, getFileTypeDescription(existingOutput.fileType), getFileTypeDescription(fileType))
		}
		f, ok := or.filesByPackageRelativePath[filenameStr]
		if !ok {
			return nil, fmt.Errorf("file %#v was declared, but its file object was not retained", filenameStr)
		}
		return f, nil
	}

	o := &targetOutput[TMetadata]{
		packageRelativePath: filename,
		fileType:            fileType,
	}
	or.outputsByPackageRelativePath[filenameStr] = o
	f := model_starlark.NewFile[TReference, TMetadata](
		newOwnedFileView(or.variant, or.targetLabel.GetTargetName().String(), fileType, or.targetLabel.GetCanonicalPackage().AppendTargetName(filename).String()),
	)
	or.outputsByFile[f] = o
	if or.filesByPackageRelativePath == nil {
		or.filesByPackageRelativePath = map[string]*model_starlark.File[TReference, TMetadata]{}
	}
	or.filesByPackageRelativePath[filenameStr] = f
	return f, nil
}

// targetOutputRegistrar is able to convert model_starlark.File objects
// that were declared as part of the current target to targetOutputs.
// This allows them to be associated to the action that yields them.
var _ unpack.UnpackerInto[*targetOutput[model_core.ReferenceMetadata]] = (*targetOutputRegistrar[object.BasicReference, model_core.ReferenceMetadata])(nil)

func (or *targetOutputRegistrar[TReference, TMetadata]) UnpackInto(thread *eval.Thread, v eval.Value, dst **targetOutput[TMetadata]) error {
	var f *model_starlark.File[TReference, TMetadata]
	if err := unpack.Type[*model_starlark.File[TReference, TMetadata]]("File").UnpackInto(thread, v, &f); err != nil {
		return err
	}
	o, ok := or.outputsByFile[f]
	if !ok {
		repr, err := eval.Repr(thread, f)
		if err != nil {
			return err
		}
		return fmt.Errorf("%s was not declared as part of this target", repr)
	}
	*dst = o
	return nil
}

func (or *targetOutputRegistrar[TReference, TMetadata]) Canonicalize(thread *eval.Thread, v eval.Value) (eval.Value, error) {
	var o *targetOutput[TMetadata]
	if err := or.UnpackInto(thread, v, &o); err != nil {
		return nil, err
	}
	return v, nil
}

func (targetOutputRegistrar[TReference, TMetadata]) GetConcatenationOperator() syntax.Token {
	return syntax.PLUS
}

// targetContext contains the state that is shared by the ctx objects
// that are provided to the implementation functions of rules, aspects
// and subrules. This includes the ability to declare outputs and
// actions, and to access the toolchains of exec groups.
type targetContext[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	computer                    *baseComputer[TReference, TMetadata]
	context                     context.Context
	environment                 ConfiguredTargetEnvironment[TReference, TMetadata]
	valueEncodingOptionsFactory *valueEncodingOptionsFactory[TReference, TMetadata]
	starlarkValueEncoders       *StarlarkValueEncoders[TReference]
	analysisEncoders            *Encoders[TReference]
	targetLabel                 label.CanonicalLabel
	configurationReference      model_core.Message[model_core_pb.DecodableReferenceView, TReference]
	namedExecGroups             model_core.Message[protorecord.Repeated[model_starlark_pb.NamedExecGroupView], TReference]
	execGroups                  []targetContextExecGroupState
	executableFileToFilesToRun  map[*model_starlark.File[TReference, TMetadata]]model_core.Message[model_starlark_pb.StructView, TReference]
	outputRegistrar             *targetOutputRegistrar[TReference, TMetadata]
	actionEncoder               model_encoding.DeterministicBinaryEncoder
	directoryCreationParameters *model_filesystem.DirectoryCreationParameters
	fileCreationParameters      *model_filesystem.FileCreationParameters
	actions                     model_core.PatchedMessageList[*model_analysis_pb.ConfiguredTarget_Value_Action_LeafBuilder, TMetadata]
}

// ruleContext is the ctx object that is provided to the
// implementation function of a rule.
type ruleContext[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	*targetContext[TReference, TMetadata]

	ruleIdentifier    label.CanonicalStarlarkIdentifier
	ruleDefinition    model_core.Message[model_starlark_pb.Rule_DefinitionView, TReference]
	ruleTarget        model_core.Message[model_starlark_pb.RuleTargetView, TReference]
	features          model_starlark.FeatureSet
	attr              eval.Value
	splitAttr         eval.Value
	buildSettingValue eval.Value
	executable        eval.Value
	file              eval.Value
	files             eval.Value
	outputs           eval.Value
	tags              eval.List
}

var _ eval.HasAttrs = (*ruleContext[object.GlobalReference, model_core.ReferenceMetadata])(nil)

// Repr writes the representation of the value.
func (rc *ruleContext[TReference, TMetadata]) Repr(_ *eval.Thread, printer *eval.Printer) error {
	printer.WriteString(fmt.Sprintf("<ctx for %s>", rc.targetLabel.String()))
	return nil
}

func (ruleContext[TReference, TMetadata]) Type() string {
	return "ctx"
}

func (ruleContext[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (rc *ruleContext[TReference, TMetadata]) Attr(thread *eval.Thread, name string) (eval.Value, error) {
	switch name {
	case "actions":
		return &targetContextActions[TReference, TMetadata]{
			targetContext: rc.targetContext,
		}, nil
	case "attr":
		return rc.attr, nil
	case "bin_dir":
		configurationComponent, err := model_starlark.ConfigurationReferenceToComponent(rc.configurationReference)
		if err != nil {
			return nil, err
		}
		return model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
			"path": eval.String(model_starlark.ComponentStrBazelOut + "/" + configurationComponent + "/" + model_starlark.ComponentStrBin),
		}), nil
	case "build_setting_value":
		if rc.buildSettingValue == nil {
			buildSetting := rc.ruleTarget.Message.GetBuildSetting()
			if !buildSetting.IsSet() {
				return nil, eval.NoSuchAttrError{Value: rc, Name: name}
			}

			targetLabelStr := rc.targetLabel.String()
			override, err := btree.Find(
				rc.context,
				rc.analysisEncoders.Readers.BuildSettingOverride,
				getBuildSettingOverridesFromReference(rc.configurationReference),
				func(entry model_core.Message[model_starlark_pb.BuildSettingOverrideListView, TReference]) (int, model_core_pb.DecodableReferenceView) {
					switch entry.Message.WhichLevel() {
					case model_core_btree_pb.Node_Leaf_case:
						return strings.Compare(targetLabelStr, entry.Message.GetLeaf().GetLabel()), model_core_pb.DecodableReferenceView{}
					case model_core_btree_pb.Node_Parent_case:
						parent := entry.Message.GetParent()
						return strings.Compare(targetLabelStr, parent.GetSummary().GetFirstLabel()), parent.GetReference()
					default:
						return 0, model_core_pb.DecodableReferenceView{}
					}
				},
			)
			if err != nil {
				return nil, err
			}

			var encodedValue model_core.Message[model_starlark_pb.ValueView, TReference]
			if override.IsSet() {
				overrideLeaf := override.Message.GetLeaf()
				if !overrideLeaf.IsSet() {
					return nil, errors.New("build setting override is not a valid leaf")
				}
				encodedValue = model_core.Nested(override, override.Message.GetLeaf().GetValue())
			} else {
				encodedValue = model_core.Nested(rc.ruleTarget, buildSetting.GetDefault())
			}

			value, err := model_starlark.DecodeValue[TReference, TMetadata](thread, encodedValue, nil)
			if err != nil {
				return nil, err
			}
			rc.buildSettingValue = value
		}
		return rc.buildSettingValue, nil
	case "disabled_features":
		return stringsToStarlarkList(rc.features.GetDisabled()), nil
	case "exec_groups":
		return &targetContextExecGroups[TReference, TMetadata]{
			targetContext: rc.targetContext,
		}, nil
	case "executable":
		return rc.executable, nil
	case "features":
		return stringsToStarlarkList(rc.features.GetEnabled()), nil
	case "file":
		return rc.file, nil
	case "files":
		return rc.files, nil
	case "info_file":
		// TODO: Fill all of this in properly.
		return model_starlark.NewFile[TReference, TMetadata](
			model_core.NewSimpleMessage[TReference](protorecord.ToView(
				(&model_starlark_pb.FileBuilder{}).
					SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
						SetTargetName("stamp").
						SetType(model_starlark_pb.File_Owner_FILE).Build()).
					SetLabel("@@builtins_core+//:stable-status.txt").
					Build(),
			)),
		), nil
	case "label":
		return model_starlark.NewLabel[TReference, TMetadata](rc.targetLabel.AsResolved()), nil
	case "outputs":
		return rc.outputs, nil
	case "split_attr":
		return rc.splitAttr, nil
	case "version_file":
		// TODO: Fill all of this in properly.
		return model_starlark.NewFile[TReference, TMetadata](
			model_core.NewSimpleMessage[TReference](protorecord.ToView(
				(&model_starlark_pb.FileBuilder{}).
					SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
						SetTargetName("stamp").
						SetType(model_starlark_pb.File_Owner_FILE).Build()).
					SetLabel("@@builtins_core+//:volatile-status.txt").
					Build(),
			)),
		), nil
	default:
		return nil, eval.NoSuchAttrError{Value: rc, Name: name}
	}
}

var ruleContextAttrNames = []string{
	"actions",
	"attr",
	"bin_dir",
	"disabled_features",
	"exec_groups",
	"executable",
	"features",
	"file",
	"files",
	"info_file",
	"label",
	"outputs",
	"split_attr",
	"version_file",
}

func (rc *ruleContext[TReference, TMetadata]) AttrNames(*eval.Thread) ([]string, error) {
	attrNames := append([]string(nil), ruleContextAttrNames...)
	if rc.ruleTarget.Message.GetBuildSetting().IsSet() {
		attrNames = append(attrNames, "build_setting_value")
	}
	return attrNames, nil
}

func (rc *targetContext[TReference, TMetadata]) setOutputToStaticDirectory(output *targetOutput[TMetadata], capturableDirectory model_filesystem.CapturableDirectory[TMetadata, TMetadata]) error {
	var createdDirectory model_filesystem.CreatedDirectory[TMetadata]
	group, groupCtx := errgroup.WithContext(rc.context)
	group.Go(func() error {
		return model_filesystem.CreateDirectoryMerkleTree(
			groupCtx,
			semaphore.NewWeighted(1),
			group,
			rc.directoryCreationParameters,
			capturableDirectory,
			model_filesystem.NewSimpleDirectoryMerkleTreeCapturer(rc.environment),
			&createdDirectory,
		)
	})
	if err := group.Wait(); err != nil {
		return err
	}

	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	staticPackageDirectory := &model_analysis_pb.TargetOutputDefinition_StaticPackageDirectoryBuilder{}
	model_filesystem.AddCreatedDirectoryEntries(&createdDirectory, patcher, staticPackageDirectory.AddEntries)
	return output.setDefinition(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.TargetOutputDefinitionBuilder{}).SetStaticPackageDirectory(staticPackageDirectory.Build()),
			patcher,
		),
	)
}

// getFileOrFilesToRunProvider takes a File or a FilesToRunProvider and
// returns it as a typed value.
func (rc *targetContext[TReference, TMetadata]) getFileOrFilesToRunProvider(thread *eval.Thread, value any) (*model_starlark.File[TReference, TMetadata], *model_starlark.Struct[TReference, TMetadata], error) {
	switch typedValue := value.(type) {
	case *model_starlark.File[TReference, TMetadata]:
		if filesToRun, ok := rc.executableFileToFilesToRun[typedValue]; ok {
			// File originated from ctx.executable. return the
			// FilesToRunProvider from which it originated
			// instead. This is done so that if such a File is
			// provided to ctx.actions.run(tools=[...]), its
			// runfiles are added to the input root as well.
			decodedFilesToRun, err := model_starlark.DecodeStruct[TReference, TMetadata](
				thread,
				filesToRun,
			)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to decode FilesToRunProvider: %w", err)
			}
			return nil, decodedFilesToRun, nil
		}
		return typedValue, nil, nil
	case *model_starlark.Struct[TReference, TMetadata]:
		return nil, typedValue, nil
	default:
		panic("not a File or FilesToRunProvider")
	}
}

type targetContextActions[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	targetContext *targetContext[TReference, TMetadata]
}

var _ eval.HasAttrs = (*targetContextActions[object.GlobalReference, model_core.ReferenceMetadata])(nil)

// Repr writes the representation of the value.
func (targetContextActions[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<ctx.actions>")
	return nil
}

func (targetContextActions[TReference, TMetadata]) Type() string {
	return "ctx.actions"
}

func (targetContextActions[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (rca *targetContextActions[TReference, TMetadata]) Attr(thread *eval.Thread, name string) (eval.Value, error) {
	switch name {
	case "args":
		return eval.NewBuiltin("ctx.actions.args", rca.doArgs), nil
	case "declare_directory":
		return eval.NewBuiltin("ctx.actions.declare_directory", rca.doDeclareDirectory), nil
	case "declare_file":
		return eval.NewBuiltin("ctx.actions.declare_file", rca.doDeclareFile), nil
	case "declare_symlink":
		return eval.NewBuiltin("ctx.actions.declare_symlink", rca.doDeclareSymlink), nil
	case "expand_template":
		return eval.NewBuiltin("ctx.actions.expand_template", rca.doExpandTemplate), nil
	case "run":
		return eval.NewBuiltin("ctx.actions.run", rca.doRun), nil
	case "symlink":
		return eval.NewBuiltin("ctx.actions.symlink", rca.doSymlink), nil
	case "transform_info_file":
		return eval.NewBuiltin("ctx.actions.transform_info_file", rca.doTransformInfoFile), nil
	case "transform_version_file":
		return eval.NewBuiltin("ctx.actions.transform_version_file", rca.doTransformVersionFile), nil
	case "write":
		return eval.NewBuiltin("ctx.actions.write", rca.doWrite), nil
	default:
		return nil, eval.NoSuchAttrError{Value: rca, Name: name}
	}
}

var targetContextActionsAttrNames = []string{
	"args",
	"declare_directory",
	"declare_file",
	"declare_symlink",
	"expand_template",
	"run",
	"symlink",
	"transform_info_file",
	"transform_version_file",
	"write",
}

func (targetContextActions[TReference, TMetadata]) AttrNames(*eval.Thread) ([]string, error) {
	return targetContextActionsAttrNames, nil
}

func (rca *targetContextActions[TReference, TMetadata]) doArgs(thread *eval.Thread, b *eval.Builtin, arguments eval.Args) (eval.Value, error) {
	return &args[TReference, TMetadata]{
		encoder:         rca.targetContext.analysisEncoders.Encoder,
		paramFileFormat: model_analysis_pb.Args_Leaf_UseParamFile_SHELL,
	}, nil
}

func (rca *targetContextActions[TReference, TMetadata]) doDeclareDirectory(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	if len(args.Positional) > 1 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 1", b.Name(), len(args.Positional))
	}
	var filename label.TargetName
	var sibling *model_starlark.File[TReference, TMetadata]
	rc := rca.targetContext
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"filename", unpack.Bind(&filename, unpack.TargetName),
		"sibling?", unpack.Bind(&sibling, unpack.IfNotNone(unpack.Type[*model_starlark.File[TReference, TMetadata]]("File"))),
	); err != nil {
		return nil, err
	}

	return rc.outputRegistrar.registerOutput(filename, sibling, model_starlark_pb.File_Owner_DIRECTORY)
}

func (rca *targetContextActions[TReference, TMetadata]) doDeclareFile(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	if len(args.Positional) > 1 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 1", b.Name(), len(args.Positional))
	}
	var filename label.TargetName
	var sibling *model_starlark.File[TReference, TMetadata]
	rc := rca.targetContext
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"filename", unpack.Bind(&filename, unpack.TargetName),
		"sibling?", unpack.Bind(&sibling, unpack.IfNotNone(unpack.Type[*model_starlark.File[TReference, TMetadata]]("File"))),
	); err != nil {
		return nil, err
	}

	return rc.outputRegistrar.registerOutput(filename, sibling, model_starlark_pb.File_Owner_FILE)
}

func (rca *targetContextActions[TReference, TMetadata]) doDeclareSymlink(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	if len(args.Positional) > 1 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 1", b.Name(), len(args.Positional))
	}
	var filename label.TargetName
	var sibling *model_starlark.File[TReference, TMetadata]
	rc := rca.targetContext
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"filename", unpack.Bind(&filename, unpack.TargetName),
		"sibling?", unpack.Bind(&sibling, unpack.IfNotNone(unpack.Type[*model_starlark.File[TReference, TMetadata]]("File"))),
	); err != nil {
		return nil, err
	}

	return rc.outputRegistrar.registerOutput(filename, sibling, model_starlark_pb.File_Owner_SYMLINK)
}

func (rca *targetContextActions[TReference, TMetadata]) doExpandTemplate(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	if len(args.Positional) != 0 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want 0", b.Name(), len(args.Positional))
	}
	var output *targetOutput[TMetadata]
	var template *model_starlark.File[TReference, TMetadata]
	isExecutable := false
	var substitutions map[string][]byte
	rc := rca.targetContext
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		// Required arguments.
		"output", unpack.Bind(&output, rc.outputRegistrar),
		"template", unpack.Bind(&template, unpack.Type[*model_starlark.File[TReference, TMetadata]]("File")),
		// Optional arguments.
		// TODO: Add TemplateDict and computed_substitutions.
		"is_executable?", unpack.Bind(&isExecutable, unpack.Bool),
		"substitutions?", unpack.Bind(&substitutions, unpack.Dict(unpack.String, unpack.Bytes)),
	); err != nil {
		return nil, err
	}

	if output.fileType != model_starlark_pb.File_Owner_FILE {
		return nil, errors.New("output was not declared as a regular file")
	}
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	templateDefinition := template.GetDefinition()
	expandTemplate := (&model_analysis_pb.TargetOutputDefinition_ExpandTemplateBuilder{}).
		SetTemplate(model_core.EmbedView(patcher, templateDefinition, model_core.NewExistingObjectMetadataCreator(templateDefinition.OutgoingReferences, rc.environment))).
		SetIsExecutable(isExecutable)
	for _, needle := range slices.Sorted(maps.Keys(substitutions)) {
		expandTemplate.AddSubstitutions(
			(&model_analysis_pb.TargetOutputDefinition_ExpandTemplate_SubstitutionBuilder{}).
				SetNeedle([]byte(needle)).
				SetReplacement(substitutions[needle]).Build(),
		)
	}
	return eval.None, output.setDefinition(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.TargetOutputDefinitionBuilder{}).SetExpandTemplate(expandTemplate.Build()),
			patcher,
		),
	)
}

// promoteStringArgumentsToArgs promotes a non-empty list of strings to
// an Args object that when evaluated expands to the same values.
func promoteStringArgumentsToArgs[TMetadata model_core.ReferenceMetadata](
	stringArgumentsListBuilder btree.Builder[model_starlark.ListElement, TMetadata],
	argsList btree.Builder[*model_analysis_pb.ArgsBuilder, TMetadata],
) error {
	elements, err := stringArgumentsListBuilder.FinalizeList()
	if err != nil {
		return err
	}
	list := &model_starlark_pb.ListBuilder{}
	model_starlark.AddListElements(elements.Message, list.AddElements)
	add := (&model_analysis_pb.Args_Leaf_Add_LeafBuilder{}).
		SetValues((&model_starlark_pb.ValueBuilder{}).SetList(list.Build()).Build()).
		SetFormatEach("%s").
		SetSeparate((&model_analysis_pb.Args_Leaf_Add_Leaf_SeparateBuilder{}).Build())
	return argsList.PushChild(model_core.NewPatchedMessage(
		(&model_analysis_pb.ArgsBuilder{}).SetLeaf((&model_analysis_pb.Args_LeafBuilder{}).
			AddAdds((&model_analysis_pb.Args_Leaf_AddBuilder{}).SetLeaf(add.Build()).Build()).Build()),
		elements.Patcher,
	))
}

// newFilesToRunProviderFromStruct converts a Starlark
// FilesToRunProvider object to a Protobuf message, so that it may be
// embedded in a target action definition.
func (rc *targetContext[TReference, TMetadata]) newFilesToRunProviderFromStruct(thread *eval.Thread, s *model_starlark.Struct[TReference, TMetadata]) (model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata], *model_starlark.File[TReference, TMetadata], error) {
	// Unpack individual struct fields.
	type filesToRunProviderFields struct {
		executable           *model_starlark.File[TReference, TMetadata]
		runfilesFiles        *model_starlark.Depset[TReference, TMetadata]
		runfilesSymlinks     *model_starlark.Depset[TReference, TMetadata]
		runfilesRootSymlinks *model_starlark.Depset[TReference, TMetadata]
	}
	var fields filesToRunProviderFields
	if err := unpack.Attrs(
		func(thread *eval.Thread, fields *filesToRunProviderFields) []unpack.AttrUnpacker {
			return []unpack.AttrUnpacker{
				{Name: "executable", Unpacker: unpack.Bind(&fields.executable, unpack.Type[*model_starlark.File[TReference, TMetadata]]("File"))},
				{Name: "_runfiles_files", Unpacker: unpack.Bind(&fields.runfilesFiles, unpack.Type[*model_starlark.Depset[TReference, TMetadata]]("depset"))},
				{Name: "_runfiles_symlinks", Unpacker: unpack.Bind(&fields.runfilesSymlinks, unpack.Type[*model_starlark.Depset[TReference, TMetadata]]("depset"))},
				{Name: "_runfiles_root_symlinks", Unpacker: unpack.Bind(&fields.runfilesRootSymlinks, unpack.Type[*model_starlark.Depset[TReference, TMetadata]]("depset"))},
			}
		},
	).UnpackInto(thread, s, &fields); err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata]{}, nil, err
	}

	// Encode individual fields.
	valueEncodingOptions := rc.valueEncodingOptionsFactory.newValueEncodingOptions(rc.context, nil)
	executable := model_core.Patch(rc.environment, fields.executable.GetDefinition())
	runfilesFiles, err := fields.runfilesFiles.EncodeList(thread, nil, valueEncodingOptions)
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata]{}, nil, fmt.Errorf("runfiles files: %w", err)
	}
	runfilesSymlinks, err := fields.runfilesSymlinks.EncodeList(thread, nil, valueEncodingOptions)
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata]{}, nil, fmt.Errorf("runfiles symlinks: %w", err)
	}
	runfilesRootSymlinks, err := fields.runfilesRootSymlinks.EncodeList(thread, nil, valueEncodingOptions)
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata]{}, nil, fmt.Errorf("runfiles root symlinks: %w", err)
	}

	patchedFilesToRunProvider, err := inlinedtree.Build(
		inlinedtree.CandidateList[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata]{
			// Fields that should always be inlined into the
			// FilesToRunProvider.
			inlinedtree.AlwaysInline(
				executable.Patcher,
				func(filesToRunProvider model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata]) {
					filesToRunProvider.Message.SetExecutable(executable.Message)
				},
			),
			// Fields that can be stored externally if needed.
			{
				ExternalMessage: runfilesFiles.ToMarshaler(model_format.MessageListMarshaler[model_starlark.ListElement]{}),
				Encoder:         rc.analysisEncoders.Encoder,
				ParentAppender: func(
					filesToRunProvider model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
				) error {
					runfilesFiles, err := btree.MaybeMergeNodes(
						runfilesFiles.Message,
						externalObject,
						filesToRunProvider.Patcher,
						btree.Capturing(
							rc.context,
							valueEncodingOptions.ObjectCapturer,
							model_starlark.ComputeListElementParentNode,
						),
					)
					if err != nil {
						return err
					}
					model_starlark.AddListElements(runfilesFiles, filesToRunProvider.Message.AddRunfilesFiles)
					return nil
				},
			},
			{
				ExternalMessage: runfilesSymlinks.ToMarshaler(model_format.MessageListMarshaler[model_starlark.ListElement]{}),
				Encoder:         rc.analysisEncoders.Encoder,
				ParentAppender: func(
					filesToRunProvider model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
				) error {
					runfilesSymlinks, err := btree.MaybeMergeNodes(
						runfilesSymlinks.Message,
						externalObject,
						filesToRunProvider.Patcher,
						btree.Capturing(
							rc.context,
							valueEncodingOptions.ObjectCapturer,
							model_starlark.ComputeListElementParentNode,
						),
					)
					if err != nil {
						return err
					}
					model_starlark.AddListElements(runfilesSymlinks, filesToRunProvider.Message.AddRunfilesSymlinks)
					return nil
				},
			},
			{
				ExternalMessage: runfilesRootSymlinks.ToMarshaler(model_format.MessageListMarshaler[model_starlark.ListElement]{}),
				Encoder:         rc.analysisEncoders.Encoder,
				ParentAppender: func(
					filesToRunProvider model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
				) error {
					runfilesRootSymlinks, err := btree.MaybeMergeNodes(
						runfilesRootSymlinks.Message,
						externalObject,
						filesToRunProvider.Patcher,
						btree.Capturing(
							rc.context,
							valueEncodingOptions.ObjectCapturer,
							model_starlark.ComputeListElementParentNode,
						),
					)
					if err != nil {
						return err
					}
					model_starlark.AddListElements(runfilesRootSymlinks, filesToRunProvider.Message.AddRunfilesRootSymlinks)
					return nil
				},
			},
		},
		rc.computer.chunkingParameters.GetInlinedTreeOptions(),
	)
	return patchedFilesToRunProvider, fields.executable, err
}

func (rca *targetContextActions[TReference, TMetadata]) doRun(thread *eval.Thread, b *eval.Builtin, fnArgs eval.Args) (eval.Value, error) {
	if len(fnArgs.Positional) != 0 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want 0", b.Name(), len(fnArgs.Positional))
	}
	currentFilePackage, err := model_starlark.CurrentFilePackage(thread)
	if err != nil {
		return nil, err
	}
	var executable any
	var outputs []*targetOutput[TMetadata]
	var arguments []any
	var env map[string]string
	execGroup := ""
	var executionRequirements map[string]string
	var inputs *model_starlark.Depset[TReference, TMetadata]
	mnemonic := ""
	var progressMessage string
	var resourceSet eval.Function
	var toolchain *label.ResolvedLabel
	var tools []any
	useDefaultShellEnv := false
	rc := rca.targetContext
	if err := eval.UnpackArgs(
		thread, b.Name(), fnArgs,
		// Required arguments.
		"executable", unpack.Bind(&executable, unpack.Or([]unpack.UnpackerInto[any]{
			unpack.Decay(unpack.String),
			unpack.Decay(unpack.Type[*model_starlark.File[TReference, TMetadata]]("File")),
			unpack.Decay(unpack.Type[*model_starlark.Struct[TReference, TMetadata]]("struct")),
		})),
		"outputs", unpack.Bind(&outputs, unpack.List(rc.outputRegistrar)),
		// Optional arguments.
		"arguments?", unpack.Bind(&arguments, unpack.List(unpack.Or([]unpack.UnpackerInto[any]{
			unpack.Decay(unpack.Type[*args[TReference, TMetadata]]("Args")),
			unpack.Decay(unpack.String),
		}))),
		"env?", unpack.Bind(&env, unpack.Dict(unpack.String, unpack.String)),
		"exec_group?", unpack.Bind(&execGroup, unpack.IfNotNone(unpack.String)),
		"execution_requirements?", unpack.Bind(&executionRequirements, unpack.IfNotNone(unpack.Dict(unpack.String, unpack.String))),
		"inputs?", unpack.Bind(&inputs, unpack.Or([]unpack.UnpackerInto[*model_starlark.Depset[TReference, TMetadata]]{
			unpack.Type[*model_starlark.Depset[TReference, TMetadata]]("depset"),
			model_starlark.NewListToDepsetUnpackerInto[TReference, TMetadata](
				unpack.Canonicalize(unpack.Type[*model_starlark.File[TReference, TMetadata]]("File")),
			),
		})),
		"mnemonic?", unpack.Bind(&mnemonic, unpack.IfNotNone(unpack.String)),
		"progress_message?", unpack.Bind(&progressMessage, unpack.IfNotNone(unpack.String)),
		"resource_set?", unpack.Bind(&resourceSet, unpack.IfNotNone(unpack.Type[eval.Function]("function"))),
		"toolchain?", unpack.Bind(&toolchain, unpack.IfNotNone(unpack.Pointer(model_starlark.NewLabelOrStringUnpackerInto[TReference, TMetadata](currentFilePackage)))),
		"tools?", unpack.Bind(&tools, unpack.Or([]unpack.UnpackerInto[[]any]{
			unpack.Singleton(unpack.Decay(unpack.Type[*model_starlark.Depset[TReference, TMetadata]]("depset"))),
			unpack.List(unpack.Or([]unpack.UnpackerInto[any]{
				unpack.Decay(unpack.Type[*model_starlark.Depset[TReference, TMetadata]]("depset")),
				unpack.Decay(unpack.Type[*model_starlark.File[TReference, TMetadata]]("File")),
				unpack.Decay(unpack.Type[*model_starlark.Struct[TReference, TMetadata]]("struct")),
			})),
		})),
		"use_default_shell_env?", unpack.Bind(&useDefaultShellEnv, unpack.Bool),
	); err != nil {
		return nil, err
	}

	valueEncodingOptions := rc.valueEncodingOptionsFactory.newValueEncodingOptions(rc.context, nil)
	var inputsDirect []eval.Value
	toolsParentNodeComputer := btree.Capturing(rc.context, valueEncodingOptions.ObjectCapturer, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], childNodes model_core.Message[[]*model_analysis_pb.FilesToRunProviderBuilder, object.LocalReference]) model_core.PatchedMessage[*model_analysis_pb.FilesToRunProviderBuilder, TMetadata] {
		return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) *model_analysis_pb.FilesToRunProviderBuilder {
			return (&model_analysis_pb.FilesToRunProviderBuilder{}).SetParent((&model_analysis_pb.FilesToRunProvider_ParentBuilder{}).SetReference(patcher.AddDecodableReference(createdObject).Build()).Build())
		})
	})
	toolsBuilder := btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			valueEncodingOptions.ObjectChunkingParameters,
			/* isParent = */ func(filesToRunProvider *model_analysis_pb.FilesToRunProviderBuilder) bool {
				return filesToRunProvider.HasParent()
			},
		),
		btree.NewObjectCreatingNodeMerger(
			rc.analysisEncoders.Encoder,
			valueEncodingOptions.ObjectReferenceFormat,
			toolsParentNodeComputer,
		),
	)
	defer toolsBuilder.Discard()

	// Derive argv0 from the executable. Even though it's not
	// explicitly documented, the executable is also treated as a
	// tool dependency.
	argv0, ok := executable.(string)
	if !ok {
		executableFile, executableFilesToRunProvider, err := rc.getFileOrFilesToRunProvider(thread, executable)
		if err != nil {
			return nil, fmt.Errorf("executable: %w", err)
		}

		if executableFile != nil {
			inputsDirect = append(inputsDirect, executableFile)
		} else {
			var patchedFilesToRun model_core.PatchedMessage[*model_analysis_pb.FilesToRunProvider_LeafBuilder, TMetadata]
			patchedFilesToRun, executableFile, err = rc.newFilesToRunProviderFromStruct(thread, executableFilesToRunProvider)
			if err != nil {
				return nil, fmt.Errorf("executable: %w", err)
			}
			if err := toolsBuilder.PushChild(
				model_core.NewPatchedMessage(
					(&model_analysis_pb.FilesToRunProviderBuilder{}).SetLeaf(patchedFilesToRun.Message.Build()),
					patchedFilesToRun.Patcher,
				),
			); err != nil {
				return nil, fmt.Errorf("executable: %w", err)
			}
		}

		argv0, err = model_starlark.FileGetInputRootPath(executableFile.GetDefinition(), nil)
		if err != nil {
			return nil, fmt.Errorf("executable: %w", err)
		}
	}

	// Use the name of the first output file as a somewhat stable
	// identifier of the action. As this identifier is local to the
	// configured target, it doesn't need to be too long to be
	// unique.
	if len(outputs) == 0 {
		return nil, errors.New("action has no outputs")
	}
	actionID := []byte(outputs[0].packageRelativePath.String())
	if maxLength := 16; len(actionID) >= maxLength {
		h := sha256.Sum256(actionID)
		actionID = h[:maxLength]
	}

	// Encode all arguments. Arguments may be a mixture of strings
	// and Args objects.
	//
	// Promote any runs of string arguments to equivalent Args
	// objects taking a list. That way, computation of target
	// actions only needs to process Args objects.
	stringArgumentsListBuilder := model_starlark.NewListBuilder(valueEncodingOptions)
	encodedArgv0, err := model_starlark.EncodeValue[TReference, TMetadata](thread, eval.String(argv0), nil, nil, valueEncodingOptions)
	if err != nil {
		return nil, err
	}
	if err := stringArgumentsListBuilder.PushChild(
		model_core.NewPatchedMessage(model_starlark.NewListElementLeaf(encodedArgv0.Message), encodedArgv0.Patcher),
	); err != nil {
		return nil, err
	}

	argsParentNodeComputer := btree.Capturing(rc.context, valueEncodingOptions.ObjectCapturer, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], childNodes model_core.Message[[]*model_analysis_pb.ArgsBuilder, object.LocalReference]) model_core.PatchedMessage[*model_analysis_pb.ArgsBuilder, TMetadata] {
		return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) *model_analysis_pb.ArgsBuilder {
			return (&model_analysis_pb.ArgsBuilder{}).SetParent((&model_analysis_pb.Args_ParentBuilder{}).SetReference(patcher.AddDecodableReference(createdObject).Build()).Build())
		})
	})
	argsListBuilder := btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			valueEncodingOptions.ObjectChunkingParameters,
			/* isParent = */ func(args *model_analysis_pb.ArgsBuilder) bool {
				return args.HasParent()
			},
		),
		btree.NewObjectCreatingNodeMerger(
			rc.analysisEncoders.Encoder,
			valueEncodingOptions.ObjectReferenceFormat,
			argsParentNodeComputer,
		),
	)
	defer argsListBuilder.Discard()

	gotStringArguments := true
	for _, argument := range arguments {
		switch typedArgument := argument.(type) {
		case *args[TReference, TMetadata]:
			if gotStringArguments {
				if err := promoteStringArgumentsToArgs(stringArgumentsListBuilder, argsListBuilder); err != nil {
					return nil, err
				}
				gotStringArguments = false
			}
			encodedArgs, err := typedArgument.Encode(thread, nil, valueEncodingOptions)
			if err != nil {
				return nil, err
			}
			if err := argsListBuilder.PushChild(
				model_core.NewPatchedMessage(
					(&model_analysis_pb.ArgsBuilder{}).SetLeaf(encodedArgs.Message.Build()),
					encodedArgs.Patcher,
				),
			); err != nil {
				return nil, err
			}
		case string:
			if !gotStringArguments {
				stringArgumentsListBuilder = model_starlark.NewListBuilder(valueEncodingOptions)
				gotStringArguments = true
			}
			encodedTypedArgument, err := model_starlark.EncodeValue[TReference, TMetadata](thread, eval.String(typedArgument), nil, nil, valueEncodingOptions)
			if err != nil {
				return nil, err
			}
			if err := stringArgumentsListBuilder.PushChild(
				model_core.NewPatchedMessage(model_starlark.NewListElementLeaf(encodedTypedArgument.Message), encodedTypedArgument.Patcher),
			); err != nil {
				return nil, err
			}
		default:
			panic("unexpected argument type")
		}
	}
	if gotStringArguments {
		if err := promoteStringArgumentsToArgs(stringArgumentsListBuilder, argsListBuilder); err != nil {
			return nil, err
		}
	}
	argsList, err := argsListBuilder.FinalizeList()
	if err != nil {
		return nil, err
	}
	defer argsList.Discard()

	envList, envParentNodeComputer, err := convertDictToEnvironmentVariableList(
		rc.context,
		env,
		rc.actionEncoder,
		valueEncodingOptions.ObjectReferenceFormat,
		rc.environment,
	)
	if err != nil {
		return nil, err
	}
	defer envList.Discard()

	execGroups := rc.namedExecGroups.Message
	execGroupIndex, ok := sort.Find(
		execGroups.Len(),
		func(i int) int { return strings.Compare(execGroup, execGroups.At(i).GetName()) },
	)
	if !ok {
		return nil, fmt.Errorf("rule does not have an exec group with name %#v", execGroup)
	}

	// Determine the set of output paths to capture. Those need to
	// be stored in a tree, which the worker uses after execution
	// completes to determine which parts of the input root to
	// capture.
	var outputPathPatternSet model_command.PathPatternSet[TMetadata]
	for _, output := range outputs {
		if err := output.setDefinition(
			model_core.NewSimplePatchedMessage[TMetadata](
				(&model_analysis_pb.TargetOutputDefinitionBuilder{}).SetActionId(actionID),
			),
		); err != nil {
			return nil, err
		}
		outputPathPatternSet.Add(strings.SplitSeq(output.packageRelativePath.String(), "/"))
	}
	outputPathPatternChildren, err := outputPathPatternSet.ToBuilder(
		rc.context,
		rc.actionEncoder,
		rc.computer.chunkingParameters.GetInlinedTreeOptions(),
		rc.environment,
	)
	if err != nil {
		return nil, err
	}
	defer outputPathPatternChildren.Discard()

	// Tools such as compilers tend to expect that parent
	// directories of output files already exist. Create a directory
	// hierarchy containing the parent directories of all output
	// files. This directory will get merged into the input root.
	var initialOutputDirectory changeTrackingDirectory[TReference, TMetadata]
	for _, output := range outputs {
		stack := util.NewNonEmptyStack(&initialOutputDirectory)
		var r path.ScopeWalker
		if output.fileType == model_starlark_pb.File_Owner_DIRECTORY {
			// For directory outputs, Bazel also creates the
			// directory itself. Not just its parents.
			r = &changeTrackingDirectoryNewDirectoryResolver[TReference, TMetadata]{stack: stack}
		} else {
			r = &changeTrackingDirectoryNewFileResolver[TReference, TMetadata]{stack: stack}
		}
		if err := path.Resolve(path.UNIXFormat.NewParser(output.packageRelativePath.String()), r); err != nil {
			return nil, fmt.Errorf("failed to create parent directory for output %#v: %w", output.packageRelativePath.String(), err)
		}
	}
	var createdInitialOutputDirectory model_filesystem.CreatedDirectory[TMetadata]
	defer createdInitialOutputDirectory.Discard()
	group, groupCtx := errgroup.WithContext(rc.context)
	group.Go(func() error {
		return model_filesystem.CreateDirectoryMerkleTree(
			groupCtx,
			semaphore.NewWeighted(1),
			group,
			rc.directoryCreationParameters,
			&capturableChangeTrackingDirectory[TReference, TMetadata]{
				directory: &initialOutputDirectory,
				options:   &capturableChangeTrackingDirectoryOptions[TReference, TMetadata]{},
			},
			model_filesystem.NewSimpleDirectoryMerkleTreeCapturer(rc.environment),
			&createdInitialOutputDirectory,
		)
	})
	if err := group.Wait(); err != nil {
		return nil, err
	}

	// Gather inputs and tools.
	//
	// If tools are provided in the form of depsets, or Files that
	// are not provided by a label attribute marked executable=True,
	// they will not have their runfiles directories added to the
	// input root. Demote such tools to regular inputs.
	var inputsTransitive []*model_starlark.Depset[TReference, TMetadata]
	if inputs != nil {
		inputsTransitive = append(inputsTransitive, inputs)
	}
	for i, tool := range tools {
		if d, ok := tool.(*model_starlark.Depset[TReference, TMetadata]); ok {
			inputsTransitive = append(inputsTransitive, d)
		} else {
			if toolFile, toolFilesToRunProvider, err := rc.getFileOrFilesToRunProvider(thread, tool); err != nil {
				return nil, fmt.Errorf("tool at index %d: %w", i, err)
			} else if toolFile != nil {
				inputsDirect = append(inputsDirect, toolFile)
			} else {
				patchedFilesToRun, _, err := rc.newFilesToRunProviderFromStruct(thread, toolFilesToRunProvider)
				if err != nil {
					return nil, fmt.Errorf("tool at index %d: %w", i, err)
				}
				if err := toolsBuilder.PushChild(
					model_core.NewPatchedMessage(
						(&model_analysis_pb.FilesToRunProviderBuilder{}).SetLeaf(patchedFilesToRun.Message.Build()),
						patchedFilesToRun.Patcher,
					),
				); err != nil {
					return nil, fmt.Errorf("tool at index %d: %w", i, err)
				}
			}
		}
	}

	mergedInputs, err := model_starlark.NewDepsetContents(thread, inputsDirect, inputsTransitive, model_starlark_pb.Depset_DEFAULT)
	if err != nil {
		return nil, err
	}
	encodedInputs, err := mergedInputs.EncodeList(thread, nil, valueEncodingOptions)
	if err != nil {
		return nil, err
	}
	defer encodedInputs.Discard()

	toolsList, err := toolsBuilder.FinalizeList()
	if err != nil {
		return nil, err
	}
	defer toolsList.Discard()

	actionDefinition, err := inlinedtree.Build(
		inlinedtree.CandidateList[*model_analysis_pb.TargetActionDefinitionBuilder, TMetadata]{
			// Fields that should always be inlined into the
			// action definition.
			inlinedtree.AlwaysInline(
				model_core.NewReferenceMessagePatcher[TMetadata](),
				func(actionDefinition model_core.PatchedMessage[*model_analysis_pb.TargetActionDefinitionBuilder, TMetadata]) {
					actionDefinition.Message.
						SetPlatformPkixPublicKey(rc.execGroups[execGroupIndex].platformPkixPublicKey).
						SetUseDefaultShellEnv(useDefaultShellEnv)
				},
			),
			// Fields that can be stored externally if needed.
			{
				ExternalMessage: argsList.ToMarshaler(model_format.MessageListMarshaler[*model_analysis_pb.ArgsBuilder]{}),
				Encoder:         rc.analysisEncoders.Encoder,
				ParentAppender: func(
					actionDefinition model_core.PatchedMessage[*model_analysis_pb.TargetActionDefinitionBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
				) error {
					arguments, err := btree.MaybeMergeNodes(
						argsList.Message,
						externalObject,
						actionDefinition.Patcher,
						argsParentNodeComputer,
					)
					if err != nil {
						return err
					}
					for _, argument := range arguments {
						actionDefinition.Message.AddArguments(argument.Build())
					}
					return nil
				},
			},
			{
				ExternalMessage: envList.ToMarshaler(model_format.MessageListMarshaler[*model_command_pb.EnvironmentVariableList_ElementBuilder]{}),
				Encoder:         rc.actionEncoder,
				ParentAppender: func(
					actionDefinition model_core.PatchedMessage[*model_analysis_pb.TargetActionDefinitionBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
				) error {
					env, err := btree.MaybeMergeNodes(
						envList.Message,
						externalObject,
						actionDefinition.Patcher,
						envParentNodeComputer,
					)
					if err != nil {
						return err
					}
					for _, variable := range env {
						actionDefinition.Message.AddEnv(variable.Build())
					}
					return nil
				},
			},
			{
				ExternalMessage: encodedInputs.ToMarshaler(model_format.MessageListMarshaler[model_starlark.ListElement]{}),
				Encoder:         rc.analysisEncoders.Encoder,
				ParentAppender: func(
					actionDefinition model_core.PatchedMessage[*model_analysis_pb.TargetActionDefinitionBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
				) error {
					inputs, err := btree.MaybeMergeNodes(
						encodedInputs.Message,
						externalObject,
						actionDefinition.Patcher,
						btree.Capturing(
							rc.context,
							valueEncodingOptions.ObjectCapturer,
							model_starlark.ComputeListElementParentNode,
						),
					)
					if err != nil {
						return err
					}
					model_starlark.AddListElements(inputs, actionDefinition.Message.AddInputs)
					return nil
				},
			},
			{
				ExternalMessage: toolsList.ToMarshaler(model_format.MessageListMarshaler[*model_analysis_pb.FilesToRunProviderBuilder]{}),
				Encoder:         rc.analysisEncoders.Encoder,
				ParentAppender: func(
					actionDefinition model_core.PatchedMessage[*model_analysis_pb.TargetActionDefinitionBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
				) error {
					tools, err := btree.MaybeMergeNodes(
						toolsList.Message,
						externalObject,
						actionDefinition.Patcher,
						toolsParentNodeComputer,
					)
					if err != nil {
						return err
					}
					for _, tool := range tools {
						actionDefinition.Message.AddTools(tool.Build())
					}
					return nil
				},
			},
			{
				ExternalMessage: model_command.PathPatternChildrenMarshaler(outputPathPatternChildren),
				Encoder:         rc.actionEncoder,
				ParentAppender: inlinedtree.Capturing(rc.context, rc.environment, func(
					actionDefinition model_core.PatchedMessage[*model_analysis_pb.TargetActionDefinitionBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.MetadataEntry[TMetadata]],
				) {
					if outputPathPattern := model_command.GetPathPatternWithChildren(
						outputPathPatternChildren,
						externalObject,
						actionDefinition.Patcher,
					); outputPathPattern != nil {
						actionDefinition.Message.SetOutputPathPattern(outputPathPattern.Build())
					}
				}),
			},
			{
				ExternalMessage: createdInitialOutputDirectory.NewInlineCandidateMarshaler(),
				Encoder:         rc.directoryCreationParameters.GetEncoder(),
				ParentAppender: func(
					actionDefinition model_core.PatchedMessage[*model_analysis_pb.TargetActionDefinitionBuilder, TMetadata],
					externalObject *model_core.Decodable[model_core.CreatedObject[TMetadata]],
				) error {
					return model_filesystem.AppendCreatedDirectoryToParent(
						rc.context,
						rc.environment,
						&createdInitialOutputDirectory,
						externalObject,
						actionDefinition.Patcher,
						actionDefinition.Message.AddInitialOutputDirectory,
					)
				},
			},
		},
		rc.computer.chunkingParameters.GetInlinedTreeOptions(),
	)
	if err != nil {
		return nil, err
	}
	rc.actions = append(rc.actions, model_core.NewPatchedMessage(
		(&model_analysis_pb.ConfiguredTarget_Value_Action_LeafBuilder{}).
			SetId(actionID).
			SetDefinition(actionDefinition.Message.Build()),
		actionDefinition.Patcher,
	))
	return eval.None, nil
}

type singleSymlinkDirectory[TFile, TDirectory model_core.ReferenceMetadata] struct {
	components []path.Component
	target     path.Parser
}

func (singleSymlinkDirectory[TFile, TDirectory]) Close() error {
	return nil
}

func (d *singleSymlinkDirectory[TFile, TDirectory]) ReadDir() ([]filesystem.FileInfo, error) {
	fileType := filesystem.FileTypeDirectory
	if len(d.components) == 1 {
		fileType = filesystem.FileTypeSymlink
	}
	return []filesystem.FileInfo{
		filesystem.NewFileInfo(d.components[0], fileType, false),
	}, nil
}

func (d *singleSymlinkDirectory[TFile, TDirectory]) Readlink(name path.Component) (path.Parser, error) {
	return d.target, nil
}

func (d *singleSymlinkDirectory[TFile, TDirectory]) EnterCapturableDirectory(name path.Component) (*model_filesystem.CreatedDirectory[TDirectory], model_filesystem.CapturableDirectory[TDirectory, TFile], error) {
	return nil, &singleSymlinkDirectory[TFile, TDirectory]{
		components: d.components[1:],
		target:     d.target,
	}, nil
}

func (singleSymlinkDirectory[TFile, TDirectory]) OpenForFileMerkleTreeCreation(name path.Component) (model_filesystem.CapturableFile[TFile], error) {
	panic("directory only contains a symlink")
}

func (rca *targetContextActions[TReference, TMetadata]) doSymlink(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	var output *targetOutput[TMetadata]
	var targetFile *model_starlark.File[TReference, TMetadata]
	var targetPath path.Parser
	isExecutable := false
	progressMessage := ""
	targetType := ""
	useExecRootForSource := false
	rc := rca.targetContext
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"output", unpack.Bind(&output, rc.outputRegistrar),
		"target_file?", unpack.Bind(&targetFile, unpack.IfNotNone(unpack.Type[*model_starlark.File[TReference, TMetadata]]("File"))),
		"target_path?", unpack.Bind(&targetPath, unpack.PathParser(path.UNIXFormat)),
		"is_executable?", unpack.Bind(&isExecutable, unpack.Bool),
		"progress_message?", unpack.Bind(&progressMessage, unpack.IfNotNone(unpack.String)),
		"target_type?", unpack.Bind(&targetType, unpack.IfNotNone(unpack.String)),
		"use_exec_root_for_source?", unpack.Bind(&useExecRootForSource, unpack.Bool),
	); err != nil {
		return nil, err
	}

	if useExecRootForSource {
		return nil, errors.New("this implementation does not support use_exec_root_for_source=True")
	}
	if isExecutable && output.fileType != model_starlark_pb.File_Owner_FILE {
		return nil, errors.New("is_executable=True can only be used in combination with regular file outputs")
	}

	if targetFile != nil {
		if targetPath != nil {
			return nil, errors.New("target_file and target_path cannot be specified at the same time")
		}
		if output.fileType != model_starlark_pb.File_Owner_DIRECTORY && output.fileType != model_starlark_pb.File_Owner_FILE {
			return nil, errors.New("target_file can only be used in combination with outputs that are declared as directories or regular files")
		}
		targetFileDefinition := targetFile.GetDefinition()
		if o := targetFileDefinition.Message.GetOwner(); o.IsSet() && output.fileType != o.GetType() {
			return nil, errors.New("output and target_file have different file types")
		}

		patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
		return eval.None, output.setDefinition(
			model_core.NewPatchedMessage(
				(&model_analysis_pb.TargetOutputDefinitionBuilder{}).SetSymlink(
					(&model_analysis_pb.TargetOutputDefinition_SymlinkBuilder{}).
						SetTarget(model_core.EmbedView(patcher, targetFileDefinition, model_core.NewExistingObjectMetadataCreator(targetFileDefinition.OutgoingReferences, rc.environment))).
						SetIsExecutable(isExecutable).Build(),
				),
				patcher,
			),
		)
	}

	if targetPath == nil {
		return nil, errors.New("one of target_file or target_path needs to be specified")
	}
	if output.fileType != model_starlark_pb.File_Owner_SYMLINK {
		return nil, errors.New("target_path can only be used in combination with outputs that are declared as symbolic links")
	}

	return eval.None, rc.setOutputToStaticDirectory(
		output,
		&singleSymlinkDirectory[TMetadata, TMetadata]{
			components: output.packageRelativePath.ToComponents(),
			target:     targetPath,
		},
	)
}

func (targetContextActions[TReference, TMetadata]) doTransformInfoFile(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	return eval.None, nil
}

func (targetContextActions[TReference, TMetadata]) doTransformVersionFile(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	return eval.None, nil
}

type singleFileDirectory[TFile, TDirectory model_core.ReferenceMetadata] struct {
	components   []path.Component
	isExecutable bool
	file         model_filesystem.CapturableFile[TFile]
}

func (singleFileDirectory[TFile, TDirectory]) Close() error {
	return nil
}

func (d *singleFileDirectory[TFile, TDirectory]) ReadDir() ([]filesystem.FileInfo, error) {
	fileType := filesystem.FileTypeDirectory
	isExecutable := false
	if len(d.components) == 1 {
		fileType = filesystem.FileTypeRegularFile
		isExecutable = d.isExecutable
	}
	return []filesystem.FileInfo{
		filesystem.NewFileInfo(d.components[0], fileType, isExecutable),
	}, nil
}

func (singleFileDirectory[TFile, TDirectory]) Readlink(name path.Component) (path.Parser, error) {
	panic("directory only contains a regular file")
}

func (d *singleFileDirectory[TFile, TDirectory]) EnterCapturableDirectory(name path.Component) (*model_filesystem.CreatedDirectory[TDirectory], model_filesystem.CapturableDirectory[TDirectory, TFile], error) {
	return nil, &singleFileDirectory[TFile, TDirectory]{
		components:   d.components[1:],
		isExecutable: d.isExecutable,
		file:         d.file,
	}, nil
}

func (d *singleFileDirectory[TFile, TDirectory]) OpenForFileMerkleTreeCreation(name path.Component) (model_filesystem.CapturableFile[TFile], error) {
	return d.file, nil
}

func (rca *targetContextActions[TReference, TMetadata]) doWrite(thread *eval.Thread, b *eval.Builtin, fnArgs eval.Args) (eval.Value, error) {
	if len(fnArgs.Positional) > 3 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 3", b.Name(), len(fnArgs.Positional))
	}
	var output *targetOutput[TMetadata]
	var content any
	isExecutable := false
	mnemonic := ""
	rc := rca.targetContext
	if err := eval.UnpackArgs(
		thread, b.Name(), fnArgs,
		"output", unpack.Bind(&output, rc.outputRegistrar),
		"content", unpack.Bind(&content, unpack.Or([]unpack.UnpackerInto[any]{
			unpack.Decay(unpack.Type[*args[TReference, TMetadata]]("Args")),
			unpack.Decay(model_starlark.NewStoredStringFileContentsUnpackerInto[TReference, TMetadata]()),
			unpack.Decay(unpack.Bytes),
		})),
		"is_executable?", unpack.Bind(&isExecutable, unpack.Bool),
		"mnemonic?", unpack.Bind(&mnemonic, unpack.IfNotNone(unpack.String)),
	); err != nil {
		return nil, err
	}

	if output.fileType != model_starlark_pb.File_Owner_FILE {
		return nil, errors.New("output was not declared as a regular file")
	}

	switch typedContent := content.(type) {
	case *args[TReference, TMetadata]:
		valueEncodingOptions := rc.valueEncodingOptionsFactory.newValueEncodingOptions(rc.context, nil)
		encodedContent, err := typedContent.Encode(thread, nil, valueEncodingOptions)
		if err != nil {
			return nil, err
		}
		return eval.None, output.setDefinition(
			model_core.NewPatchedMessage(
				(&model_analysis_pb.TargetOutputDefinitionBuilder{}).SetWrite(
					(&model_analysis_pb.TargetOutputDefinition_WriteBuilder{}).
						SetContent(encodedContent.Message.Build()).
						SetIsExecutable(isExecutable).Build(),
				),
				encodedContent.Patcher,
			),
		)
	case model_core.Message[model_filesystem_pb.FileContentsView, TReference]:
		// Large string that is backed by storage. Its Merkle
		// tree is identical to the one that would be created
		// below, so there is no need to read the string.
		return eval.None, rc.setOutputToStaticDirectory(
			output,
			&singleFileDirectory[TMetadata, TMetadata]{
				components:   output.packageRelativePath.ToComponents(),
				isExecutable: isExecutable,
				file:         model_filesystem.NewSimpleCapturableFile(model_core.Patch(rc.environment, typedContent)),
			},
		)
	case []byte:
		fileContents, err := model_filesystem.CreateFileMerkleTree(
			rc.context,
			rc.fileCreationParameters,
			cdc.NewBytesPeeker(typedContent),
			model_filesystem.NewSimpleFileMerkleTreeCapturer(rc.environment),
		)
		if err != nil {
			return nil, err
		}

		return eval.None, rc.setOutputToStaticDirectory(
			output,
			&singleFileDirectory[TMetadata, TMetadata]{
				components:   output.packageRelativePath.ToComponents(),
				isExecutable: isExecutable,
				file:         model_filesystem.NewSimpleCapturableFile(model_filesystem.EmbedFileContentsBuilder(fileContents)),
			},
		)
	default:
		panic("unexpected argument type")
	}
}

type targetContextExecGroups[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	targetContext *targetContext[TReference, TMetadata]
}

var _ eval.Mapping = (*targetContextExecGroups[object.GlobalReference, model_core.ReferenceMetadata])(nil)

// Repr writes the representation of the value.
func (targetContextExecGroups[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<ctx.exec_groups>")
	return nil
}

func (targetContextExecGroups[TReference, TMetadata]) Type() string {
	return "ctx.exec_groups"
}

func (targetContextExecGroups[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (rca *targetContextExecGroups[TReference, TMetadata]) Get(thread *eval.Thread, key eval.Value) (eval.Value, bool, error) {
	var execGroupName string
	if err := unpack.String.UnpackInto(thread, key, &execGroupName); err != nil {
		return nil, false, err
	}

	rc := rca.targetContext
	execGroups := rc.namedExecGroups.Message
	execGroupIndex, ok := sort.Find(
		execGroups.Len(),
		func(i int) int { return strings.Compare(execGroupName, execGroups.At(i).GetName()) },
	)
	if !ok {
		return nil, false, nil
	}
	return model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
		"toolchains": &toolchainContext[TReference, TMetadata]{
			targetContext:  rc,
			execGroupIndex: execGroupIndex,
		},
	}), true, nil
}

type toolchainContext[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	targetContext  *targetContext[TReference, TMetadata]
	execGroupIndex int
}

var _ eval.Mapping = (*toolchainContext[object.GlobalReference, model_core.ReferenceMetadata])(nil)

// Repr writes the representation of the value.
func (toolchainContext[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<toolchain context>")
	return nil
}

func (toolchainContext[TReference, TMetadata]) Type() string {
	return "ToolchainContext"
}

func (toolchainContext[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (tc *toolchainContext[TReference, TMetadata]) Get(thread *eval.Thread, v eval.Value) (eval.Value, bool, error) {
	rc := tc.targetContext
	currentFilePackage, err := model_starlark.CurrentFilePackage(thread)
	if err != nil {
		return nil, false, err
	}
	labelUnpackerInto := unpack.Stringer(model_starlark.NewLabelOrStringUnpackerInto[TReference, TMetadata](currentFilePackage))
	var toolchainType string
	if err := labelUnpackerInto.UnpackInto(thread, v, &toolchainType); err != nil {
		return nil, false, err
	}

	namedExecGroup := rc.namedExecGroups.Message.At(tc.execGroupIndex)
	execGroupDefinition := namedExecGroup.GetExecGroup()
	if !execGroupDefinition.IsSet() {
		return nil, false, errors.New("missing definition of exec group")
	}

	toolchains := execGroupDefinition.GetToolchains()
	toolchainIndex, ok := sort.Find(
		toolchains.Len(),
		func(i int) int { return strings.Compare(toolchainType, toolchains.At(i).GetToolchainType()) },
	)
	if !ok {
		// Exec group does not depend on the toolchain type.
		return nil, false, nil
	}

	execGroup := &rc.execGroups[tc.execGroupIndex]
	toolchainInfo := execGroup.toolchainInfos[toolchainIndex]
	if toolchainInfo == nil {
		toolchainIdentifier := execGroup.toolchainIdentifiers[toolchainIndex]
		if toolchainIdentifier == "" {
			// Toolchain was optional, and no matching
			// toolchain was found.
			toolchainInfo = eval.None
		} else {
			encodedToolchainInfo, err := getProviderFromConfiguredTarget(
				rc.environment,
				toolchainIdentifier,
				rc.configurationReference,
				toolchainInfoProviderIdentifier,
			)
			if err != nil {
				return nil, true, err
			}

			toolchainInfo, err = model_starlark.DecodeStructFields(
				thread,
				encodedToolchainInfo,
				model_starlark.NewProviderInstanceProperties[TReference, TMetadata](&toolchainInfoProviderIdentifier, false, nil, ""),
			)
			if err != nil {
				return nil, true, err
			}
		}
		execGroup.toolchainInfos[toolchainIndex] = toolchainInfo
	}
	return toolchainInfo, true, nil
}

type targetContextExecGroupState struct {
	platformPkixPublicKey []byte
	toolchainIdentifiers  []string
	toolchainInfos        []eval.Value
}

// argsAdd records all arguments provided to Args.add(), Args.add_all()
// and Args.add_joined().
type argsAdd[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	startWith         *string
	values            eval.Value
	expandDirectories bool
	mapEach           eval.Function
	formatEach        string
	omitIfEmpty       bool
	uniquify          bool
	setStyle          func(leaf *model_analysis_pb.Args_Leaf_Add_LeafBuilder)
}

// argsUseParamFile records all arguments provided to
// Args.use_param_file().
type argsUseParamFile struct {
	paramFileArg string
	useAlways    bool
}

// args records the state of an Args object created through
// ctx.actions.args().
type args[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	encoder         model_encoding.DeterministicBinaryEncoder
	adds            []argsAdd[TReference, TMetadata]
	paramFileFormat model_analysis_pb.Args_Leaf_UseParamFile_Format
	useParamFile    *argsUseParamFile
}

var _ eval.HasAttrs = (*args[object.LocalReference, model_core.ReferenceMetadata])(nil)

// Repr writes the representation of the value.
func (args[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<Args>")
	return nil
}

func (args[TReference, TMetadata]) Type() string {
	return "Args"
}

func (args[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (a *args[TReference, TMetadata]) Attr(thread *eval.Thread, name string) (eval.Value, error) {
	switch name {
	case "add":
		return eval.NewBuiltin("Args.add", a.doAdd), nil
	case "add_all":
		return eval.NewBuiltin("Args.add_all", a.doAddAll), nil
	case "add_joined":
		return eval.NewBuiltin("Args.add_joined", a.doAddJoined), nil
	case "set_param_file_format":
		return eval.NewBuiltin("Args.set_param_file_format", a.doSetParamFileFormat), nil
	case "use_param_file":
		return eval.NewBuiltin("Args.use_param_file", a.doUseParamFile), nil
	default:
		return nil, eval.NoSuchAttrError{Value: a, Name: name}
	}
}

var argsAttrNames = []string{
	"add",
	"add_all",
	"add_joined",
	"set_param_file_format",
	"use_param_file",
}

func (args[TReference, TMetadata]) AttrNames(*eval.Thread) ([]string, error) {
	return argsAttrNames, nil
}

func (a *args[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *model_starlark.ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_analysis_pb.Args_LeafBuilder, TMetadata], error) {
	args := &model_analysis_pb.Args_LeafBuilder{}
	if u := a.useParamFile; u != nil {
		args.SetUseParamFile((&model_analysis_pb.Args_Leaf_UseParamFileBuilder{}).
			SetFormat(a.paramFileFormat).
			SetParamFileArg(u.paramFileArg).
			SetUseAlways(u.useAlways).Build())
	}

	addsListBuilder := btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](options.ObjectChunkingParameters, (*model_analysis_pb.Args_Leaf_AddBuilder).HasParent),
		btree.NewObjectCreatingNodeMerger(
			a.encoder,
			options.ObjectReferenceFormat,
			btree.Capturing(options.Context, options.ObjectCapturer, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], _ model_core.Message[[]*model_analysis_pb.Args_Leaf_AddBuilder, object.LocalReference]) model_core.PatchedMessage[*model_analysis_pb.Args_Leaf_AddBuilder, TMetadata] {
				return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) *model_analysis_pb.Args_Leaf_AddBuilder {
					return (&model_analysis_pb.Args_Leaf_AddBuilder{}).
						SetParent((&model_analysis_pb.Args_Leaf_Add_ParentBuilder{}).
							SetReference(patcher.AddDecodableReference(createdObject).Build()).Build())
				})
			}),
		),
	)
	defer addsListBuilder.Discard()

	for _, add := range a.adds {
		node, err := model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (*model_analysis_pb.Args_Leaf_AddBuilder, error) {
			encodedValues, err := model_starlark.EncodeValue(thread, add.values, nil, nil, options)
			if err != nil {
				return nil, err
			}
			leaf := (&model_analysis_pb.Args_Leaf_Add_LeafBuilder{}).
				SetExpandDirectories(add.expandDirectories).
				SetFormatEach(add.formatEach).
				SetOmitIfEmpty(add.omitIfEmpty).
				SetUniquify(add.uniquify).
				SetValues(encodedValues.Merge(patcher))
			if add.startWith != nil {
				leaf.SetStartWith(*add.startWith)
			}
			if add.mapEach != nil {
				mapEach, err := model_starlark.EncodeFunction(thread, add.mapEach, path, options)
				if err != nil {
					return nil, err
				}
				leaf.SetMapEach(mapEach.Merge(patcher))
			}

			add.setStyle(leaf)
			return (&model_analysis_pb.Args_Leaf_AddBuilder{}).SetLeaf(leaf.Build()), nil
		})
		if err != nil {
			return model_core.PatchedMessage[*model_analysis_pb.Args_LeafBuilder, TMetadata]{}, err
		}
		if err := addsListBuilder.PushChild(node); err != nil {
			return model_core.PatchedMessage[*model_analysis_pb.Args_LeafBuilder, TMetadata]{}, err
		}
	}
	adds, err := addsListBuilder.FinalizeList()
	if err != nil {
		return model_core.PatchedMessage[*model_analysis_pb.Args_LeafBuilder, TMetadata]{}, err
	}
	for _, add := range adds.Message {
		args.AddAdds(add.Build())
	}
	return model_core.NewPatchedMessage(args, adds.Patcher), nil
}

func (a *args[TReference, TMetadata]) doAdd(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	var startWith *string
	var value eval.Value
	valueUnpackerInto := unpack.Or([]unpack.UnpackerInto[eval.Value]{
		unpack.Canonicalize(unpack.String),
		unpack.Canonicalize(unpack.Type[*model_starlark.File[TReference, TMetadata]]("File")),
		unpack.Canonicalize(unpack.Type[model_starlark.Label[TReference, TMetadata]]("Label")),
	})
	switch len(args.Positional) {
	case 1:
		if err := eval.UnpackArgs(
			thread, b.Name(), eval.Args{Positional: args.Positional},
			"value", unpack.Bind(&value, valueUnpackerInto),
		); err != nil {
			return nil, err
		}
	case 2:
		var argName string
		if err := eval.UnpackArgs(
			thread, b.Name(), eval.Args{Positional: args.Positional},
			"arg_name", unpack.Bind(&argName, unpack.String),
			"value", unpack.Bind(&value, valueUnpackerInto),
		); err != nil {
			return nil, err
		}
		startWith = &argName
	default:
		return nil, fmt.Errorf("%s: got %d positional arguments, want 1 or 2", b.Name(), len(args.Positional))
	}

	format := "%s"
	if err := eval.UnpackArgs(
		thread, b.Name(), eval.Args{Named: args.Named},
		"format?", unpack.Bind(&format, unpack.String),
	); err != nil {
		return nil, err
	}

	a.adds = append(a.adds, argsAdd[TReference, TMetadata]{
		startWith:  startWith,
		values:     eval.NewList([]eval.Value{value}),
		formatEach: format,
		setStyle: func(leaf *model_analysis_pb.Args_Leaf_Add_LeafBuilder) {
			leaf.SetSeparate((&model_analysis_pb.Args_Leaf_Add_Leaf_SeparateBuilder{}).Build())
		},
	})
	return a, nil
}

func (args[TReference, TMetadata]) doAddAllJoinedParseArgs(thread *eval.Thread, b *eval.Builtin, args eval.Args) (startWith *string, values eval.Value, err error) {
	valuesUnpackerInto := unpack.Or([]unpack.UnpackerInto[eval.Value]{
		unpack.Canonicalize(unpack.List(unpack.Any)),
		unpack.Canonicalize(unpack.Type[*model_starlark.Depset[TReference, TMetadata]]("depset")),
	})
	switch len(args.Positional) {
	case 1:
		if err := eval.UnpackArgs(
			thread, b.Name(), eval.Args{Positional: args.Positional},
			"values", unpack.Bind(&values, valuesUnpackerInto),
		); err != nil {
			return nil, nil, err
		}
	case 2:
		if err := eval.UnpackArgs(
			thread, b.Name(), eval.Args{Positional: args.Positional},
			"arg_name", unpack.Bind(&startWith, unpack.Pointer(unpack.String)),
			"values", unpack.Bind(&values, valuesUnpackerInto),
		); err != nil {
			return nil, nil, err
		}
	default:
		return nil, nil, fmt.Errorf("%s: got %d positional arguments, want 1 or 2", b.Name(), len(args.Positional))
	}
	return startWith, values, nil
}

func (a *args[TReference, TMetadata]) doAddAll(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	startWith, values, err := a.doAddAllJoinedParseArgs(thread, b, args)
	if err != nil {
		return nil, err
	}

	var mapEach eval.Function
	formatEach := "%s"
	var beforeEachStr *string
	omitIfEmpty := true
	uniquify := false
	expandDirectories := true
	var terminateWithStr *string
	allowClosure := false
	if err := eval.UnpackArgs(
		thread, b.Name(), eval.Args{Named: args.Named},
		"map_each?", unpack.Bind(&mapEach, unpack.Type[eval.Function]("function")),
		"format_each?", unpack.Bind(&formatEach, unpack.IfNotNone(unpack.String)),
		"before_each?", unpack.Bind(&beforeEachStr, unpack.IfNotNone(unpack.Pointer(unpack.String))),
		"omit_if_empty?", unpack.Bind(&omitIfEmpty, unpack.Bool),
		"uniquify?", unpack.Bind(&uniquify, unpack.Bool),
		"expand_directories?", unpack.Bind(&expandDirectories, unpack.Bool),
		"terminate_with?", unpack.Bind(&terminateWithStr, unpack.IfNotNone(unpack.Pointer(unpack.String))),
		"allow_closure?", unpack.Bind(&allowClosure, unpack.Bool),
	); err != nil {
		return nil, err
	}

	add := argsAdd[TReference, TMetadata]{
		startWith:         startWith,
		values:            values,
		expandDirectories: expandDirectories,
		mapEach:           mapEach,
		formatEach:        formatEach,
		omitIfEmpty:       omitIfEmpty,
		uniquify:          uniquify,
		setStyle: func(leaf *model_analysis_pb.Args_Leaf_Add_LeafBuilder) {
			separate := &model_analysis_pb.Args_Leaf_Add_Leaf_SeparateBuilder{}
			if beforeEachStr != nil {
				separate.SetBeforeEach(*beforeEachStr)
			}
			if terminateWithStr != nil {
				separate.SetTerminateWith(*terminateWithStr)
			}
			leaf.SetSeparate(separate.Build())
		},
	}
	a.adds = append(a.adds, add)
	return a, nil
}

func (a *args[TReference, TMetadata]) doAddJoined(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	startWith, values, err := a.doAddAllJoinedParseArgs(thread, b, args)
	if err != nil {
		return nil, err
	}

	var joinWith string
	var mapEach eval.Function
	formatEach := "%s"
	formatJoined := "%s"
	omitIfEmpty := true
	uniquify := false
	expandDirectories := true
	allowClosure := false
	if err := eval.UnpackArgs(
		thread, b.Name(), eval.Args{Named: args.Named},
		"join_with?", unpack.Bind(&joinWith, unpack.String),
		"map_each?", unpack.Bind(&mapEach, unpack.Type[eval.Function]("function")),
		"format_each?", unpack.Bind(&formatEach, unpack.IfNotNone(unpack.String)),
		"format_joined?", unpack.Bind(&formatJoined, unpack.IfNotNone(unpack.String)),
		"omit_if_empty?", unpack.Bind(&omitIfEmpty, unpack.Bool),
		"uniquify?", unpack.Bind(&uniquify, unpack.Bool),
		"expand_directories?", unpack.Bind(&expandDirectories, unpack.Bool),
		"allow_closure?", unpack.Bind(&allowClosure, unpack.Bool),
	); err != nil {
		return nil, err
	}

	add := argsAdd[TReference, TMetadata]{
		startWith:         startWith,
		values:            values,
		expandDirectories: expandDirectories,
		mapEach:           mapEach,
		formatEach:        formatEach,
		omitIfEmpty:       omitIfEmpty,
		uniquify:          uniquify,
		setStyle: func(leaf *model_analysis_pb.Args_Leaf_Add_LeafBuilder) {
			leaf.SetJoined((&model_analysis_pb.Args_Leaf_Add_Leaf_JoinedBuilder{}).SetJoinWith(joinWith).SetFormatJoined(formatJoined).Build())
		},
	}
	a.adds = append(a.adds, add)
	return a, nil
}

func (a *args[TReference, TMetadata]) doSetParamFileFormat(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	var format string
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"format", unpack.Bind(&format, unpack.String),
	); err != nil {
		return nil, err
	}
	switch format {
	case "multiline":
		a.paramFileFormat = model_analysis_pb.Args_Leaf_UseParamFile_MULTILINE
	case "shell":
		a.paramFileFormat = model_analysis_pb.Args_Leaf_UseParamFile_SHELL
	case "flag_per_line":
		a.paramFileFormat = model_analysis_pb.Args_Leaf_UseParamFile_FLAG_PER_LINE
	default:
		return nil, fmt.Errorf("unknown param file format %#v", format)
	}
	return a, nil
}

func (a *args[TReference, TMetadata]) doUseParamFile(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	if len(args.Positional) > 1 {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most 1", b.Name(), len(args.Positional))
	}
	var paramFileArg string
	useAlways := false
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"param_file_arg", unpack.Bind(&paramFileArg, unpack.String),
		"use_always?", unpack.Bind(&useAlways, unpack.Bool),
	); err != nil {
		return nil, err
	}
	a.useParamFile = &argsUseParamFile{
		paramFileArg: paramFileArg,
		useAlways:    useAlways,
	}
	return a, nil
}

type subruleContext[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	targetContext *targetContext[TReference, TMetadata]
}

var _ eval.HasAttrs = (*subruleContext[object.GlobalReference, model_core.ReferenceMetadata])(nil)

// Repr writes the representation of the value.
func (sc *subruleContext[TReference, TMetadata]) Repr(_ *eval.Thread, printer *eval.Printer) error {
	printer.WriteString(fmt.Sprintf("<subrule_ctx for %s>", sc.targetContext.targetLabel.String()))
	return nil
}

func (subruleContext[TReference, TMetadata]) Type() string {
	return "subrule_ctx"
}

func (subruleContext[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (sc *subruleContext[TReference, TMetadata]) Attr(thread *eval.Thread, name string) (eval.Value, error) {
	// TODO: Add subrule_ctx.toolchains.
	rc := sc.targetContext
	switch name {
	case "actions":
		return &targetContextActions[TReference, TMetadata]{
			targetContext: rc,
		}, nil
	case "label":
		return model_starlark.NewLabel[TReference, TMetadata](rc.targetLabel.AsResolved()), nil
	default:
		return nil, eval.NoSuchAttrError{Value: sc, Name: name}
	}
}

var subruleContextAttrNames = []string{
	"actions",
	"label",
}

func (subruleContext[TReference, TMetadata]) AttrNames(*eval.Thread) ([]string, error) {
	return subruleContextAttrNames, nil
}
