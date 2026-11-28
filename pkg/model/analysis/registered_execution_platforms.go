package analysis

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"

	"bonanza.build/pkg/dotbazel"
	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

var platformRuleIdentifier = util.Must(label.NewCanonicalStarlarkIdentifier("@@builtins_core+//:exports.bzl%platform"))

var platformInfoProviderIdentifier = util.Must(label.NewCanonicalStarlarkIdentifier("@@builtins_core+//:exports.bzl%PlatformInfo"))

type registeredExecutionPlatformExtractingModuleDotBazelHandler[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	computer              *baseComputer[TReference, TMetadata]
	context               context.Context
	environment           RegisteredExecutionPlatformsEnvironment[TReference, TMetadata]
	valueReaders          *model_starlark.ValueReaders[TReference]
	analysisReaders       *Readers[TReference]
	labelResolver         label.Resolver
	moduleInstance        label.ModuleInstance
	ignoreDevDependencies bool
	executionPlatforms    *[]*model_analysis_pb.ExecutionPlatformBuilder
}

func (registeredExecutionPlatformExtractingModuleDotBazelHandler[TReference, TMetadata]) BazelDep(name label.Module, version *label.ModuleVersion, repoName *label.ApparentRepo, devDependency bool) error {
	return nil
}

func (registeredExecutionPlatformExtractingModuleDotBazelHandler[TReference, TMetadata]) FlagAlias(name string, starlarkFlag label.ApparentLabel) error {
	return nil
}

func (registeredExecutionPlatformExtractingModuleDotBazelHandler[TReference, TMetadata]) Module(name label.Module, repoName label.ApparentRepo, bazelCompatibility []string) error {
	return nil
}

func extractFromPlatformInfoConstraints[TReference object.BasicReference](ctx context.Context, valueReaders *model_starlark.ValueReaders[TReference], value model_core.Message[model_starlark_pb.ValueView, TReference]) ([]*model_analysis_pb.ConstraintBuilder, error) {
	if value.Message.WhichKind() != model_starlark_pb.Value_Dict_case {
		return nil, errors.New("constraints field is not a dict")
	}
	var iterErr error
	constraints := map[string]string{}
	for key, value := range model_starlark.AllDictLeafEntries(
		ctx,
		valueReaders.DictView,
		model_core.Nested(value, value.Message.GetDict()),
		&iterErr,
	) {
		if key.Message.WhichKind() != model_starlark_pb.Value_Label_case {
			return nil, errors.New("key of constraints field is not a label")
		}
		keyLabel := key.Message.GetLabel()
		switch value.Message.WhichKind() {
		case model_starlark_pb.Value_Label_case:
			constraints[keyLabel] = value.Message.GetLabel()
		case model_starlark_pb.Value_None_case:
			// ConfigSettingInfo uses None to denote that the
			// constraint setting must be set to its default
			// value, meaning it must be absent from the
			// platform's constraints. This is encoded as an
			// empty value, which constraintsAreCompatible()
			// understands.
			constraints[keyLabel] = ""
		default:
			return nil, fmt.Errorf("value of constraint setting %#v in constraints field is not a label or None", keyLabel)
		}
	}
	if iterErr != nil {
		return nil, fmt.Errorf("failed to iterate dict of constraints field: %w", iterErr)
	}
	sortedConstraints := make([]*model_analysis_pb.ConstraintBuilder, 0, len(constraints))
	for _, setting := range slices.Sorted(maps.Keys(constraints)) {
		sortedConstraints = append(sortedConstraints, (&model_analysis_pb.ConstraintBuilder{}).SetSetting(setting).SetValue(constraints[setting]))
	}
	return sortedConstraints, nil
}

// addConstraints adds a list of constraints to a message under
// construction.
func addConstraints[TBuilder any](constraints []*model_analysis_pb.ConstraintBuilder, add func(protorecord.Built[model_analysis_pb.ConstraintView]) TBuilder) {
	for _, constraint := range constraints {
		add(constraint.Build())
	}
}

func (h *registeredExecutionPlatformExtractingModuleDotBazelHandler[TReference, TMetadata]) RegisterExecutionPlatforms(platformTargetPatterns []label.ApparentTargetPattern, devDependency bool) error {
	if !devDependency || !h.ignoreDevDependencies {
		for _, apparentPlatformTargetPattern := range platformTargetPatterns {
			canonicalPlatformTargetPattern, err := label.Canonicalize(h.labelResolver, h.moduleInstance.GetBareCanonicalRepo(), apparentPlatformTargetPattern)
			if err != nil {
				return err
			}
			// Similar to Bazel, only retain targets matched by
			// wildcards if they are instances of platform().
			var iterErr error
			for canonicalPlatformLabel := range h.computer.allQueryLabels(
				h.context,
				h.environment,
				h.analysisReaders,
				canonicalPlatformTargetPattern.ToQueryOfRule(platformRuleIdentifier),
				&iterErr,
			) {
				canonicalPlatformLabelStr := canonicalPlatformLabel.String()
				platformInfoProvider, err := getProviderFromConfiguredTarget(
					h.environment,
					canonicalPlatformLabelStr,
					model_core.Message[model_core_pb.DecodableReferenceView, TReference]{},
					platformInfoProviderIdentifier,
				)
				if err != nil {
					return fmt.Errorf("failed to obtain PlatformInfo provider for target %#v: %w", canonicalPlatformLabelStr, err)
				}

				// Extract constraints and PKIX public key
				// fields from the PlatformInfo providers. These
				// are the only two fields that need to be
				// considered when using platforms for executing
				// actions.
				var constraints []*model_analysis_pb.ConstraintBuilder
				var execPKIXPublicKey []byte
				var errIter error
				for key, value := range model_starlark.AllStructFields(
					h.context,
					h.valueReaders.ListView,
					platformInfoProvider,
					&errIter,
				) {
					switch key {
					case "constraints":
						constraints, err = extractFromPlatformInfoConstraints(h.context, h.valueReaders, value)
						if err != nil {
							return fmt.Errorf("failed to extract constraints from execution platform %#v: %w", canonicalPlatformLabelStr, err)
						}
					case "exec_pkix_public_key":
						fileReader, ok := getFileReader(h.environment)
						if !ok {
							return evaluation.ErrMissingDependency
						}
						str, ok, err := getStringValue(h.context, fileReader, value)
						if err != nil {
							return fmt.Errorf("exec_pkix_public_key field of PlatformInfo of execution platform %#v: %w", canonicalPlatformLabelStr, err)
						}
						if !ok {
							return fmt.Errorf("exec_pkix_public_key field of PlatformInfo of execution platform %#v is not a string", canonicalPlatformLabelStr)
						}
						execPKIXPublicKey, err = base64.StdEncoding.DecodeString(str)
						if err != nil {
							return fmt.Errorf("exec_pkix_public_key field of PlatformInfo of execution platform %#v: %w", canonicalPlatformLabelStr, err)
						}
					}
				}
				if errIter != nil {
					return errIter
				}
				if constraints == nil {
					return fmt.Errorf("PlatformInfo of execution platform %#v does not contain field constraints", canonicalPlatformLabelStr)
				}
				if len(execPKIXPublicKey) == 0 {
					return fmt.Errorf("exec_pkix_public_key field of PlatformInfo of execution platform %#v is not set to a non-empty string", canonicalPlatformLabelStr)
				}

				executionPlatform := (&model_analysis_pb.ExecutionPlatformBuilder{}).
					SetLabel(canonicalPlatformLabelStr).
					SetExecPkixPublicKey(execPKIXPublicKey)
				addConstraints(constraints, executionPlatform.AddConstraints)
				*h.executionPlatforms = append(*h.executionPlatforms, executionPlatform)
			}
			if iterErr != nil {
				return fmt.Errorf("failed to expand target pattern %#v: %w", canonicalPlatformTargetPattern.String(), iterErr)
			}
		}
	}
	return nil
}

func (registeredExecutionPlatformExtractingModuleDotBazelHandler[TReference, TMetadata]) RegisterToolchains(toolchainTargetPatterns []label.ApparentTargetPattern, devDependency bool) error {
	return nil
}

func (registeredExecutionPlatformExtractingModuleDotBazelHandler[TReference, TMetadata]) UseExtension(extensionBzlFile label.ApparentLabel, extensionName label.StarlarkIdentifier, devDependency, isolate bool) (dotbazel.ModuleExtensionProxy, error) {
	return dotbazel.NullModuleExtensionProxy, nil
}

func (registeredExecutionPlatformExtractingModuleDotBazelHandler[TReference, TMetadata]) UseRepoRule(repoRuleBzlFile label.ApparentLabel, repoRuleName label.StarlarkIdentifier) (dotbazel.RepoRuleProxy, error) {
	return func(thread *eval.Thread, name label.ApparentRepo, devDependency bool, attrs map[string]eval.Value) error {
		return nil
	}, nil
}

func (c *baseComputer[TReference, TMetadata]) ComputeRegisteredExecutionPlatformsValue(ctx context.Context, key model_analysis_pb.RegisteredExecutionPlatforms_KeyView, e RegisteredExecutionPlatformsEnvironment[TReference, TMetadata]) (PatchedRegisteredExecutionPlatformsValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)
	valueReaders, gotValueReaders := getStarlarkValueReaders(e)

	var executionPlatforms []*model_analysis_pb.ExecutionPlatformBuilder

	if !gotAnalysisReaders || !gotValueReaders {
		return PatchedRegisteredExecutionPlatformsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	if err := c.visitModuleDotBazelFilesBreadthFirst(ctx, e, func(moduleInstance label.ModuleInstance, ignoreDevDependencies bool) dotbazel.ChildHandler {
		return &registeredExecutionPlatformExtractingModuleDotBazelHandler[TReference, TMetadata]{
			computer:              c,
			context:               ctx,
			environment:           e,
			valueReaders:          valueReaders,
			analysisReaders:       analysisReaders,
			labelResolver:         newLabelResolver(e),
			moduleInstance:        moduleInstance,
			ignoreDevDependencies: ignoreDevDependencies,
			executionPlatforms:    &executionPlatforms,
		}
	}); err != nil {
		return PatchedRegisteredExecutionPlatformsValue[TMetadata]{}, err
	}

	if len(executionPlatforms) == 0 {
		return PatchedRegisteredExecutionPlatformsValue[TMetadata]{}, errors.New("failed to find registered execution platforms in any of the MODULE.bazel files")
	}
	value := &model_analysis_pb.RegisteredExecutionPlatforms_ValueBuilder{}
	for _, executionPlatform := range executionPlatforms {
		value.AddExecutionPlatforms(executionPlatform.Build())
	}
	return model_core.NewSimplePatchedMessage[TMetadata](value), nil
}
