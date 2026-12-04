package analysis

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/spill"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"
)

func decodeStringDict[TReference object.BasicReference](ctx context.Context, valueReaders *model_starlark.ValueReaders[TReference], fileReader *model_filesystem.FileReader[TReference], d model_core.Message[model_starlark_pb.ValueView, TReference]) (map[string]string, error) {
	if d.Message.WhichKind() != model_starlark_pb.Value_Dict_case {
		return nil, errors.New("not a dict")
	}
	var iterErr error
	o := map[string]string{}
	for key, value := range model_starlark.AllDictLeafEntries(
		ctx,
		valueReaders.DictView,
		model_core.Nested(d, d.Message.GetDict()),
		&iterErr,
	) {
		keyStr, ok, err := getStringValue(ctx, fileReader, key)
		if err != nil {
			return nil, fmt.Errorf("key: %w", err)
		}
		if !ok {
			return nil, errors.New("key is not a string")
		}
		valueStr, ok, err := getStringValue(ctx, fileReader, value)
		if err != nil {
			return nil, fmt.Errorf("value of key %#v: %w", keyStr, err)
		}
		if !ok {
			return nil, errors.New("value is not a string")
		}
		o[keyStr] = valueStr
	}
	if iterErr != nil {
		return nil, fmt.Errorf("failed to iterate dict: %w", iterErr)
	}
	return o, nil
}

func (c *baseComputer[TReference, TMetadata]) ComputeRegisteredRepoPlatformValue(ctx context.Context, key model_analysis_pb.RegisteredRepoPlatform_KeyView, e RegisteredRepoPlatformEnvironment[TReference, TMetadata]) (PatchedRegisteredRepoPlatformValue[TMetadata], error) {
	valueReaders, gotValueReaders := getStarlarkValueReaders(e)
	fileReader, gotFileReader := getFileReader(e)

	// Obtain the label of the repo platform that was provided by
	// the client through the --repo_platform command line flag.
	rootModuleValue := e.GetRootModuleValue(&model_analysis_pb.RootModule_KeyBuilder{})
	repoPlatformLabelValue := e.GetRepoPlatformLabelValue(&model_analysis_pb.RepoPlatformLabel_KeyBuilder{})
	if !rootModuleValue.IsSet() || !repoPlatformLabelValue.IsSet() || !gotValueReaders || !gotFileReader {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	rootModuleName := rootModuleValue.Message.GetRootModuleName()
	rootModule, err := label.NewModule(rootModuleName)
	if err != nil {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("invalid root module name %#v: %w", rootModuleName, err)
	}
	rootRepo := rootModule.ToModuleInstance(nil).GetBareCanonicalRepo()

	repoPlatformStr := repoPlatformLabelValue.Message.GetApparentLabel()
	if repoPlatformStr == "" {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, errors.New("no repo platform specified, meaning module extensions and repository rules cannot be evaluated")
	}
	apparentRepoPlatformLabel, err := rootRepo.GetRootPackage().AppendLabel(repoPlatformStr)
	if err != nil {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("invalid repo platform label %#v: %w", repoPlatformStr, err)
	}
	repoPlatformLabel, err := label.Canonicalize(newLabelResolver(e), rootRepo, apparentRepoPlatformLabel)
	if err != nil {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("failed to resolve repo platform label %#v: %w", apparentRepoPlatformLabel.String(), err)
	}
	repoPlatformLabelStr := repoPlatformLabel.String()

	// Obtain the PlatformInfo provider of the repo platform.
	platformInfoProvider, err := getProviderFromConfiguredTarget(
		e,
		repoPlatformLabelStr,
		model_core.Message[model_core_pb.DecodableReferenceView, TReference]{},
		platformInfoProviderIdentifier,
	)
	if err != nil {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("failed to obtain PlatformInfo of repo platform %#v: %w", repoPlatformLabelStr, err)
	}

	// Extract fields from the PlatformInfo provider that are needed
	// when evaluating module extensions and repository rules. We
	// don't need to extract the constraints, as those are only used
	// by the toolchain resolution process of regular build rules.
	var execPKIXPublicKey []byte
	var repositoryOSArch, repositoryOSName string
	var repositoryOSEnviron map[string]string
	var errIter error
	for key, value := range model_starlark.AllStructFields(
		ctx,
		valueReaders.ListView,
		platformInfoProvider,
		&errIter,
	) {
		switch key {
		case "exec_pkix_public_key":
			str, ok, err := getStringValue(ctx, fileReader, value)
			if err != nil {
				return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("exec_pkix_public_key field of PlatformInfo of repo platform %#v: %w", repoPlatformLabelStr, err)
			}
			if !ok {
				return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("exec_pkix_public_key field of PlatformInfo of repo platform %#v is not a string", repoPlatformLabelStr)
			}
			execPKIXPublicKey, err = base64.StdEncoding.DecodeString(str)
			if err != nil {
				return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("exec_pkix_public_key field of PlatformInfo of repo platform %#v: %w", repoPlatformLabelStr, err)
			}
		case "repository_os_arch":
			str, ok, err := getStringValue(ctx, fileReader, value)
			if err != nil {
				return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("repository_os_arch field of PlatformInfo of repo platform %#v: %w", repoPlatformLabelStr, err)
			}
			if !ok {
				return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("repository_os_arch field of PlatformInfo of repo platform %#v is not a string", repoPlatformLabelStr)
			}
			repositoryOSArch = str
		case "repository_os_environ":
			p, err := decodeStringDict(ctx, valueReaders, fileReader, value)
			if err != nil {
				return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("repository_os_environ field of PlatformInfo of repo platform %#v: %w", repoPlatformLabelStr, err)
			}
			repositoryOSEnviron = p
		case "repository_os_name":
			str, ok, err := getStringValue(ctx, fileReader, value)
			if err != nil {
				return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("repository_os_name field of PlatformInfo of repo platform %#v: %w", repoPlatformLabelStr, err)
			}
			if !ok {
				return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("repository_os_name field of PlatformInfo of repo platform %#v is not a string", repoPlatformLabelStr)
			}
			repositoryOSName = str
		}
	}
	if errIter != nil {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, errIter
	}

	if len(execPKIXPublicKey) == 0 {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("exec_pkix_public_key field of PlatformInfo of repo platform %#v is not set to a non-empty string", repoPlatformLabelStr)
	}
	if repositoryOSArch == "" {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("repository_os_arch field of PlatformInfo of repo platform %#v is not set to a non-empty string", repoPlatformLabelStr)
	}
	if repositoryOSEnviron == nil {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("PlatformInfo of repo platform %#v does not contain field repository_os_environ", repoPlatformLabelStr)
	}
	if repositoryOSName == "" {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, fmt.Errorf("repository_os_name field of PlatformInfo of repo platform %#v is not set to a non-empty string", repoPlatformLabelStr)
	}

	// Store environment variables in the same format as used by
	// commands, so that they can be embedded into commands as is.
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	analysisEncoders, gotAnalysisEncoders := e.GetAnalysisEncodersObject(&model_analysis_pb.AnalysisEncoders_KeyBuilder{})
	if !gotActionEncoders || !gotAnalysisEncoders {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	environmentVariableList, err := convertDictToEnvironmentVariableList(
		ctx,
		repositoryOSEnviron,
		actionEncoders.Encoder,
		c.referenceFormat,
		e,
	)
	if err != nil {
		return PatchedRegisteredRepoPlatformValue[TMetadata]{}, err
	}

	return spill.Build(
		ctx,
		spill.Options[TMetadata]{
			Capturer:         e,
			Encoder:          analysisEncoders.Encoder,
			ReferenceFormat:  c.referenceFormat,
			MinimumSizeBytes: c.chunkingParameters.GetMinimumSizeBytes(),
		},
		model_core.NewSimplePatchedMessage[TMetadata](
			(&model_analysis_pb.RegisteredRepoPlatform_ValueBuilder{}).
				SetExecPkixPublicKey(execPKIXPublicKey).
				SetRepositoryOsArch(repositoryOSArch).
				SetRepositoryOsName(repositoryOSName),
		),
		spill.NewListField(
			(*model_analysis_pb.RegisteredRepoPlatform_ValueBuilder).SetRepositoryOsEnviron,
			environmentVariableList,
		),
	)
}

type repoPlatformEnvironEnvironment[TReference any] interface {
	ActionEncodersObjectGetter[TReference]
	AnalysisEncodersObjectGetter[TReference]
}

// repoPlatformEnviron provides access to the environment variables
// of the registered repo platform.
type repoPlatformEnviron[TReference any] struct {
	root   model_core.Message[protorecord.Repeated[model_command_pb.EnvironmentVariableListView], TReference]
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[model_command_pb.EnvironmentVariableListView]]
}

// getRepoPlatformEnviron obtains the root of the B-tree containing the
// environment variables of the registered repo platform.
func getRepoPlatformEnviron[TReference any](ctx context.Context, e repoPlatformEnvironEnvironment[TReference], repoPlatform model_core.Message[model_analysis_pb.RegisteredRepoPlatform_ValueView, TReference]) (repoPlatformEnviron[TReference], error) {
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)
	if !gotActionEncoders || !gotAnalysisReaders {
		return repoPlatformEnviron[TReference]{}, evaluation.ErrMissingDependency
	}
	root, err := spill.GetList(ctx, analysisReaders.RegisteredRepoPlatformValue, repoPlatform, model_analysis_pb.RegisteredRepoPlatform_ValueView.GetRepositoryOsEnviron)
	if err != nil {
		return repoPlatformEnviron[TReference]{}, fmt.Errorf("failed to get environment variables of repo platform: %w", err)
	}
	return repoPlatformEnviron[TReference]{
		root:   root,
		reader: actionEncoders.Readers.CommandEnvironmentVariableList,
	}, nil
}

// all returns all environment variables of the repo platform, sorted
// by name.
func (rpe *repoPlatformEnviron[TReference]) all(ctx context.Context, errOut *error) iter.Seq[model_core.Message[model_command_pb.EnvironmentVariableView, TReference]] {
	return btree.AllLeaves(ctx, rpe.reader, rpe.root, errOut)
}

// lookup returns the value of a single environment variable of the
// repo platform.
//
// TODO: The B-tree of environment variables has no summaries, meaning
// that btree.Find() cannot be used. Environment variable lists tend to
// be small, so a linear scan suffices for now.
func (rpe *repoPlatformEnviron[TReference]) lookup(ctx context.Context, name string) (string, bool, error) {
	var errIter error
	for variable := range rpe.all(ctx, &errIter) {
		if variableName := variable.Message.GetName(); variableName == name {
			return variable.Message.GetValue(), true, nil
		} else if variableName > name {
			break
		}
	}
	return "", false, errIter
}

// toMap returns all environment variables of the repo platform as a
// map, so that they can be merged with other environment variables.
func (rpe *repoPlatformEnviron[TReference]) toMap(ctx context.Context) (map[string]string, error) {
	environment := map[string]string{}
	var errIter error
	for variable := range rpe.all(ctx, &errIter) {
		environment[variable.Message.GetName()] = variable.Message.GetValue()
	}
	return environment, errIter
}

// embed returns the environment variables of the repo platform in a
// form that can be embedded into commands. As the B-tree is created
// using the action encoder and is in normal form, its root can be
// copied as is.
func embedRepoPlatformEnviron[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](rpe repoPlatformEnviron[TReference], capturer model_core.ExistingObjectCapturer[TReference, TMetadata]) model_core.PatchedMessage[[]protorecord.Built[model_command_pb.EnvironmentVariableListView], TMetadata] {
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	createMetadata := model_core.NewExistingObjectMetadataCreator(rpe.root.OutgoingReferences, capturer)
	var environmentVariables []protorecord.Built[model_command_pb.EnvironmentVariableListView]
	for variable := range rpe.root.Message.Values() {
		environmentVariables = append(environmentVariables, model_core.EmbedView(patcher, model_core.Nested(rpe.root, variable), createMetadata))
	}
	return model_core.NewPatchedMessage(environmentVariables, patcher)
}
