package analysis

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"bonanza.build/pkg/dotbazel"
	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_fetch_pb "bonanza.build/pkg/proto/model/fetch"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

type parseLocalModuleDotBazelEnvironment[TReference object.BasicReference] interface {
	FileAccessParametersObjectGetter[TReference]
	FilePropertiesValueGetter[TReference]
}

func (*baseComputer[TReference, TMetadata]) parseLocalModuleInstanceModuleDotBazel(ctx context.Context, moduleInstance label.ModuleInstance, e parseLocalModuleDotBazelEnvironment[TReference], handler dotbazel.RootHandler) error {
	// Load a file that we know exists in storage already.
	moduleFileProperties := e.GetFilePropertiesValue((&model_analysis_pb.FileProperties_KeyBuilder{}).
		SetCanonicalRepo(moduleInstance.String()).
		SetPath(dotbazel.ModuleFilename))
	if !moduleFileProperties.IsSet() {
		return evaluation.ErrMissingDependency
	}
	exists := moduleFileProperties.Message.GetExists()
	if !exists.IsSet() {
		return fmt.Errorf("file %#v does not exist", dotbazel.ModuleTargetName.String())
	}

	return parseModuleDotBazel(
		ctx,
		model_core.Nested(moduleFileProperties, moduleFileProperties.Message.GetExists().GetContents()),
		moduleInstance,
		e,
		handler,
	)
}

type parseActiveModuleDotBazelEnvironment[TReference object.BasicReference] interface {
	FileAccessParametersObjectGetter[TReference]
	ModuleDotBazelContentsValueGetter[TReference]
}

func (*baseComputer[TReference, TMetadata]) parseActiveModuleInstanceModuleDotBazel(ctx context.Context, moduleInstance label.ModuleInstance, e parseActiveModuleDotBazelEnvironment[TReference], handler dotbazel.RootHandler) error {
	// This module file might have to be loaded.
	moduleFileContentsValue := e.GetModuleDotBazelContentsValue((&model_analysis_pb.ModuleDotBazelContents_KeyBuilder{}).
		SetModuleInstance(moduleInstance.String()))
	if !moduleFileContentsValue.IsSet() {
		return evaluation.ErrMissingDependency
	}
	return parseModuleDotBazel(
		ctx,
		model_core.Nested(moduleFileContentsValue, moduleFileContentsValue.Message.GetContents()),
		moduleInstance,
		e,
		handler,
	)
}

var bazelToolsModule = util.Must(label.NewModule("bazel_tools"))

func parseModuleDotBazel[TReference object.BasicReference](ctx context.Context, moduleContentsMsg model_core.Message[model_filesystem_pb.FileContentsView, TReference], moduleInstance label.ModuleInstance, e FileAccessParametersObjectGetter[TReference], handler dotbazel.RootHandler) error {
	fileReader, gotFileReader := e.GetFileAccessParametersObject(&model_analysis_pb.FileAccessParameters_KeyBuilder{})
	if !gotFileReader {
		return evaluation.ErrMissingDependency
	}

	moduleTarget := moduleInstance.GetBareCanonicalRepo().GetRootPackage().AppendTargetName(dotbazel.ModuleTargetName)
	moduleFileContentsEntry, err := model_filesystem.NewFileContentsEntry(
		moduleContentsMsg,
	)
	if err != nil {
		return fmt.Errorf("invalid file contents entry for file %#v: %w", moduleTarget.String(), err)
	}
	moduleFileContents, err := fileReader.FileReadAll(ctx, moduleFileContentsEntry, 1<<20)
	if err != nil {
		return err
	}

	return parseModuleDotBazelData(string(moduleFileContents), moduleInstance, handler)
}

// parseModuleDotBazelData parses the contents of a MODULE.bazel file,
// forwarding all declarations to the provided handler. As every module
// other than "bazel_tools" implicitly depends on "bazel_tools", a call
// to bazel_dep() for it is reported to the handler as well. This
// ensures that @bazel_tools//... works, and that dependencies of
// "bazel_tools" take part in version selection.
func parseModuleDotBazelData(moduleFileContents string, moduleInstance label.ModuleInstance, handler dotbazel.RootHandler) error {
	if err := dotbazel.ParseModule(
		moduleFileContents,
		moduleInstance.GetBareCanonicalRepo().GetRootPackage().AppendTargetName(dotbazel.ModuleTargetName),
		nil,
		handler,
	); err != nil {
		return err
	}

	if moduleInstance.GetModule() != bazelToolsModule {
		bazelToolsRepo := bazelToolsModule.ToApparentRepo()
		if err := handler.BazelDep(
			bazelToolsModule,
			/* version = */ nil,
			&bazelToolsRepo,
			/* devDependency = */ false,
		); err != nil {
			return err
		}
	}
	return nil
}

type visitModuleDotBazelFilesBreadthFirstEnvironment[TReference object.BasicReference] interface {
	parseActiveModuleDotBazelEnvironment[TReference]

	FileAccessParametersObjectGetter[TReference]
	ModulesWithMultipleVersionsObjectGetter
	RootModuleValueGetter[TReference]
}

type dependencyQueueingModuleDotBazelHandler struct {
	dotbazel.ChildHandler

	modulesWithMultipleVersions map[label.Module]OverrideVersions
	moduleInstancesToCheck      *[]label.ModuleInstance
	moduleInstancesSeen         map[label.ModuleInstance]struct{}
	ignoreDevDependencies       bool
}

func (h *dependencyQueueingModuleDotBazelHandler) BazelDep(name label.Module, version *label.ModuleVersion, repoName *label.ApparentRepo, devDependency bool) error {
	if devDependency && h.ignoreDevDependencies {
		return nil
	}
	if repoName == nil {
		// bazel_dep(repo_name = None). Such dependencies only
		// have an effect if the module is already part of
		// the dependency graph by other means, in which case
		// it will be visited through those.
		return nil
	}

	var moduleInstance label.ModuleInstance
	overrideVersions, ok := h.modulesWithMultipleVersions[name]
	if ok {
		v, err := overrideVersions.LookupNearestVersion(version)
		if err != nil {
			return fmt.Errorf("invalid dependency of module %#v: %w", name.String(), err)
		}
		moduleInstance = name.ToModuleInstance(&v)
	} else {
		moduleInstance = name.ToModuleInstance(nil)
	}

	if _, ok := h.moduleInstancesSeen[moduleInstance]; !ok {
		*h.moduleInstancesToCheck = append(*h.moduleInstancesToCheck, moduleInstance)
		h.moduleInstancesSeen[moduleInstance] = struct{}{}
	}

	return h.ChildHandler.BazelDep(name, version, repoName, devDependency)
}

func (c *baseComputer[TReference, TMetadata]) visitModuleDotBazelFilesBreadthFirst(
	ctx context.Context,
	e visitModuleDotBazelFilesBreadthFirstEnvironment[TReference],
	createHandler func(moduleInstance label.ModuleInstance, ignoreDevDependencies bool) dotbazel.ChildHandler,
) error {
	rootModuleValue := e.GetRootModuleValue(&model_analysis_pb.RootModule_KeyBuilder{})
	modulesWithMultipleVersions, gotModulesWithMultipleVersions := e.GetModulesWithMultipleVersionsObject(&model_analysis_pb.ModulesWithMultipleVersions_KeyBuilder{})
	if !rootModuleValue.IsSet() || !gotModulesWithMultipleVersions {
		return evaluation.ErrMissingDependency
	}

	// The root module is the starting point of our traversal.
	rootModuleName, err := label.NewModule(rootModuleValue.Message.GetRootModuleName())
	if err != nil {
		return err
	}
	rootModuleInstance := rootModuleName.ToModuleInstance(nil)
	moduleInstancesToCheck := []label.ModuleInstance{rootModuleInstance}
	moduleInstancesSeen := map[label.ModuleInstance]struct{}{
		rootModuleInstance: {},
	}
	ignoreDevDependencies := rootModuleValue.Message.GetIgnoreRootModuleDevDependencies()

	var finalErr error
	for len(moduleInstancesToCheck) > 0 {
		moduleInstance := moduleInstancesToCheck[0]
		moduleInstancesToCheck = moduleInstancesToCheck[1:]

		if err := c.parseActiveModuleInstanceModuleDotBazel(
			ctx,
			moduleInstance,
			e,
			dotbazel.NewOverrideIgnoringRootHandler(&dependencyQueueingModuleDotBazelHandler{
				ChildHandler:                createHandler(moduleInstance, ignoreDevDependencies),
				modulesWithMultipleVersions: modulesWithMultipleVersions,
				moduleInstancesToCheck:      &moduleInstancesToCheck,
				moduleInstancesSeen:         moduleInstancesSeen,
				ignoreDevDependencies:       ignoreDevDependencies,
			}),
		); err != nil {
			// Continue iteration if we have missing
			// dependency errors, so that we compute these
			// aggressively.
			if !errors.Is(err, evaluation.ErrMissingDependency) {
				return err
			}
			finalErr = err
		}

		ignoreDevDependencies = true
	}
	return finalErr
}

func (baseComputer[TReference, TMetadata]) ComputeModuleDotBazelContentsValue(ctx context.Context, key model_analysis_pb.ModuleDotBazelContents_KeyView, e ModuleDotBazelContentsEnvironment[TReference, TMetadata]) (PatchedModuleDotBazelContentsValue[TMetadata], error) {
	moduleInstance, err := label.NewModuleInstance(key.GetModuleInstance())
	if err != nil {
		return PatchedModuleDotBazelContentsValue[TMetadata]{}, fmt.Errorf("invalid module instance: %w", err)
	}

	canonicalRepo := moduleInstance.GetBareCanonicalRepo()
	expectedName := moduleInstance.GetModule()
	expectedNameStr := expectedName.String()
	expectedVersion, hasVersion := moduleInstance.GetModuleVersion()

	// Check to see if there is an override for this module, and if it has been loaded.
	moduleOverrides := e.GetModulesWithOverridesValue(&model_analysis_pb.ModulesWithOverrides_KeyBuilder{})
	if !moduleOverrides.IsSet() {
		return PatchedModuleDotBazelContentsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	overrideList := moduleOverrides.Message.GetOverridesList()
	if _, found := sort.Find(
		overrideList.Len(),
		func(i int) int {
			return strings.Compare(expectedNameStr, overrideList.At(i).GetName())
		},
	); found { // Override found.
		// Access the MODULE.bazel file that is part of the module's sources.
		filePropertiesValue := e.GetFilePropertiesValue((&model_analysis_pb.FileProperties_KeyBuilder{}).
			SetCanonicalRepo(canonicalRepo.String()).
			SetPath(dotbazel.ModuleFilename))
		if !filePropertiesValue.IsSet() {
			return PatchedModuleDotBazelContentsValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		fileContents := model_core.Patch(e, model_core.Nested(filePropertiesValue, filePropertiesValue.Message.GetExists().GetContents()))
		return model_core.NewPatchedMessage(
			(&model_analysis_pb.ModuleDotBazelContents_ValueBuilder{}).SetContents(fileContents.Message),
			fileContents.Patcher,
		), nil
	}

	// See if the module instance is one of the resolved modules
	// that was downloaded from Bazel Central Registry. If so, we
	// prefer using the MODULE.bazel file that was downloaded
	// separately instead of the one contained in the module's
	// source archive. This prevents us from downloading and
	// extracting modules that are otherwise unused by the build.
	finalBuildListValue := e.GetModuleFinalBuildListValue(&model_analysis_pb.ModuleFinalBuildList_KeyBuilder{})
	if !finalBuildListValue.IsSet() {
		return PatchedModuleDotBazelContentsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	buildList := finalBuildListValue.Message.GetBuildList()
	if i, ok := sort.Find(
		buildList.Len(),
		func(i int) int {
			module := buildList.At(i)
			if cmp := strings.Compare(expectedNameStr, module.GetName()); cmp != 0 {
				return cmp
			}
			if hasVersion {
				if version, err := label.NewModuleVersion(module.GetDefinition().GetVersion()); err == nil {
					if cmp := expectedVersion.Compare(version); cmp != 0 {
						return cmp
					}
				}
			}
			return 0
		},
	); ok {
		foundModule := buildList.At(i)
		foundVersion, err := label.NewModuleVersion(foundModule.GetDefinition().GetVersion())
		if err != nil {
			return PatchedModuleDotBazelContentsValue[TMetadata]{}, fmt.Errorf("invalid version %#v for module %#v: %w", foundModule.GetDefinition().GetVersion(), foundModule.GetName(), err)
		}
		if !hasVersion || expectedVersion.Compare(foundVersion) == 0 {
			moduleFileURL, err := getModuleDotBazelURL(foundModule.GetDefinition().GetRegistryUrl(), expectedName, foundVersion)
			if err != nil {
				return PatchedModuleDotBazelContentsValue[TMetadata]{}, fmt.Errorf("failed to construct URL for module %s with version %s in registry %#v: %w", foundModule.GetName(), foundModule.GetDefinition().GetVersion(), foundModule.GetDefinition().GetRegistryUrl(), err)
			}

			fileContentsValue := e.GetHTTPFileContentsValue(
				(&model_analysis_pb.HttpFileContents_KeyBuilder{}).
					SetFetchOptions((&model_analysis_pb.HttpFetchOptionsBuilder{}).
						SetTarget((&model_fetch_pb.TargetBuilder{}).
							SetUrls(protorecord.BuildRepeatedString(moduleFileURL)).Build()).Build()),
			)
			if !fileContentsValue.IsSet() {
				return PatchedModuleDotBazelContentsValue[TMetadata]{}, evaluation.ErrMissingDependency
			}
			fileContentsValueExists := fileContentsValue.Message.GetExists()
			if !fileContentsValueExists.IsSet() {
				return PatchedModuleDotBazelContentsValue[TMetadata]{}, fmt.Errorf("file at URL %#v does not exist", moduleFileURL)
			}
			fileContents := model_core.Patch(e, model_core.Nested(fileContentsValue, fileContentsValue.Message.GetExists().GetContents()))
			return model_core.NewPatchedMessage(
				(&model_analysis_pb.ModuleDotBazelContents_ValueBuilder{}).SetContents(fileContents.Message),
				fileContents.Patcher,
			), nil
		}
	}

	return PatchedModuleDotBazelContentsValue[TMetadata]{}, errors.New("unknown module")
}
