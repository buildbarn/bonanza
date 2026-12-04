package analysis

import (
	"context"
	"fmt"
	"iter"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

var toolchainTypeInfoProviderIdentifier = util.Must(label.NewCanonicalStarlarkIdentifier("@@builtins_core+//:exports.bzl%ToolchainTypeInfo"))

// constraint is implemented by both regular messages and views of
// Constraint messages.
type constraint interface {
	GetSetting() string
	GetValue() string
}

func constraintsAreCompatible[TActual, TExpected constraint](actualConstraints iter.Seq[TActual], expectedConstraints iter.Seq[TExpected]) bool {
	nextActual, stopActual := iter.Pull(actualConstraints)
	defer stopActual()
	nextExpected, stopExpected := iter.Pull(expectedConstraints)
	defer stopExpected()

	actual, hasActual := nextActual()
	expected, hasExpected := nextExpected()
	for hasActual && hasExpected {
		if cmp := strings.Compare(actual.GetSetting(), expected.GetSetting()); cmp < 0 {
			// Object has an additional constraint that we
			// don't care about. Ignore it.
			actual, hasActual = nextActual()
		} else if cmp > 0 {
			if expected.GetValue() != "" {
				// Object lacks a constraint that we
				// care about.
				return false
			}
			// Object lacks a constraint for which it is
			// required that its value is equal to the
			// default value. This is acceptable.
			expected, hasExpected = nextExpected()
		} else {
			if expected.GetValue() != actual.GetValue() {
				// Object has a constraint whose value
				// differs from what is expected.
				return false
			}
			actual, hasActual = nextActual()
			expected, hasExpected = nextExpected()
		}
	}
	for ; hasExpected; expected, hasExpected = nextExpected() {
		if expected.GetValue() != "" {
			// Object lacks a constraint whose value has to
			// differ from the constraint's default value.
			return false
		}
	}
	return true
}

// getToolchainTypeNoMatchError returns the custom error message that
// was provided to the no_match_error attribute of toolchain_type(), in
// a form that can be appended to an error message. If no custom error
// message was provided, an empty string is returned.
//
// This function should only be called when toolchain resolution
// fails, so that the toolchain_type() target doesn't need to be
// configured in the common case.
func getToolchainTypeNoMatchError[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](ctx context.Context, e ResolvedToolchainsEnvironment[TReference, TMetadata], toolchainType string) (string, error) {
	valueReaders, gotValueReaders := getStarlarkValueReaders(e)
	fileReader, gotFileReader := getFileReader(e)
	if !gotValueReaders || !gotFileReader {
		return "", evaluation.ErrMissingDependency
	}

	// Similar to toolchain(), toolchain_type() is configured
	// without a configuration.
	toolchainTypeInfoProvider, err := getProviderFromConfiguredTarget(
		e,
		toolchainType,
		model_core.Message[model_core_pb.DecodableReferenceView, TReference]{},
		toolchainTypeInfoProviderIdentifier,
	)
	if err != nil {
		return "", fmt.Errorf("toolchain type %#v: %w", toolchainType, err)
	}
	noMatchErrorValue, err := model_starlark.GetStructFieldValue(ctx, valueReaders.ListView, toolchainTypeInfoProvider, "no_match_error")
	if err != nil {
		return "", fmt.Errorf("failed to obtain no_match_error field of ToolchainTypeInfo provider of toolchain type %#v: %w", toolchainType, err)
	}
	noMatchError, ok, err := getStringValue(ctx, fileReader, noMatchErrorValue)
	if err != nil {
		return "", fmt.Errorf("no_match_error field of ToolchainTypeInfo provider of toolchain type %#v: %w", toolchainType, err)
	}
	if !ok {
		return "", fmt.Errorf("no_match_error field of ToolchainTypeInfo provider of toolchain type %#v is not a string", toolchainType)
	}
	if noMatchError == "" {
		return "", nil
	}
	return ": " + noMatchError, nil
}

func (baseComputer[TReference, TMetadata]) ComputeResolvedToolchainsValue(ctx context.Context, key model_core.Message[model_analysis_pb.ResolvedToolchains_KeyView, TReference], e ResolvedToolchainsEnvironment[TReference, TMetadata]) (PatchedResolvedToolchainsValue[TMetadata], error) {
	// Obtain all compatible execution platforms and toolchains.
	missingDependencies := false
	platformKey := &model_analysis_pb.CompatibleExecutionPlatforms_KeyBuilder{}
	for constraint := range key.Message.GetExecCompatibleWith().Values() {
		platformKey.AddConstraints(protorecord.NewEmbedded(constraint, noReferences))
	}
	compatibleExecutionPlatforms := e.GetCompatibleExecutionPlatformsValue(platformKey)
	if !compatibleExecutionPlatforms.IsSet() {
		missingDependencies = true
	}
	toolchains := key.Message.GetToolchains()
	compatibleToolchainsByType := make([]protorecord.Repeated[model_analysis_pb.RegisteredToolchainView], 0, toolchains.Len())
	visibleToolchainTypes := make([]string, 0, toolchains.Len())
	for toolchain := range toolchains.Values() {
		toolchainTypeLabel, err := label.NewCanonicalLabel(toolchain.GetToolchainType())
		if err != nil {
			return PatchedResolvedToolchainsValue[TMetadata]{}, fmt.Errorf("invalid toolchain %#v label: %w", toolchain, err)
		}
		visibleToolchainType := e.GetVisibleTargetValue(
			model_core.NewSimplePatchedMessage[TMetadata](
				(&model_analysis_pb.VisibleTarget_KeyBuilder{}).
					SetFromPackage(toolchainTypeLabel.GetCanonicalPackage().String()).
					SetToLabel(toolchainTypeLabel.String()),
			),
		)
		if !visibleToolchainType.IsSet() {
			missingDependencies = true
			continue
		}

		configurationReference := model_core.Patch(e, model_core.Nested(key, key.Message.GetConfigurationReference()))
		compatibleToolchainsForTypeValue := e.GetCompatibleToolchainsForTypeValue(
			model_core.NewPatchedMessage(
				(&model_analysis_pb.CompatibleToolchainsForType_KeyBuilder{}).
					SetToolchainType(visibleToolchainType.Message.GetLabel()).
					SetConfigurationReference(configurationReference.Message),
				configurationReference.Patcher,
			),
		)
		if !compatibleToolchainsForTypeValue.IsSet() {
			missingDependencies = true
			continue
		}

		compatibleToolchainsForType := compatibleToolchainsForTypeValue.Message.GetToolchains()
		if compatibleToolchainsForType.IsEmpty() && toolchain.GetMandatory() {
			noMatchError, err := getToolchainTypeNoMatchError(ctx, e, visibleToolchainType.Message.GetLabel())
			if err != nil {
				return PatchedResolvedToolchainsValue[TMetadata]{}, err
			}
			return PatchedResolvedToolchainsValue[TMetadata]{}, fmt.Errorf("dependency on toolchain type %#v is mandatory, but no toolchains exist that are compatible with the target%s", toolchain.GetToolchainType(), noMatchError)
		}
		compatibleToolchainsByType = append(compatibleToolchainsByType, compatibleToolchainsForType)
		visibleToolchainTypes = append(visibleToolchainTypes, visibleToolchainType.Message.GetLabel())
	}
	if missingDependencies {
		return PatchedResolvedToolchainsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Pick the first execution platform having at least one
	// matching toolchain for all mandatory toolchain types.
	executionPlatforms := compatibleExecutionPlatforms.Message.GetExecutionPlatforms()
	toolchainTypeHasAtLeastOneMatchingExecutionPlatform := make([]bool, len(compatibleToolchainsByType))
CheckExecutionPlatform:
	for executionPlatform := range executionPlatforms.Values() {
		resolvedToolchains := make([]model_analysis_pb.RegisteredToolchainView, 0, len(compatibleToolchainsByType))
	CheckToolchainType:
		for i, toolchainsForType := range compatibleToolchainsByType {
			for toolchain := range toolchainsForType.Values() {
				compatibleWith := toolchain.GetCompatibleWith()
				if !compatibleWith.IsSet() {
					// TODO: Add support for this.
					return PatchedResolvedToolchainsValue[TMetadata]{}, fmt.Errorf("toolchain %#v uses use_target_platform_constraints, which is not yet supported", toolchain.GetToolchain())
				}
				if constraintsAreCompatible(executionPlatform.GetConstraints().Values(), compatibleWith.GetExec().Values()) {
					toolchainTypeHasAtLeastOneMatchingExecutionPlatform[i] = true
					resolvedToolchains = append(resolvedToolchains, toolchain)
					continue CheckToolchainType
				}
			}

			// Did not find any compatible toolchain.
			if toolchains.At(i).GetMandatory() {
				continue CheckExecutionPlatform
			}
			toolchainTypeHasAtLeastOneMatchingExecutionPlatform[i] = true
			resolvedToolchains = append(resolvedToolchains, model_analysis_pb.RegisteredToolchainView{})
		}

		// Found an execution platform for which all mandatory
		// toolchain types have a compatible toolchain.
		//
		// The label stored in DeclaredToolchainInfo.toolchain
		// does not have aliases expanded, as that would in many
		// cases cause all toolchains to be downloaded,
		// regardless of their use. This means that alias
		// expansion needs to happen here.
		toolchainIdentifiers := make([]string, 0, len(resolvedToolchains))
		missingDependencies := false
		for _, resolvedToolchain := range resolvedToolchains {
			if !resolvedToolchain.IsSet() {
				// Optional toolchain that is missing.
				toolchainIdentifiers = append(toolchainIdentifiers, "")
			} else {
				resolvedToolchainLabel, err := label.NewCanonicalLabel(resolvedToolchain.GetToolchain())
				if err != nil {
					return PatchedResolvedToolchainsValue[TMetadata]{}, fmt.Errorf("invalid toolchain label %#v: %w", resolvedToolchain.GetToolchain(), err)
				}
				visibleTarget := e.GetVisibleTargetValue(
					model_core.NewSimplePatchedMessage[TMetadata](
						// Don't specify a configuration, as
						// the toolchain() itself is also
						// evaluated without one.
						(&model_analysis_pb.VisibleTarget_KeyBuilder{}).
							SetFromPackage(resolvedToolchainLabel.GetCanonicalPackage().String()).
							SetToLabel(resolvedToolchainLabel.String()),
					),
				)
				if !visibleTarget.IsSet() {
					missingDependencies = true
					continue
				}
				if !missingDependencies {
					toolchainIdentifiers = append(toolchainIdentifiers, visibleTarget.Message.GetLabel())
				}
			}
		}
		if missingDependencies {
			return PatchedResolvedToolchainsValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		return model_core.NewSimplePatchedMessage[TMetadata]((&model_analysis_pb.ResolvedToolchains_ValueBuilder{}).
			SetToolchainIdentifiers(toolchainIdentifiers).
			SetPlatformLabel(executionPlatform.GetLabel()).
			SetPlatformPkixPublicKey(executionPlatform.GetExecPkixPublicKey())), nil
	}

	for i, hasMatching := range toolchainTypeHasAtLeastOneMatchingExecutionPlatform {
		if !hasMatching {
			noMatchError, err := getToolchainTypeNoMatchError(ctx, e, visibleToolchainTypes[i])
			if err != nil {
				return PatchedResolvedToolchainsValue[TMetadata]{}, err
			}
			return PatchedResolvedToolchainsValue[TMetadata]{}, fmt.Errorf("dependency on toolchain type %#v is mandatory, but none of the %d toolchains that are compatible with the target are also compatible with any of the %d execution platforms%s", toolchains.At(i).GetToolchainType(), compatibleToolchainsByType[i].Len(), executionPlatforms.Len(), noMatchError)
		}
	}
	return PatchedResolvedToolchainsValue[TMetadata]{}, fmt.Errorf("even though all mandatory toolchain types have at least one toolchain that is compatible with one of the %d execution platforms, no single execution platform exists for which all mandatory toolchain types have at least one compatible toolchain", executionPlatforms.Len())
}

// ResolvedToolchainsEnvironmentForTesting is used to generate mocks for
// testing ComputeResolvedToolchainsValue().
type ResolvedToolchainsEnvironmentForTesting ResolvedToolchainsEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
