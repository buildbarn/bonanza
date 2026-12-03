package analysis

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

func (*baseComputer[TReference, TMetadata]) ComputeMacroExpansionContextValue(ctx context.Context, key model_analysis_pb.MacroExpansionContext_KeyView, e MacroExpansionContextEnvironment[TReference, TMetadata]) (PatchedMacroExpansionContextValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)

	if key.GetMacroInstanceName().Len() == 0 {
		return PatchedMacroExpansionContextValue[TMetadata]{}, errors.New("no macro instance name provided")
	}

	// Look up the macro expansion context in the declarations of
	// the package or macro instance whose expansion yielded it.
	// Macro expansion contexts are stored by name suffix, meaning
	// only the last element of the macro instance name needs to be
	// compared.
	macroInstanceName := key.GetMacroInstanceName().ToSlice()
	parentValue := e.GetPackageValue((&model_analysis_pb.Package_KeyBuilder{}).
		SetLabel(key.GetPackage()).
		SetMacroInstanceName(protorecord.BuildRepeatedString(macroInstanceName[:len(macroInstanceName)-1]...)))
	if !parentValue.IsSet() || !gotAnalysisReaders {
		return PatchedMacroExpansionContextValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	nameSuffix := macroInstanceName[len(macroInstanceName)-1]
	macroExpansionContext, err := btree.Find(
		ctx,
		analysisReaders.MacroExpansionContextEntry,
		model_core.Nested(parentValue, parentValue.Message.GetMacroExpansionContexts()),
		model_starlark.MacroExpansionContextListSummarizer,
		func(leaf model_starlark_pb.MacroExpansionContextView) int {
			return model_starlark.CompareMacroInstanceNames(nameSuffix, leaf.GetNameSuffix())
		},
		func(firstKey string) int {
			return model_starlark.CompareMacroInstanceNames(nameSuffix, firstKey)
		},
	)
	if err != nil {
		return PatchedMacroExpansionContextValue[TMetadata]{}, err
	}
	if !macroExpansionContext.IsSet() {
		return PatchedMacroExpansionContextValue[TMetadata]{}, fmt.Errorf("macro instance %#v does not exist", strings.Join(key.GetMacroInstanceName().ToSlice(), ""))
	}
	definition := model_core.Patch(e, model_core.Nested(macroExpansionContext, macroExpansionContext.Message.GetDefinition()))
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.MacroExpansionContext_ValueBuilder{}).SetDefinition(definition.Message),
		definition.Patcher,
	), nil
}

// MacroExpansionContextEnvironmentForTesting is used to generate mocks
// for testing ComputeMacroExpansionContextValue().
type MacroExpansionContextEnvironmentForTesting MacroExpansionContextEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
