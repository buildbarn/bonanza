package analysis

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"
)

type getValueFromSelectGroupEnvironment[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	model_core.ExistingObjectCapturer[TReference, TMetadata]

	SelectValueGetter[TReference, TMetadata]
}

func getValueFromSelectGroup[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	e getValueFromSelectGroupEnvironment[TReference, TMetadata],
	configurationReference model_core.Message[model_core_pb.DecodableReferenceView, TReference],
	fromPackage label.CanonicalPackage,
	selectGroup model_core.Message[model_starlark_pb.Select_GroupView, TReference],
	permitNoMatch bool,
) (model_core.Message[model_starlark_pb.ValueView, TReference], error) {
	if conditions := selectGroup.Message.GetConditions(); !conditions.IsEmpty() {
		conditionIdentifiers := make([]string, 0, conditions.Len())
		for condition := range conditions.Values() {
			conditionIdentifiers = append(conditionIdentifiers, condition.GetConditionIdentifier())
		}
		patchedConfigurationReference := model_core.Patch(e, configurationReference)
		selectValue := e.GetSelectValue(
			model_core.NewPatchedMessage(
				(&model_analysis_pb.Select_KeyBuilder{}).
					SetConditionIdentifiers(conditionIdentifiers).
					SetConfigurationReference(patchedConfigurationReference.Message).
					SetFromPackage(fromPackage.String()),
				patchedConfigurationReference.Patcher,
			),
		)
		if !selectValue.IsSet() {
			return model_core.Message[model_starlark_pb.ValueView, TReference]{}, evaluation.ErrMissingDependency
		}
		if conditionIndices := selectValue.Message.GetConditionIndices(); len(conditionIndices) > 0 {
			firstIndex := conditionIndices[0]
			if firstIndex >= uint32(conditions.Len()) {
				return model_core.Message[model_starlark_pb.ValueView, TReference]{}, fmt.Errorf("condition index %d is out of bounds, as the select group only has %d conditions", firstIndex, conditions.Len())
			}
			firstConditionValue := model_core.Nested(selectGroup, conditions.At(int(firstIndex)).GetValue())

			// It is valid if multiple conditions match.
			// However, in that case the resulting values
			// must be identical.
			for _, additionalIndex := range conditionIndices[1:] {
				if additionalIndex >= uint32(conditions.Len()) {
					return model_core.Message[model_starlark_pb.ValueView, TReference]{}, fmt.Errorf("condition index %d is out of bounds, as the select group only has %d conditions", additionalIndex, conditions.Len())
				}
				if !model_core.ViewsEqual(firstConditionValue, model_core.Nested(selectGroup, conditions.At(int(additionalIndex)).GetValue())) {
					return model_core.Message[model_starlark_pb.ValueView, TReference]{}, fmt.Errorf("both conditions %#v and %#v match, but their resulting values differ", conditions.At(int(firstIndex)).GetConditionIdentifier(), conditions.At(int(additionalIndex)).GetConditionIdentifier())
				}
			}
			return firstConditionValue, nil
		}
	}

	switch selectGroup.Message.WhichNoMatch() {
	case model_starlark_pb.Select_Group_NoMatchValue_case:
		return model_core.Nested(selectGroup, selectGroup.Message.GetNoMatchValue()), nil
	case model_starlark_pb.Select_Group_NoMatchError_case:
		if permitNoMatch {
			return model_core.Message[model_starlark_pb.ValueView, TReference]{}, nil
		}
		return model_core.Message[model_starlark_pb.ValueView, TReference]{}, errors.New(selectGroup.Message.GetNoMatchError())
	case model_starlark_pb.Select_Group_NoMatch_not_set_case:
		if permitNoMatch {
			return model_core.Message[model_starlark_pb.ValueView, TReference]{}, nil
		}
		return model_core.Message[model_starlark_pb.ValueView, TReference]{}, errors.New("none of the conditions matched, and no default condition or no-match error is specified")
	default:
		return model_core.Message[model_starlark_pb.ValueView, TReference]{}, errors.New("select group does not contain a valid no-match behavior")
	}
}

func (c *baseComputer[TReference, TMetadata]) checkVisibility(ctx context.Context, e PackageGroupContainsValueGetter[TReference], valueReaders *model_starlark.ValueReaders[TReference], fromPackage label.CanonicalPackage, toLabel label.CanonicalLabel, toLabelVisibility model_core.Message[model_starlark_pb.PackageGroupView, TReference]) error {
	// Always permit access from within the same package.
	if fromPackage == toLabel.GetCanonicalPackage() {
		return nil
	}

	contains, err := c.packageGroupContains(ctx, e, valueReaders, toLabelVisibility, fromPackage)
	if err != nil {
		return err
	}
	if !contains {
		return fmt.Errorf("target %#v is not visible from package %#v", toLabel.String(), fromPackage.String())
	}
	return nil
}

// getRuleTargetVisibility returns the package group that controls
// which packages may reference a rule target.
func getRuleTargetVisibility[TReference any](ruleTargetLabel label.CanonicalLabel, ruleTarget model_core.Message[model_starlark_pb.RuleTargetView, TReference]) (model_core.Message[model_starlark_pb.PackageGroupView, TReference], bool, error) {
	inheritableAttrs := ruleTarget.Message.GetInheritableAttrs()
	if !inheritableAttrs.IsSet() {
		return model_core.Message[model_starlark_pb.PackageGroupView, TReference]{}, false, fmt.Errorf("rule target %#v has no inheritable attrs", ruleTargetLabel.String())
	}
	return model_core.Nested(ruleTarget, inheritableAttrs.GetVisibility()), true, nil
}

// getTargetVisibility returns the package group that controls which
// packages may reference a target. Aliases and label settings are not
// followed, meaning that the visibility of the target itself is
// returned. If the target is visible to all packages, false is
// returned.
func getTargetVisibility[TReference any](e TargetValueGetter[TReference], targetLabel label.CanonicalLabel, definition model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]) (model_core.Message[model_starlark_pb.PackageGroupView, TReference], bool, error) {
	switch definition.Message.WhichKind() {
	case model_starlark_pb.Target_Definition_Alias_case:
		return model_core.Nested(definition, definition.Message.GetAlias().GetVisibility()), true, nil
	case model_starlark_pb.Target_Definition_LabelSetting_case:
		return model_core.Nested(definition, definition.Message.GetLabelSetting().GetVisibility()), true, nil
	case model_starlark_pb.Target_Definition_PackageGroup_case:
		// Package groups don't have a visibility of their own.
		// Any target is allowed to reference them.
		return model_core.Message[model_starlark_pb.PackageGroupView, TReference]{}, false, nil
	case model_starlark_pb.Target_Definition_PredeclaredOutputFileTarget_case:
		// The visibility of predeclared output files is
		// controlled by the rule target that owns them.
		ownerTargetNameStr := definition.Message.GetPredeclaredOutputFileTarget().GetOwnerTargetName()
		ownerTargetName, err := label.NewTargetName(ownerTargetNameStr)
		if err != nil {
			return model_core.Message[model_starlark_pb.PackageGroupView, TReference]{}, false, fmt.Errorf("invalid owner target name %#v: %w", ownerTargetNameStr, err)
		}
		ownerLabel := targetLabel.GetCanonicalPackage().AppendTargetName(ownerTargetName)
		ownerTargetValue := e.GetTargetValue((&model_analysis_pb.Target_KeyBuilder{}).
			SetLabel(ownerLabel.String()))
		if !ownerTargetValue.IsSet() {
			return model_core.Message[model_starlark_pb.PackageGroupView, TReference]{}, false, evaluation.ErrMissingDependency
		}
		if !ownerTargetValue.Message.GetDefinition().IsSet() {
			return model_core.Message[model_starlark_pb.PackageGroupView, TReference]{}, false, fmt.Errorf("owner %#v does not exist", ownerLabel.String())
		}
		ownerRuleTarget := ownerTargetValue.Message.GetDefinition().GetRuleTarget()
		if !ownerRuleTarget.IsSet() {
			return model_core.Message[model_starlark_pb.PackageGroupView, TReference]{}, false, fmt.Errorf("owner %#v is not a rule target", ownerLabel.String())
		}
		return getRuleTargetVisibility(ownerLabel, model_core.Nested(ownerTargetValue, ownerRuleTarget))
	case model_starlark_pb.Target_Definition_RuleTarget_case:
		return getRuleTargetVisibility(targetLabel, model_core.Nested(definition, definition.Message.GetRuleTarget()))
	case model_starlark_pb.Target_Definition_SourceFileTarget_case:
		return model_core.Nested(definition, definition.Message.GetSourceFileTarget().GetVisibility()), true, nil
	case model_starlark_pb.Target_Definition_TestSuite_case:
		return model_core.Nested(definition, definition.Message.GetTestSuite().GetVisibility()), true, nil
	default:
		return model_core.Message[model_starlark_pb.PackageGroupView, TReference]{}, false, errors.New("invalid target type")
	}
}

func (c *baseComputer[TReference, TMetadata]) ComputeVisibleTargetValue(ctx context.Context, key model_core.Message[model_analysis_pb.VisibleTarget_KeyView, TReference], e VisibleTargetEnvironment[TReference, TMetadata]) (PatchedVisibleTargetValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)
	valueReaders, gotValueReaders := getStarlarkValueReaders(e)

	fromPackage, err := label.NewCanonicalPackage(key.Message.GetFromPackage())
	if err != nil {
		return PatchedVisibleTargetValue[TMetadata]{}, fmt.Errorf("invalid from package: %w", err)
	}
	toLabel, err := label.NewCanonicalLabel(key.Message.GetToLabel())
	if err != nil {
		return PatchedVisibleTargetValue[TMetadata]{}, fmt.Errorf("invalid to label: %w", err)
	}

	targetValue := e.GetTargetValue((&model_analysis_pb.Target_KeyBuilder{}).
		SetLabel(key.Message.GetToLabel()))
	if !targetValue.IsSet() || !gotAnalysisReaders || !gotValueReaders {
		return PatchedVisibleTargetValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	targetValueDefinition := targetValue.Message.GetDefinition()
	if !targetValueDefinition.IsSet() {
		return PatchedVisibleTargetValue[TMetadata]{}, fmt.Errorf("target %#v does not exist", key.Message.GetToLabel())
	}

	configurationReference := model_core.Nested(key, key.Message.GetConfigurationReference())

	definition := targetValue.Message.GetDefinition()
	switch definition.WhichKind() {
	case model_starlark_pb.Target_Definition_Alias_case:
		if err := c.checkVisibility(
			ctx,
			e,
			valueReaders,
			fromPackage,
			toLabel,
			model_core.Nested(targetValue, targetValue.Message.GetDefinition().GetAlias().GetVisibility()),
		); err != nil {
			return PatchedVisibleTargetValue[TMetadata]{}, err
		}

		// If the actual target is a select(), evaluate it.
		actualSelectGroup := targetValueDefinition.GetAlias().GetActual()
		if !actualSelectGroup.IsSet() {
			return PatchedVisibleTargetValue[TMetadata]{}, errors.New("alias has no actual target")
		}
		actualValue, err := getValueFromSelectGroup(
			e,
			configurationReference,
			toLabel.GetCanonicalPackage(),
			model_core.Nested(targetValue, actualSelectGroup),
			key.Message.GetPermitAliasNoMatch(),
		)
		if err != nil {
			return PatchedVisibleTargetValue[TMetadata]{}, err
		}
		if !actualValue.IsSet() {
			// None of the conditions match, and the caller
			// is fine with that.
			return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.VisibleTarget_ValueBuilder{}), nil
		}
		switch actualValue.Message.WhichKind() {
		case model_starlark_pb.Value_Label_case:
			actualLabelStr := actualValue.Message.GetLabel()
			actualLabel, err := label.NewResolvedLabel(actualLabelStr)
			if err != nil {
				return PatchedVisibleTargetValue[TMetadata]{}, fmt.Errorf("invalid label %#v: %w", actualLabelStr, err)
			}
			actualCanonicalLabel, err := actualLabel.AsCanonical()
			if err != nil {
				return PatchedVisibleTargetValue[TMetadata]{}, err
			}

			// The actual target may also be an alias.
			patchedConfigurationReference := model_core.Patch(e, configurationReference)
			actualVisibleTargetValue := e.GetVisibleTargetValue(
				model_core.NewPatchedMessage(
					(&model_analysis_pb.VisibleTarget_KeyBuilder{}).
						SetFromPackage(toLabel.GetCanonicalPackage().String()).
						SetToLabel(actualCanonicalLabel.String()).
						SetPermitAliasNoMatch(key.Message.GetPermitAliasNoMatch()).
						SetStopAtLabelSetting(key.Message.GetStopAtLabelSetting()).
						SetConfigurationReference(patchedConfigurationReference.Message),
					patchedConfigurationReference.Patcher,
				),
			)
			if !actualVisibleTargetValue.IsSet() {
				return PatchedVisibleTargetValue[TMetadata]{}, evaluation.ErrMissingDependency
			}
			return model_core.NewSimplePatchedMessage[TMetadata]((&model_analysis_pb.VisibleTarget_ValueBuilder{}).SetLabel(actualVisibleTargetValue.Message.GetLabel())), nil
		case model_starlark_pb.Value_None_case:
			// This implementation allows alias(actual = None).
			// This extension is necessary to support
			// configuration_field("coverage", "output_generator")
			// which may return None if --collect_code_coverage
			// is not enabled.
			return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.VisibleTarget_ValueBuilder{}), nil
		default:
			return PatchedVisibleTargetValue[TMetadata]{}, errors.New("actual target of alias is not a label")
		}
	case model_starlark_pb.Target_Definition_LabelSetting_case:
		// The label setting itself needs to be visible.
		if err := c.checkVisibility(
			ctx,
			e,
			valueReaders,
			fromPackage,
			toLabel,
			model_core.Nested(targetValue, targetValue.Message.GetDefinition().GetLabelSetting().GetVisibility()),
		); err != nil {
			return PatchedVisibleTargetValue[TMetadata]{}, err
		}

		if key.Message.GetStopAtLabelSetting() {
			// We are applying a transition and want to
			// resolve the label of a label_setting().
			return model_core.NewSimplePatchedMessage[TMetadata](
				(&model_analysis_pb.VisibleTarget_ValueBuilder{}).
					SetLabel(toLabel.String()),
			), nil
		}

		// Determine if there is an override in place for this
		// label setting.
		toLabelStr := toLabel.String()
		override, err := btree.Find(
			ctx,
			analysisReaders.BuildSettingOverride,
			getBuildSettingOverridesFromReference(model_core.Nested(key, key.Message.GetConfigurationReference())),
			func(entry model_core.Message[model_starlark_pb.BuildSettingOverrideListView, TReference]) (int, model_core_pb.DecodableReferenceView) {
				switch entry.Message.WhichLevel() {
				case model_core_btree_pb.Node_Leaf_case:
					return strings.Compare(toLabelStr, entry.Message.GetLeaf().GetLabel()), model_core_pb.DecodableReferenceView{}
				case model_core_btree_pb.Node_Parent_case:
					parent := entry.Message.GetParent()
					return strings.Compare(toLabelStr, parent.GetSummary().GetFirstLabel()), parent.GetReference()
				default:
					return 0, model_core_pb.DecodableReferenceView{}
				}
			},
		)
		if err != nil {
			return PatchedVisibleTargetValue[TMetadata]{}, err
		}

		var nextFromPackage string
		var nextToLabel string
		if override.IsSet() {
			// An override is in place. Use the label value
			// associated with the override. Disable
			// visibility checking, as the user is free to
			// specify a target that is not visible from the
			// label setting's perspective.
			leaf := override.Message.GetLeaf()
			if !leaf.IsSet() {
				return PatchedVisibleTargetValue[TMetadata]{}, errors.New("build setting override is not a valid leaf")
			}
			value := leaf.GetValue()
			if listValue := value.GetList(); listValue.IsSet() {
				elements := listValue.GetElements()
				if elements.Len() != 1 {
					return PatchedVisibleTargetValue[TMetadata]{}, errors.New("build setting override value is not a single element list")
				}
				listLeaf := elements.At(0).GetLeaf()
				if !listLeaf.IsSet() {
					return PatchedVisibleTargetValue[TMetadata]{}, errors.New("build setting override value is not a list")
				}
				value = elements.At(0).GetLeaf()
			}
			switch value.WhichKind() {
			case model_starlark_pb.Value_Label_case:
				overrideLabelStr := value.GetLabel()
				overrideLabel, err := label.NewResolvedLabel(overrideLabelStr)
				if err != nil {
					return PatchedVisibleTargetValue[TMetadata]{}, fmt.Errorf("invalid build setting override label value %#v: %w", overrideLabelStr, err)
				}
				canonicalOverrideLabel, err := overrideLabel.AsCanonical()
				if err != nil {
					return PatchedVisibleTargetValue[TMetadata]{}, err
				}
				nextFromPackage = canonicalOverrideLabel.GetCanonicalPackage().String()
				nextToLabel = overrideLabel.String()
			case model_starlark_pb.Value_None_case:
				return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.VisibleTarget_ValueBuilder{}), nil
			default:
				return PatchedVisibleTargetValue[TMetadata]{}, errors.New("build setting override value is not a label")
			}
		} else {
			// Use the default target associated with the
			// label setting. Validate that the default
			// target is visible from the label setting.
			nextFromPackage = toLabel.GetCanonicalPackage().String()
			nextToLabel = definition.GetLabelSetting().GetBuildSettingDefault()
			if nextToLabel == "" {
				// Label setting defaults to None.
				return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.VisibleTarget_ValueBuilder{}), nil
			}
		}

		patchedConfigurationReference := model_core.Patch(e, configurationReference)
		actualVisibleTargetValue := e.GetVisibleTargetValue(
			model_core.NewPatchedMessage(
				(&model_analysis_pb.VisibleTarget_KeyBuilder{}).
					SetFromPackage(nextFromPackage).
					SetToLabel(nextToLabel).
					SetPermitAliasNoMatch(key.Message.GetPermitAliasNoMatch()).
					SetConfigurationReference(patchedConfigurationReference.Message),
				patchedConfigurationReference.Patcher,
			),
		)
		if !actualVisibleTargetValue.IsSet() {
			return PatchedVisibleTargetValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		return model_core.NewSimplePatchedMessage[TMetadata]((&model_analysis_pb.VisibleTarget_ValueBuilder{}).SetLabel(actualVisibleTargetValue.Message.GetLabel())), nil
	default:
		// Found the definitive target.
		visibility, restricted, err := getTargetVisibility(e, toLabel, model_core.Nested(targetValue, targetValue.Message.GetDefinition()))
		if err != nil {
			return PatchedVisibleTargetValue[TMetadata]{}, err
		}
		if restricted {
			if err := c.checkVisibility(ctx, e, valueReaders, fromPackage, toLabel, visibility); err != nil {
				return PatchedVisibleTargetValue[TMetadata]{}, err
			}
		}
		return model_core.NewSimplePatchedMessage[TMetadata](
			(&model_analysis_pb.VisibleTarget_ValueBuilder{}).
				SetLabel(toLabel.String()),
		), nil
	}
}
