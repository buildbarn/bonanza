package analysis

import (
	"context"
	"errors"
	"fmt"
	"strings"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

func (*baseComputer[TReference, TMetadata]) ComputeMacroExpansionContextValue(ctx context.Context, key model_analysis_pb.MacroExpansionContext_KeyView, e MacroExpansionContextEnvironment[TReference, TMetadata]) (PatchedMacroExpansionContextValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)

	if len(key.GetMacroInstanceName()) == 0 {
		return PatchedMacroExpansionContextValue[TMetadata]{}, errors.New("no macro instance name provided")
	}

	// Look up the macro expansion context in the declarations of
	// the package or macro instance whose expansion yielded it.
	// Macro expansion contexts are stored by name suffix, meaning
	// only the last element of the macro instance name needs to be
	// compared.
	parentValue := e.GetPackageValue((&model_analysis_pb.Package_KeyBuilder{}).
		SetLabel(key.GetPackage()).
		SetMacroInstanceName(key.GetMacroInstanceName()[:len(key.GetMacroInstanceName())-1]))
	if !parentValue.IsSet() || !gotAnalysisReaders {
		return PatchedMacroExpansionContextValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	nameSuffix := key.GetMacroInstanceName()[len(key.GetMacroInstanceName())-1]
	macroExpansionContext, err := btree.Find(
		ctx,
		analysisReaders.MacroExpansionContextEntry,
		model_core.Nested(parentValue, parentValue.Message.GetMacroExpansionContexts()),
		func(entry model_core.Message[model_starlark_pb.MacroExpansionContextListView, TReference]) (int, model_core_pb.DecodableReferenceView) {
			switch entry.Message.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				return model_starlark.CompareMacroInstanceNames(nameSuffix, entry.Message.GetLeaf().GetNameSuffix()), model_core_pb.DecodableReferenceView{}
			case model_core_btree_pb.Node_Parent_case:
				parent := entry.Message.GetParent()
				return model_starlark.CompareMacroInstanceNames(nameSuffix, parent.GetSummary().GetFirstNameSuffix()), parent.GetReference()
			default:
				return 0, model_core_pb.DecodableReferenceView{}
			}
		},
	)
	if err != nil {
		return PatchedMacroExpansionContextValue[TMetadata]{}, err
	}
	if macroExpansionContext.Message.WhichLevel() != model_core_btree_pb.Node_Leaf_case {
		return PatchedMacroExpansionContextValue[TMetadata]{}, fmt.Errorf("macro instance %#v does not exist", strings.Join(key.GetMacroInstanceName(), ""))
	}
	definition := model_core.Patch(e, model_core.Nested(macroExpansionContext, macroExpansionContext.Message.GetLeaf().GetDefinition()))
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.MacroExpansionContext_ValueBuilder{}).SetDefinition(definition.Message),
		definition.Patcher,
	), nil
}

// MacroExpansionContextEnvironmentForTesting is used to generate mocks
// for testing ComputeMacroExpansionContextValue().
type MacroExpansionContextEnvironmentForTesting MacroExpansionContextEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
