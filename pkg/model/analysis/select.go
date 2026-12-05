package analysis

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

var configSettingInfoProviderIdentifier = util.Must(label.NewCanonicalStarlarkIdentifier("@@builtins_core+//:exports.bzl%ConfigSettingInfo"))

func (c *baseComputer[TReference, TMetadata]) ComputeSelectValue(ctx context.Context, key model_core.Message[model_analysis_pb.Select_KeyView, TReference], e SelectEnvironment[TReference, TMetadata]) (PatchedSelectValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)
	valueReaders, gotValueReaders := getStarlarkValueReaders(e)

	fromPackage, err := label.NewCanonicalPackage(key.Message.GetFromPackage())
	if err != nil {
		return PatchedSelectValue[TMetadata]{}, fmt.Errorf("invalid package: %w", err)
	}
	labelResolver := newLabelResolver(e)
	fileReader, gotFileReader := getFileReader(e)
	configurationReference := model_core.Nested(key, key.Message.GetConfigurationReference())
	missingDependencies := false
	var platformConstraints []*model_analysis_pb.ConstraintBuilder
	var matchingIndices []uint32
	if !gotAnalysisReaders || !gotValueReaders || !gotFileReader {
		return PatchedSelectValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
CheckConditions:
	for i, conditionIdentifier := range key.Message.GetConditionIdentifiers().All() {
		configSettingInfo, configSettingLabelStr, err := getProviderFromVisibleConfiguredTarget(
			e,
			fromPackage.String(),
			conditionIdentifier,
			configurationReference,
			configSettingInfoProviderIdentifier,
		)
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				missingDependencies = true
				continue
			}
			return PatchedSelectValue[TMetadata]{}, fmt.Errorf("failed to obtain ConfigSettingInfo provider of target %#v: %w", conditionIdentifier, err)
		}

		// Check target platform constraints.
		configSettingConstraintsField, err := model_starlark.GetStructFieldValue(ctx, valueReaders.ListView, configSettingInfo, "constraints")
		if err != nil {
			return PatchedSelectValue[TMetadata]{}, fmt.Errorf("failed to obtain \"constraints\" field of ConfigSettingInfo provider of config setting %#v: %w", conditionIdentifier, err)
		}
		configSettingConstraints, err := extractFromPlatformInfoConstraints(ctx, valueReaders, configSettingConstraintsField)
		if err != nil {
			return PatchedSelectValue[TMetadata]{}, fmt.Errorf("failed to extract constraints from ConfigSettingInfo provider of config setting %#v: %w", conditionIdentifier, err)
		}
		if len(configSettingConstraints) > 0 {
			if platformConstraints == nil {
				platformInfo, err := getTargetPlatformInfoProvider(e, configurationReference)
				if err != nil {
					if errors.Is(err, evaluation.ErrMissingDependency) {
						missingDependencies = true
						continue
					}
					return PatchedSelectValue[TMetadata]{}, fmt.Errorf("failed to obtain PlatformInfo provider of target platform: %w", err)
				}

				platformConstraintsField, err := model_starlark.GetStructFieldValue(ctx, valueReaders.ListView, platformInfo, "constraints")
				if err != nil {
					return PatchedSelectValue[TMetadata]{}, fmt.Errorf("failed to obtain constraints field of PlatformInfo provider of target platform: %w", err)
				}
				platformConstraints, err = extractFromPlatformInfoConstraints(ctx, valueReaders, platformConstraintsField)
				if err != nil {
					return PatchedSelectValue[TMetadata]{}, fmt.Errorf("failed to extract constraints from ConfigSettingInfo provider of target platform: %w", err)
				}
			}
			if !constraintsAreCompatible(slices.Values(platformConstraints), slices.Values(configSettingConstraints)) {
				// Condition contains constraints that
				// are incompatible with the target
				// platform. Skip this condition.
				continue CheckConditions
			}
		}

		// Check flag values.
		flagValuesField, err := model_starlark.GetStructFieldValue(ctx, valueReaders.ListView, configSettingInfo, "flag_values")
		if err != nil {
			return PatchedSelectValue[TMetadata]{}, fmt.Errorf("failed to obtain \"flag_values\" field of ConfigSettingInfo provider of config setting %#v: %w", conditionIdentifier, err)
		}
		flagValuesDict := flagValuesField.Message.GetDict()
		if !flagValuesDict.IsSet() {
			return PatchedSelectValue[TMetadata]{}, fmt.Errorf("\"flag_values\" field of ConfigSettingInfo provider of config setting %#v is not a dict", conditionIdentifier)
		}
		configSettingLabel, err := label.NewCanonicalLabel(configSettingLabelStr)
		if err != nil {
			return PatchedSelectValue[TMetadata]{}, fmt.Errorf("invalid condition identifier %#v: %w", configSettingLabelStr, err)
		}
		var errIter error
		for key, value := range model_starlark.AllDictLeafEntries(
			ctx,
			valueReaders.DictView,
			model_core.Nested(flagValuesField, flagValuesField.Message.GetDict()),
			&errIter,
		) {
			if key.Message.WhichKind() != model_starlark_pb.Value_Label_case {
				return PatchedSelectValue[TMetadata]{}, fmt.Errorf("\"flag_values\" field of ConfigSettingInfo provider of config setting %#v contains a key that is not a label", conditionIdentifier)
			}
			buildSettingLabelStr := key.Message.GetLabel()
			expectedValue, ok, err := getStringValue(ctx, fileReader, value)
			if err != nil {
				return PatchedSelectValue[TMetadata]{}, fmt.Errorf("key %#v of \"flag_values\" field of ConfigSettingInfo provider of config setting %#v: %w", buildSettingLabelStr, conditionIdentifier, err)
			}
			if !ok {
				return PatchedSelectValue[TMetadata]{}, fmt.Errorf("key %#v of \"flag_values\" field of ConfigSettingInfo provider of config setting %#v is not a string", buildSettingLabelStr, conditionIdentifier)
			}

			actualValue, err := c.getBuildSettingValue(
				ctx,
				e,
				analysisReaders,
				valueReaders,
				configSettingLabel.GetCanonicalPackage(),
				buildSettingLabelStr,
				configurationReference,
			)
			if err != nil {
				if errors.Is(err, evaluation.ErrMissingDependency) {
					missingDependencies = true
					continue
				}
				return PatchedSelectValue[TMetadata]{}, err
			}

			comparer := buildSettingValueComparer[TReference]{
				context:       ctx,
				listReader:    valueReaders.ListView,
				fileReader:    fileReader,
				labelResolver: labelResolver,
				expectedValue: expectedValue,
				fromPackage:   fromPackage,
			}
			equal, err := comparer.compareBuildSettingValue(actualValue)
			if err != nil {
				return PatchedSelectValue[TMetadata]{}, fmt.Errorf("failed to compare key %#v of \"flag_values\" field of ConfigSettingInfo provider of config setting %#v: %w", buildSettingLabelStr, conditionIdentifier, err)
			}
			if !equal {
				continue CheckConditions
			}
		}
		if errIter != nil {
			return PatchedSelectValue[TMetadata]{}, fmt.Errorf("failed to iterate \"flag_values\" field of ConfigSettingInfo provider of config setting %#v: %w", conditionIdentifier, errIter)
		}

		// TODO: Check specializations!
		matchingIndices = append(matchingIndices, uint32(i))
	}
	if missingDependencies {
		return PatchedSelectValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	return model_core.NewSimplePatchedMessage[TMetadata](
		(&model_analysis_pb.Select_ValueBuilder{}).
			SetConditionIndices(protorecord.BuildRepeatedInt[uint32](matchingIndices...)),
	), nil
}

type buildSettingValueComparer[TReference object.BasicReference] struct {
	context       context.Context
	listReader    model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.ValueListView]]
	fileReader    *model_filesystem.FileReader[TReference]
	labelResolver label.Resolver
	expectedValue string
	fromPackage   label.CanonicalPackage
}

func (vc *buildSettingValueComparer[TReference]) compareBuildSettingValue(actualValue model_core.Message[model_starlark_pb.ValueView, TReference]) (bool, error) {
	switch actualValue.Message.WhichKind() {
	case model_starlark_pb.Value_Bool_case:
		expectedBooleanValue, err := model_starlark.ParseBoolBuildSettingString(vc.expectedValue)
		if err != nil {
			return false, err
		}
		return expectedBooleanValue == actualValue.Message.GetBool(), nil
	case model_starlark_pb.Value_Label_case:
		// Parse label to obtain a canonical representation.
		apparentLabel, err := vc.fromPackage.AppendLabel(vc.expectedValue)
		if err != nil {
			return false, fmt.Errorf("invalid label %#v: %w", vc.expectedValue, err)
		}
		resolvedLabel, err := label.Resolve(vc.labelResolver, vc.fromPackage.GetCanonicalRepo(), apparentLabel)
		if err != nil {
			return false, fmt.Errorf("failed to resolve label %#v: %w", vc.expectedValue, err)
		}
		return resolvedLabel.String() == actualValue.Message.GetLabel(), nil
	case model_starlark_pb.Value_List_case:
		var errIter error
		for element := range model_starlark.AllListLeafElementsSkippingDuplicateParents(
			vc.context,
			vc.listReader,
			model_core.Nested(actualValue, actualValue.Message.GetList().GetElements()),
			/* listsSeen = */ map[model_core.Decodable[object.LocalReference]]struct{}{},
			&errIter,
		) {
			equal, err := vc.compareBuildSettingValue(element)
			if err != nil {
				return false, err
			}
			if equal {
				return true, nil
			}
		}
		if errIter != nil {
			return false, errIter
		}
		return false, nil
	case model_starlark_pb.Value_Str_case:
		actualString, _, err := getStringValue(vc.context, vc.fileReader, actualValue)
		if err != nil {
			return false, err
		}
		return vc.expectedValue == actualString, nil
	default:
		return false, errors.New("build setting value is of an unknown type")
	}
}
