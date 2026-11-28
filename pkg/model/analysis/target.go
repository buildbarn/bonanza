package analysis

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

func (*baseComputer[TReference, TMetadata]) lookupTargetDefinitionInTargetList(ctx context.Context, analysisReaders *Readers[TReference], targetList model_core.Message[protorecord.Repeated[model_analysis_pb.Package_Value_TargetView], TReference], targetName label.TargetName) (model_core.Message[model_starlark_pb.Target_DefinitionView, TReference], error) {
	targetNameStr := targetName.String()
	target, err := btree.Find(
		ctx,
		analysisReaders.PackageValueTarget,
		targetList,
		func(entry model_core.Message[model_analysis_pb.Package_Value_TargetView, TReference]) (int, model_core_pb.DecodableReferenceView) {
			switch entry.Message.WhichLevel() {
			case model_analysis_pb.Package_Value_Target_Leaf_case:
				return strings.Compare(targetNameStr, entry.Message.GetLeaf().GetName()), model_core_pb.DecodableReferenceView{}
			case model_analysis_pb.Package_Value_Target_Parent_case:
				parent := entry.Message.GetParent()
				return strings.Compare(targetNameStr, parent.GetFirstName()), parent.GetReference()
			default:
				return 0, model_core_pb.DecodableReferenceView{}
			}
		},
	)
	if err != nil {
		return model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]{}, err
	}
	if !target.IsSet() {
		return model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]{}, nil
	}

	level := target.Message.GetLeaf()
	if !level.IsSet() {
		return model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]{}, errors.New("target list has an unknown level type")
	}
	definition := level.GetDefinition()
	if !definition.IsSet() {
		return model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]{}, errors.New("target does not have a definition")
	}
	return model_core.Nested(target, definition), nil
}

func (c *baseComputer[TReference, TMetadata]) ComputeTargetValue(ctx context.Context, key model_analysis_pb.Target_KeyView, e TargetEnvironment[TReference, TMetadata]) (PatchedTargetValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)

	targetLabel, err := label.NewCanonicalLabel(key.GetLabel())
	if err != nil {
		return PatchedTargetValue[TMetadata]{}, fmt.Errorf("invalid target label: %w", err)
	}
	canonicalPackage := targetLabel.GetCanonicalPackage().String()
	targetName := targetLabel.GetTargetName()
	targetNameStr := targetName.String()

	// Look up the target, either at the top level of the package or
	// within one of the macro instances in the package.
	//
	// Callers of macros may declare targets in the namespace of the
	// macro instance. The macro instance may then not declare
	// targets having the same name. This means that the macro
	// instance only needs to be expanded if the caller does not
	// declare the target.
	//
	// The namespaces of the macro expansion contexts yielded by a
	// package or macro instance are disjoint and contiguous. The
	// only macro instance whose namespace may contain the target's
	// name is therefore the one whose name suffix precedes it.
	//
	// As the names of these macro instances are prefixes of the
	// target's name, the elements of the macro instance name can be
	// obtained by slicing the target's name.
	var macroInstanceName []string
	macroInstanceNameLength := 0

	if !gotAnalysisReaders {
		return PatchedTargetValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	for {
		packageValue := e.GetPackageValue((&model_analysis_pb.Package_KeyBuilder{}).
			SetLabel(canonicalPackage).
			SetMacroInstanceName(macroInstanceName))
		if !packageValue.IsSet() {
			return PatchedTargetValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		definition, err := c.lookupTargetDefinitionInTargetList(ctx, analysisReaders, model_core.Nested(packageValue, packageValue.Message.GetTargets()), targetName)
		if err != nil {
			return PatchedTargetValue[TMetadata]{}, err
		}
		if definition.IsSet() {
			patchedDefinition := model_core.Patch(e, definition)
			return model_core.NewPatchedMessage(
				(&model_analysis_pb.Target_ValueBuilder{}).SetDefinition(patchedDefinition.Message),
				patchedDefinition.Patcher,
			), nil
		}

		nameSuffix := targetNameStr[macroInstanceNameLength:]
		var precedingNameSuffix *string
		if _, err := btree.Find(
			ctx,
			analysisReaders.MacroExpansionContextEntry,
			model_core.Nested(packageValue, packageValue.Message.GetMacroExpansionContexts()),
			func(entry model_core.Message[model_starlark_pb.MacroExpansionContext_EntryView, TReference]) (int, model_core_pb.DecodableReferenceView) {
				switch entry.Message.WhichLevel() {
				case model_starlark_pb.MacroExpansionContext_Entry_Leaf_case:
					leafNameSuffix := entry.Message.GetLeaf().GetNameSuffix()
					r := model_starlark.CompareMacroInstanceNames(nameSuffix, leafNameSuffix)
					if r >= 0 {
						precedingNameSuffix = &leafNameSuffix
					}
					return r, model_core_pb.DecodableReferenceView{}
				case model_starlark_pb.MacroExpansionContext_Entry_Parent_case:
					parent := entry.Message.GetParent()
					return model_starlark.CompareMacroInstanceNames(nameSuffix, parent.GetFirstNameSuffix()), parent.GetReference()
				default:
					return 0, model_core_pb.DecodableReferenceView{}
				}
			},
		); err != nil {
			return PatchedTargetValue[TMetadata]{}, err
		}
		if precedingNameSuffix == nil || !model_starlark.IsValidMacroDeclarationName(*precedingNameSuffix, nameSuffix) {
			// Target does not exist.
			return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.Target_ValueBuilder{}), nil
		}
		ownerNameLength := macroInstanceNameLength + len(*precedingNameSuffix)
		macroInstanceName = append(macroInstanceName, targetNameStr[macroInstanceNameLength:ownerNameLength])
		macroInstanceNameLength = ownerNameLength
	}
}

// TargetEnvironmentForTesting is used to generate mocks for testing
// ComputeTargetValue().
type TargetEnvironmentForTesting TargetEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
