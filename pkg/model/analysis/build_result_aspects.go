package analysis

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
)

// getTopLevelAspects computes the aspects that need to be applied to
// the targets that are built, as provided through --aspects and
// --aspects_parameters. Each aspect is preceded by the aspects that it
// requires.
func (c *baseComputer[TReference, TMetadata]) getTopLevelAspects(
	ctx context.Context,
	e BuildResultEnvironment[TReference, TMetadata],
	thread *eval.Thread,
	analysisEncoders *Encoders[TReference],
	starlarkValueEncoders *StarlarkValueEncoders[TReference],
	rootRepo label.CanonicalRepo,
	key model_analysis_pb.BuildResult_KeyView,
) (model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata], error) {
	if key.GetAspects().Len() == 0 {
		if !key.GetAspectParameters().IsEmpty() {
			return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, errors.New("aspect parameters were provided, while no aspects were provided")
		}
		return model_core.NewSimplePatchedMessage[TMetadata](protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]]{}), nil
	}

	// Resolve the identifiers of the aspects. Labels of .bzl files
	// are resolved from the perspective of the root module.
	missingDependencies := false
	aspectIdentifiers := make([]string, 0, key.GetAspects().Len())
	for aspect := range key.GetAspects().Values() {
		separator := strings.LastIndexByte(aspect, '%')
		if separator < 0 {
			return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, fmt.Errorf("invalid aspect %#v: expected <bzl-file-label>%%<aspect_name>", aspect)
		}
		apparentLabel, err := label.NewApparentLabel(aspect[:separator])
		if err != nil {
			return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, fmt.Errorf("invalid label of aspect %#v: %w", aspect, err)
		}
		aspectName, err := label.NewStarlarkIdentifier(aspect[separator+1:])
		if err != nil {
			return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, fmt.Errorf("invalid name of aspect %#v: %w", aspect, err)
		}
		canonicalLabel, err := label.Canonicalize(newLabelResolver(e), rootRepo, apparentLabel)
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				missingDependencies = true
				continue
			}
			return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, fmt.Errorf("failed to resolve label of aspect %#v: %w", aspect, err)
		}
		aspectIdentifiers = append(aspectIdentifiers, canonicalLabel.AppendStarlarkIdentifier(aspectName).String())
	}
	if missingDependencies {
		return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Expand the list of aspects, so that each aspect is preceded
	// by the aspects that it requires.
	labelAttrAspects := e.GetLabelAttrAspectsValue((&model_analysis_pb.LabelAttrAspects_KeyBuilder{}).
		SetAspectIdentifiers(protorecord.BuildRepeatedString(aspectIdentifiers...)))
	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, err
	}
	if !labelAttrAspects.IsSet() {
		return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Compute the parameters of the aspects. Parameters apply to all
	// aspects that have a public attr with the same name.
	parameterValues := make(map[string]string, key.GetAspectParameters().Len())
	for parameter := range key.GetAspectParameters().Values() {
		if _, ok := parameterValues[parameter.GetName()]; ok {
			return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, fmt.Errorf("aspect parameter %#v is provided multiple times", parameter.GetName())
		}
		parameterValues[parameter.GetName()] = parameter.GetValue()
	}
	usedParameters := make(map[string]struct{}, len(parameterValues))
	valueEncodingOptions := valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil)
	aspectParameters := make([]*model_core.Decodable[model_core.CreatedObject[TMetadata]], 0, labelAttrAspects.Message.GetAspects().Len())
	for aspect := range labelAttrAspects.Message.GetAspects().Values() {
		parameters, err := encodeAspectParameters(
			thread,
			c.referenceFormat,
			analysisEncoders.Encoder,
			valueEncodingOptions,
			model_core.Nested(labelAttrAspects, aspect),
			func(publicAttr model_starlark_pb.NamedAttrView) (eval.Value, error) {
				value, ok := parameterValues[publicAttr.GetName()]
				if !ok {
					return nil, nil
				}
				usedParameters[publicAttr.GetName()] = struct{}{}
				return parseAspectParameterValue(publicAttr, value)
			},
		)
		if err != nil {
			return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, err
		}
		aspectParameters = append(aspectParameters, parameters)
	}
	for parameter := range key.GetAspectParameters().Values() {
		if _, ok := usedParameters[parameter.GetName()]; !ok {
			return model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], TMetadata]{}, fmt.Errorf("aspect parameter %#v does not correspond to a public attr of any of the aspects", parameter.GetName())
		}
	}

	return model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) (protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]], error) {
		aspects := make([]protorecord.Built[model_starlark_pb.AppliedAspectView], 0, labelAttrAspects.Message.GetAspects().Len())
		for i, aspect := range labelAttrAspects.Message.GetAspects().All() {
			appliedAspect := (&model_starlark_pb.AppliedAspectBuilder{}).SetIdentifier(aspect.GetIdentifier())
			if parameters := aspectParameters[i]; parameters != nil {
				reference, err := patcher.CaptureAndAddDecodableReference(ctx, *parameters, e)
				if err != nil {
					return protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView]]{}, err
				}
				appliedAspect.SetParameters(reference.Build())
			}
			aspects = append(aspects, appliedAspect.Build())
		}
		return protorecord.BuildRepeatedMessage(aspects...), nil
	})
}
