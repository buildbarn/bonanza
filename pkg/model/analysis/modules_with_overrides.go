package analysis

import (
	"context"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeModulesWithOverridesValue(ctx context.Context, key model_analysis_pb.ModulesWithOverrides_KeyView, e ModulesWithOverridesEnvironment[TReference, TMetadata]) (PatchedModulesWithOverridesValue[TMetadata], error) {
	remoteOverrides := e.GetModulesWithRemoteOverridesValue(&model_analysis_pb.ModulesWithRemoteOverrides_KeyBuilder{})
	localOverrides := e.GetModulesWithLocalOverridesValue(&model_analysis_pb.ModulesWithLocalOverrides_KeyBuilder{})
	if !remoteOverrides.IsSet() || !localOverrides.IsSet() {
		return PatchedModulesWithOverridesValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	moduleOverrides := remoteOverrides.Message.GetModuleOverrides()
	clientOverrides := localOverrides.Message.GetModuleNames().ToSlice()
	overrideList := make([]*model_analysis_pb.OverridesListModuleBuilder, 0, moduleOverrides.Len()+len(clientOverrides))

	// Merge sort - both lists are already sorted for caching.
	moduleOverrideIndex := 0
	for moduleOverrideIndex < moduleOverrides.Len() && len(clientOverrides) > 0 {
		moduleOverride := moduleOverrides.At(moduleOverrideIndex)
		cmp := strings.Compare(moduleOverride.GetName(), clientOverrides[0])
		switch {
		case cmp < 0:
			overrideList = append(overrideList, moduleOverrideToOverrideModule(moduleOverride)...)
			moduleOverrideIndex++
		case cmp > 0:
			overrideList = append(overrideList, (&model_analysis_pb.OverridesListModuleBuilder{}).SetName(clientOverrides[0]))
			clientOverrides = clientOverrides[1:]
		default: // Same values - use client override instead of module as its explicate to this run.
			overrideList = append(overrideList, (&model_analysis_pb.OverridesListModuleBuilder{}).SetName(clientOverrides[0]))
			clientOverrides = clientOverrides[1:]
			moduleOverrideIndex++
		}
	}

	// Add the remaining entries, only one of the two could have leftovers.
	for ; moduleOverrideIndex < moduleOverrides.Len(); moduleOverrideIndex++ {
		overrideList = append(overrideList, moduleOverrideToOverrideModule(moduleOverrides.At(moduleOverrideIndex))...)
	}
	for _, o := range clientOverrides {
		overrideList = append(overrideList, (&model_analysis_pb.OverridesListModuleBuilder{}).SetName(o))
	}

	value := &model_analysis_pb.ModulesWithOverrides_ValueBuilder{}
	value.SetOverridesList(protorecord.BuildAll(overrideList))
	return model_core.NewSimplePatchedMessage[TMetadata](value), nil
}

func moduleOverrideToOverrideModule(mo model_analysis_pb.ModuleOverrideView) []*model_analysis_pb.OverridesListModuleBuilder {
	olm := (&model_analysis_pb.OverridesListModuleBuilder{}).SetName(mo.GetName())
	switch definition := mo.GetDefinition(); definition.WhichKind() {
	case model_analysis_pb.ModuleOverride_Definition_MultipleVersions_case:
		olm.SetVersions(protorecord.NewEmbedded(definition.GetMultipleVersions().GetVersions(), noReferences))
	case model_analysis_pb.ModuleOverride_Definition_SingleVersion_case:
		if definition.GetSingleVersion().GetVersion() == "" {
			// If no version number is specified, we must
			// still go through minimal version selection to
			// determine the version to use. We should
			// therefore not treat it as a module that is
			// directly accessible.
			return nil
		}
	}
	return []*model_analysis_pb.OverridesListModuleBuilder{olm}
}
