package analysis

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/spill"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_starlark "bonanza.build/pkg/model/starlark"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_format_pb "bonanza.build/pkg/proto/model/format"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/resolve"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

// getReferenceEqualIdentifierGenerator creates an identifier generator
// for Starlark values that provide reference equality, such as depsets.
//
// As these identifiers end up getting written to storage, we want to
// use a deterministic process. We therefore hand out these identifiers
// sequentially, using a cryptographic hash of the current key as the
// initial offset.
func (c *baseComputer[TReference, TMetadata]) getReferenceEqualIdentifierGenerator(key model_core.Message[model_analysis_pb.ConfiguredTarget_KeyView, TReference]) (model_starlark.ReferenceEqualIdentifierGenerator, error) {
	patchedKey := model_core.Patch(c.discardingObjectCapturer, key)
	topLevelKey, _ := model_core.SortAndSetReferences(model_core.NewPatchedMessage(
		model_core.NewTopLevelAny(keyMessageTypeConfiguredTarget, patchedKey.Message),
		patchedKey.Patcher,
	))
	return c.newReferenceEqualIdentifierGenerator(topLevelKey)
}

func (c *baseComputer[TReference, TMetadata]) getReferenceEqualIdentifierGeneratorForKey(keyType protorecord.Built[messagetype_pb.TypeView], data []byte) (model_starlark.ReferenceEqualIdentifierGenerator, error) {
	return c.newReferenceEqualIdentifierGenerator(model_core.NewSimpleTopLevelMessage[object.LocalReference](
		protorecord.ToView((&model_core_pb.TopLevelAnyBuilder{}).
			SetFormat((&model_format_pb.FormatBuilder{}).SetProto(keyType).Build()).
			SetValue(protorecord.BuildBytes(data)).
			Build()),
	))
}

func (c *baseComputer[TReference, TMetadata]) newReferenceEqualIdentifierGenerator(anyKey model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference]) (model_starlark.ReferenceEqualIdentifierGenerator, error) {
	keyReference, err := model_core.ComputeTopLevelMessageReference(anyKey, c.referenceFormat)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal key for creating an identifier generator for reference equal values: %w", err)
	}

	var nextIdentifier [16]byte
	copy(nextIdentifier[:], keyReference.GetRawReference())

	return func() []byte {
		identifier := append([]byte(nil), nextIdentifier[:]...)
		for i := 0; i < len(nextIdentifier); i++ {
			nextIdentifier[i]++
			if nextIdentifier[i] != 0 {
				break
			}
		}
		return identifier
	}, nil
}

func (c *baseComputer[TReference, TMetadata]) ComputeCompiledBzlFileValue(ctx context.Context, key model_analysis_pb.CompiledBzlFile_KeyView, e CompiledBzlFileEnvironment[TReference, TMetadata]) (PatchedCompiledBzlFileValue[TMetadata], error) {
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)

	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, err
	}

	canonicalLabel, err := label.NewCanonicalLabel(key.GetLabel())
	if err != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, fmt.Errorf("invalid label: %w", err)
	}
	canonicalPackage := canonicalLabel.GetCanonicalPackage()
	canonicalRepo := canonicalPackage.GetCanonicalRepo()

	if !gotStarlarkValueEncoders {
		return PatchedCompiledBzlFileValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	valueReaders := &starlarkValueEncoders.Readers
	builtinsModuleNames := key.GetBuiltinsModuleNames().ToSlice()
	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, builtinsModuleNames)
	if err != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, err
	}

	bzlFileProperties := e.GetFilePropertiesValue((&model_analysis_pb.FileProperties_KeyBuilder{}).
		SetCanonicalRepo(canonicalRepo.String()).
		SetPath(canonicalLabel.GetRepoRelativePath()))
	fileReader, gotFileReader := e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
	bzlFileBuiltins, bzlFileBuiltinsErr := c.getBzlFileBuiltins(thread, e, valueReaders, builtinsModuleNames)
	if !bzlFileProperties.IsSet() || !gotFileReader {
		return PatchedCompiledBzlFileValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	if bzlFileBuiltinsErr != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, bzlFileBuiltinsErr
	}

	exists := bzlFileProperties.Message.GetExists()
	if !exists.IsSet() {
		return PatchedCompiledBzlFileValue[TMetadata]{}, fmt.Errorf("file %#v does not exist", canonicalLabel.String())
	}
	buildFileContentsEntry, err := model_filesystem.NewFileContentsEntry(
		model_core.Nested(bzlFileProperties, bzlFileProperties.Message.GetExists().GetContents()),
	)
	if err != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, fmt.Errorf("invalid file contents: %w", err)
	}
	bzlFileData, err := fileReader.FileReadAll(ctx, buildFileContentsEntry, 1<<22)
	if err != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, err
	}

	program, err := loadProgram(ctx, e, valueReaders, canonicalLabel, bzlFileData, &resolve.BzlDialect, bzlFileBuiltins, builtinsModuleNames)
	if err != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, err
	}

	identifierGenerator, err := c.getReferenceEqualIdentifierGeneratorForKey(keyMessageTypeCompiledBzlFile, key.Raw())
	if err != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, err
	}
	thread.SetLocal(model_starlark.ReferenceEqualIdentifierGeneratorKey, identifierGenerator)

	module := model_starlark.NewBzlModule(canonicalLabel, bzlFileBuiltins, newBzlImporter[TReference, TMetadata](ctx, e, valueReaders, builtinsModuleNames))
	if err := eval.ExecFile(thread, program, module); err != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, formatStarlarkError(err)
	}
	globals := module.Globals()

	compiledProgram, err := model_starlark.EncodeCompiledProgram(thread, program, globals, valueEncodingOptionsFactory.newValueEncodingOptions(ctx, &canonicalLabel))
	if err != nil {
		return PatchedCompiledBzlFileValue[TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.CompiledBzlFile_ValueBuilder{}).SetCompiledProgram(compiledProgram.Message.Build()),
		compiledProgram.Patcher,
	), nil
}

func (*baseComputer[TReference, TMetadata]) ComputeCompiledBzlFileGlobalValue(ctx context.Context, key model_analysis_pb.CompiledBzlFileGlobal_KeyView, e CompiledBzlFileGlobalEnvironment[TReference, TMetadata]) (PatchedCompiledBzlFileGlobalValue[TMetadata], error) {
	valueReaders, gotValueReaders := getStarlarkValueReaders(e)

	identifier, err := label.NewCanonicalStarlarkIdentifier(key.GetIdentifier())
	if err != nil {
		return PatchedCompiledBzlFileGlobalValue[TMetadata]{}, fmt.Errorf("invalid identifier: %w", err)
	}

	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	if !allBuiltinsModulesNames.IsSet() || !gotValueReaders {
		return PatchedCompiledBzlFileGlobalValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	compiledBzlFile := e.GetCompiledBzlFileValue((&model_analysis_pb.CompiledBzlFile_KeyBuilder{}).
		SetLabel(identifier.GetCanonicalLabel().String()).
		SetBuiltinsModuleNames(protorecord.NewEmbedded(allBuiltinsModulesNames.Message.GetBuiltinsModuleNames(), noReferences)))
	if !compiledBzlFile.IsSet() {
		return PatchedCompiledBzlFileGlobalValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	globals, err := spill.Get(ctx, valueReaders.CompiledProgram, model_core.Nested(compiledBzlFile, compiledBzlFile.Message.GetCompiledProgram()), model_starlark_pb.CompiledProgramView.GetGlobals)
	if err != nil {
		return PatchedCompiledBzlFileGlobalValue[TMetadata]{}, err
	}
	global, err := model_starlark.GetStructFieldValue(
		ctx,
		valueReaders.ListView,
		globals,
		identifier.GetStarlarkIdentifier().String(),
	)
	if err != nil {
		return PatchedCompiledBzlFileGlobalValue[TMetadata]{}, err
	}

	// Copy the value of the global as is, without unmarshaling it.
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder{}).SetGlobal(
			model_core.EmbedView(patcher, global, model_core.NewExistingObjectMetadataCreator(global.OutgoingReferences, e)),
		),
		patcher,
	), nil
}

var exportsBzlTargetName = util.Must(label.NewTargetName("exports.bzl"))

// forEachBuiltinsModuleExport calls a function for each entry of a dict
// that is exported by the exports.bzl file of each builtins module. The
// values of the dicts are decoded on the provided thread. Entries whose
// names are prefixed with "-" are skipped, while a "+" prefix is
// stripped.
func forEachBuiltinsModuleExport[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, e CompiledBzlFileValueGetter[TReference], valueReaders *model_starlark.ValueReaders[TReference], builtinsModuleNames []string, globalName string, yield func(name string, value eval.Value)) error {
	missingDependencies := false
	for i, builtinsModuleNameStr := range builtinsModuleNames {
		builtinsModuleName, err := label.NewModule(builtinsModuleNameStr)
		if err != nil {
			return fmt.Errorf("invalid module name %#v: %w", builtinsModuleNameStr, err)
		}
		exportsFile := builtinsModuleName.
			ToModuleInstance(nil).
			GetBareCanonicalRepo().
			GetRootPackage().
			AppendTargetName(exportsBzlTargetName)
		identifier := exportsFile.AppendStarlarkIdentifier(util.Must(label.NewStarlarkIdentifier(globalName)))
		encodedValue, err := getBzlGlobal(thread.Context(), e, valueReaders, identifier, builtinsModuleNames[:i])
		if err != nil {
			if errors.Is(err, evaluation.ErrMissingDependency) {
				missingDependencies = true
				continue
			}
			return err
		}
		if missingDependencies {
			continue
		}
		value, err := model_starlark.DecodeValue[TReference, TMetadata](thread, encodedValue, &identifier)
		if err != nil {
			return err
		}
		exports, ok := value.(eval.Dict)
		if !ok {
			return fmt.Errorf("%#v is not a dict", identifier.String())
		}
		var errIter error
		for name, value := range exports.Items(thread, &errIter) {
			nameStr, ok, err := eval.AsString(thread, name)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%#v contains builtins with non-string names", identifier.String())
			}
			// Bazel allows exports to be prefixed with "+"
			// or "-", which can be toggled using
			// --experimental_builtins_injection_override.
			// Keys prefixed with "-" are disabled by
			// default. As we don't support that flag, only
			// inject keys that are enabled by default.
			if strings.HasPrefix(nameStr, "-") {
				continue
			}
			yield(strings.TrimPrefix(nameStr, "+"), value)
		}
		if errIter != nil {
			return errIter
		}
	}
	if missingDependencies {
		return evaluation.ErrMissingDependency
	}
	return nil
}

// getBzlFileBuiltins returns the names that are predeclared by .bzl
// files. In addition to the builtins provided by Bonanza, these include
// the ones exported by builtins modules.
func (c *baseComputer[TReference, TMetadata]) getBzlFileBuiltins(thread *eval.Thread, e CompiledBzlFileValueGetter[TReference], valueReaders *model_starlark.ValueReaders[TReference], builtinsModuleNames []string) (map[string]eval.Value, error) {
	allToplevels := maps.Clone(c.bzlFileBuiltins)
	if err := forEachBuiltinsModuleExport[TReference, TMetadata](thread, e, valueReaders, builtinsModuleNames, "exported_toplevels", func(name string, value eval.Value) {
		allToplevels[name] = value
	}); err != nil {
		return nil, err
	}
	newNative := map[string]any{}
	if err := forEachBuiltinsModuleExport[TReference, TMetadata](thread, e, valueReaders, builtinsModuleNames, "exported_rules", func(name string, value eval.Value) {
		newNative[name] = value
	}); err != nil {
		return nil, err
	}

	// Expose all rules via native.${name}().
	existingNative, ok := allToplevels["native"].(*model_starlark.Struct[TReference, TMetadata])
	if !ok {
		return nil, errors.New("exported builtins do not declare \"native\"")
	}
	for name, value := range existingNative.ToDict() {
		if _, ok := newNative[name]; !ok {
			newNative[name] = value
		}
	}
	allToplevels["native"] = model_starlark.NewStructFromDict[TReference, TMetadata](nil, newNative)
	return allToplevels, nil
}

// getBuildFileBuiltins returns the names that are predeclared by BUILD
// files. In addition to the builtins provided by Bonanza, these include
// the rules exported by builtins modules.
func (c *baseComputer[TReference, TMetadata]) getBuildFileBuiltins(thread *eval.Thread, e CompiledBzlFileValueGetter[TReference], valueReaders *model_starlark.ValueReaders[TReference], builtinsModuleNames []string) (map[string]eval.Value, error) {
	allRules := maps.Clone(c.buildFileBuiltins)
	if err := forEachBuiltinsModuleExport[TReference, TMetadata](thread, e, valueReaders, builtinsModuleNames, "exported_rules", func(name string, value eval.Value) {
		allRules[name] = value
	}); err != nil {
		return nil, err
	}
	return allRules, nil
}
