package analysis

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"bonanza.build/pkg/dotbazel"
	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
)

type bazelModuleTag struct {
	tagClass        model_starlark_pb.TagClassView
	isDevDependency bool
	attrs           []eval.Value
}

var (
	_ eval.HasAttrs = bazelModuleTag{}
	_ eval.Value    = bazelModuleTag{}
)

// Repr writes the representation of the value.
func (bazelModuleTag) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<bazel_module_tag>")
	return nil
}

func (bazelModuleTag) Type() string {
	return "bazel_module_tag"
}

func (bazelModuleTag) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (t bazelModuleTag) Attr(thread *eval.Thread, name string) (eval.Value, error) {
	attrs := t.tagClass.GetAttrs()
	if index, ok := sort.Find(
		attrs.Len(),
		func(i int) int { return strings.Compare(name, attrs.At(i).GetName()) },
	); ok {
		return t.attrs[index], nil
	}
	return nil, eval.NoSuchAttrError{Value: t, Name: name}
}

func (t bazelModuleTag) AttrNames(*eval.Thread) ([]string, error) {
	attrs := t.tagClass.GetAttrs()
	attrNames := make([]string, 0, attrs.Len())
	for attr := range attrs.Values() {
		attrNames = append(attrNames, attr.GetName())
	}
	return attrNames, nil
}

type useRepoRuleCapturingModuleDotBazelHandler[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	labelResolver         label.Resolver
	moduleRepo            label.CanonicalRepo
	ignoreDevDependencies bool
	valueEncodingOptions  *model_starlark.ValueEncodingOptions[TReference, TMetadata]

	repos map[string]model_core.PatchedMessage[*model_starlark_pb.RepoBuilder, TMetadata]
}

func (useRepoRuleCapturingModuleDotBazelHandler[TReference, TMetadata]) BazelDep(name label.Module, version *label.ModuleVersion, repoName *label.ApparentRepo, devDependency bool) error {
	return nil
}

func (useRepoRuleCapturingModuleDotBazelHandler[TReference, TMetadata]) FlagAlias(name string, starlarkFlag label.ApparentLabel) error {
	return nil
}

func (useRepoRuleCapturingModuleDotBazelHandler[TReference, TMetadata]) Module(name label.Module, repoName label.ApparentRepo, bazelCompatibility []string) error {
	return nil
}

func (useRepoRuleCapturingModuleDotBazelHandler[TReference, TMetadata]) RegisterExecutionPlatforms(platformTargetPatterns []label.ApparentTargetPattern, devDependency bool) error {
	return nil
}

func (useRepoRuleCapturingModuleDotBazelHandler[TReference, TMetadata]) RegisterToolchains(toolchainTargetPatterns []label.ApparentTargetPattern, devDependency bool) error {
	return nil
}

func (useRepoRuleCapturingModuleDotBazelHandler[TReference, TMetadata]) UseExtension(extensionBzlFile label.ApparentLabel, extensionName label.StarlarkIdentifier, devDependency, isolate bool) (dotbazel.ModuleExtensionProxy, error) {
	return dotbazel.NullModuleExtensionProxy, nil
}

func (h *useRepoRuleCapturingModuleDotBazelHandler[TReference, TMetadata]) UseRepoRule(repoRuleBzlFile label.ApparentLabel, repoRuleName label.StarlarkIdentifier) (dotbazel.RepoRuleProxy, error) {
	return func(thread *eval.Thread, name label.ApparentRepo, devDependency bool, attrs map[string]eval.Value) error {
		if devDependency && h.ignoreDevDependencies {
			return nil
		}

		canonicalRepoRuleBzlFile, err := label.Canonicalize(h.labelResolver, h.moduleRepo, repoRuleBzlFile)
		if err != nil {
			return err
		}

		attrValuesBuilder, err := model_starlark.EncodeStructFields(thread, attrs, h.valueEncodingOptions)
		if err != nil {
			return err
		}

		nameStr := name.String()
		if _, ok := h.repos[nameStr]; ok {
			attrValuesBuilder.Discard()
			return fmt.Errorf("multiple repos declared with name %#v", nameStr)
		}
		h.repos[nameStr] = model_core.NewPatchedMessage(
			(&model_starlark_pb.RepoBuilder{}).
				SetName(nameStr).
				SetDefinition((&model_starlark_pb.Repo_DefinitionBuilder{}).
					SetRepositoryRuleIdentifier(canonicalRepoRuleBzlFile.AppendStarlarkIdentifier(repoRuleName).String()).
					SetAttrValues(attrValuesBuilder.Message.Build()).Build()),
			attrValuesBuilder.Patcher,
		)
		return nil
	}, nil
}

func (c *baseComputer[TReference, TMetadata]) ComputeModuleExtensionReposValue(ctx context.Context, key model_analysis_pb.ModuleExtensionRepos_KeyView, e ModuleExtensionReposEnvironment[TReference, TMetadata]) (PatchedModuleExtensionReposValue[TMetadata], error) {
	analysisEncoders, gotAnalysisEncoders := getAnalysisEncoders(e)
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)

	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return PatchedModuleExtensionReposValue[TMetadata]{}, err
	}

	// Store all repos in a B-tree.

	if !gotAnalysisEncoders {
		return PatchedModuleExtensionReposValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	treeBuilder := btree.NewBuilder(
		ctx,
		c.btreeOptions(e, analysisEncoders),
		btree.Summarizer[model_starlark_pb.RepoView, model_analysis_pb.RepoListSummaryView, string](repoListSummarizer),
	)
	defer treeBuilder.Discard()

	// Repos that are declared, but not yet added to the B-tree.
	// These need to be discarded if evaluation fails.
	repos := map[string]model_core.PatchedMessage[*model_starlark_pb.RepoBuilder, TMetadata]{}
	defer func() {
		for _, repo := range repos {
			repo.Discard()
		}
	}()

	moduleExtension, err := label.NewModuleExtension(key.GetModuleExtension())
	if err != nil {
		return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("invalid module extension: %w", err)
	}

	if !gotStarlarkValueEncoders {
		return PatchedModuleExtensionReposValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	valueReaders := &starlarkValueEncoders.Readers
	if moduleExtension.IsRepoRules() {
		// A fictive module extension is used to hold all repos
		// declared using use_repo_rule() in MODULE.bazel. Instead of attempting to invoke an
		// actual module extension, gather repos from the
		// MODULE.bazel file.
		rootModuleValue := e.GetRootModuleValue(&model_analysis_pb.RootModule_KeyBuilder{})
		if !rootModuleValue.IsSet() {
			return PatchedModuleExtensionReposValue[TMetadata]{}, evaluation.ErrMissingDependency
		}

		moduleInstance := moduleExtension.GetModuleInstance()
		moduleRepo := moduleInstance.GetBareCanonicalRepo()
		handler := useRepoRuleCapturingModuleDotBazelHandler[TReference, TMetadata]{
			labelResolver: newLabelResolver(e),
			moduleRepo:    moduleRepo,
			ignoreDevDependencies: rootModuleValue.Message.GetIgnoreRootModuleDevDependencies() ||
				moduleInstance.GetModule().String() != rootModuleValue.Message.GetRootModuleName(),
			valueEncodingOptions: valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil),
			repos:                repos,
		}

		if err := c.parseActiveModuleInstanceModuleDotBazel(
			ctx,
			moduleInstance,
			e,
			dotbazel.NewOverrideIgnoringRootHandler(&handler),
		); err != nil {
			return PatchedModuleExtensionReposValue[TMetadata]{}, err
		}
	} else {
		actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
		allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
		repoEnvironment := e.GetRepoEnvironmentValue(&model_analysis_pb.RepoEnvironment_KeyBuilder{})
		repoPlatform := e.GetRegisteredRepoPlatformValue(&model_analysis_pb.RegisteredRepoPlatform_KeyBuilder{})
		if !gotActionEncoders || !allBuiltinsModulesNames.IsSet() || !repoEnvironment.IsSet() || !repoPlatform.IsSet() {
			return PatchedModuleExtensionReposValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		repoEnvironmentVariables, err := getRepoEnvironmentVariables(ctx, actionEncoders.Readers.CommandEnvironmentVariableList, repoEnvironment)
		if err != nil {
			return PatchedModuleExtensionReposValue[TMetadata]{}, err
		}

		// Resolve the module extension object that was declared within
		// Starlark code.
		usedModuleExtensionValue := e.GetUsedModuleExtensionValue((&model_analysis_pb.UsedModuleExtension_KeyBuilder{}).
			SetModuleExtension(moduleExtension.String()))
		if !usedModuleExtensionValue.IsSet() {
			return PatchedModuleExtensionReposValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		usedModuleExtension := usedModuleExtensionValue.Message.GetModuleExtension()

		moduleExtensionIdentifierStr := usedModuleExtension.GetIdentifier()
		moduleExtensionIdentifier, err := label.NewCanonicalStarlarkIdentifier(moduleExtensionIdentifierStr)
		if err != nil {
			return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("invalid module extension identifier %#v: %w", moduleExtensionIdentifierStr, err)
		}
		moduleExtensionDefinitionValue := e.GetCompiledBzlFileGlobalValue((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).
			SetIdentifier(moduleExtensionIdentifier.String()))
		if !moduleExtensionDefinitionValue.IsSet() {
			return PatchedModuleExtensionReposValue[TMetadata]{}, evaluation.ErrMissingDependency
		}
		global := moduleExtensionDefinitionValue.Message.GetGlobal()
		if global.WhichKind() != model_starlark_pb.Value_ModuleExtension_case {
			return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("%#v is not a module extension", moduleExtensionIdentifier.String())
		}
		moduleExtensionDefinition := global.GetModuleExtension()

		thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, allBuiltinsModulesNames.Message.GetBuiltinsModuleNames().ToSlice())
		if err != nil {
			return PatchedModuleExtensionReposValue[TMetadata]{}, err
		}

		// Decode tags declared in all MODULE.bazel files belonging to
		// this module extension.
		moduleExtensionUsers := usedModuleExtension.GetUsers()
		modules := make([]eval.Value, 0, moduleExtensionUsers.Len())
		tagClassAttrTypes := make([][]model_starlark.AttrType[TReference, TMetadata], moduleExtensionDefinition.GetTagClasses().Len())
		tagClassAttrDefaults := make([][]eval.Value, moduleExtensionDefinition.GetTagClasses().Len())
		for user := range moduleExtensionUsers.Values() {
			moduleInstance, err := label.NewModuleInstance(user.GetModuleInstance())
			if err != nil {
				return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("invalid module instance %#v: %w", user.GetModuleInstance(), err)
			}
			versionStr := ""
			if v, ok := moduleInstance.GetModuleVersion(); ok {
				versionStr = v.String()
			}

			usedTagClasses := user.GetTagClasses()
			usedTagClassesIndex := 0
			tagClasses := map[string]any{}
			for tagClassIndex, tagClass := range moduleExtensionDefinition.GetTagClasses().All() {
				tagClassDefinition := tagClass.GetTagClass()
				tagClassAttrs := tagClassDefinition.GetAttrs()

				var tags []eval.Value
				if usedTagClassesIndex < usedTagClasses.Len() && usedTagClasses.At(usedTagClassesIndex).GetName() == tagClass.GetName() {
					declaredTags := usedTagClasses.At(usedTagClassesIndex).GetTags()
					tags = make([]eval.Value, 0, declaredTags.Len())
					for declaredTag := range declaredTags.Values() {
						var errIter error
						declaredAttrs := maps.Collect(
							model_starlark.AllStructFields(
								ctx,
								valueReaders.ListView,
								model_core.Nested(usedModuleExtensionValue, declaredTag.GetAttrs()),
								&errIter,
							),
						)
						if errIter != nil {
							return PatchedModuleExtensionReposValue[TMetadata]{}, errIter
						}

						attrs := make([]eval.Value, 0, tagClassAttrs.Len())
						for attrIndex, attr := range tagClassAttrs.All() {
							if declaredValue, ok := declaredAttrs[attr.GetName()]; ok {
								value, err := model_starlark.DecodeValue[TReference, TMetadata](
									thread, declaredValue,
									/* currentIdentifier = */ nil,
								)
								if err != nil {
									return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("failed to decode value of attribute %#v of tag class %#v declared by module instance %#v", attr.GetName(), tagClass.GetName(), moduleInstance.String())
								}

								if len(tagClassAttrTypes[tagClassIndex]) != tagClassAttrs.Len() {
									tagClassAttrTypes[tagClassIndex] = make([]model_starlark.AttrType[TReference, TMetadata], tagClassAttrs.Len())
								}
								attrType := &tagClassAttrTypes[tagClassIndex][attrIndex]
								if *attrType == nil {
									// First time we see this tag class be
									// invoked with a value for this
									// attribute. Determine the attribute
									// type, so that the provided value can be
									// canonicalized.
									*attrType, err = model_starlark.DecodeAttrType[TReference, TMetadata](model_core.Nested(moduleExtensionDefinitionValue, attr.GetAttr()))
									if err != nil {
										return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("failed to decode type of attribute %#v of tag class %#v", attr.GetName(), tagClass.GetName())
									}
								}

								canonicalValue, err := (*attrType).GetCanonicalizer(
									moduleInstance.GetBareCanonicalRepo().GetRootPackage(),
								).Canonicalize(thread, value)
								if err != nil {
									return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("failed to canonicalize value of attribute %#v of tag class %#v declared by module instance %#v: %w", attr.GetName(), tagClass.GetName(), moduleInstance.String(), err)
								}
								attrs = append(attrs, canonicalValue)

								delete(declaredAttrs, attr.GetName())
							} else if encodedDefaultValue := attr.GetAttr().GetDefault(); encodedDefaultValue.IsSet() {
								// Tag didn't provide the attribute.
								// Use the default value.
								if len(tagClassAttrDefaults[tagClassIndex]) != tagClassAttrs.Len() {
									tagClassAttrDefaults[tagClassIndex] = make([]eval.Value, tagClassAttrs.Len())
								}
								defaultValue := &tagClassAttrDefaults[tagClassIndex][attrIndex]
								if *defaultValue == nil {
									// First time we see this tag class be
									// invoked without a value for this
									// attribute. Decode the default value.
									*defaultValue, err = model_starlark.DecodeValue[TReference, TMetadata](
										thread, model_core.Nested(moduleExtensionDefinitionValue, encodedDefaultValue),
										/* currentIdentifier = */ nil,
									)
									if err != nil {
										return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("failed to decode default value of attribute %#v of tag class %#v", attr.GetName(), tagClass.GetName())
									}
								}
								attrs = append(attrs, *defaultValue)
							} else {
								return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("module instance %#v declares tag of class %#v with missing attribute %#v", moduleInstance.String(), tagClass.GetName(), attr.GetName())
							}
						}
						if len(declaredAttrs) > 0 {
							return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf(
								"module instance %#v declares tag of class %#v with unknown attribute %#v",
								moduleInstance.String(),
								tagClass.GetName(),
								slices.Min(slices.Collect(maps.Keys(declaredAttrs))),
							)
						}

						tags = append(tags, bazelModuleTag{
							tagClass:        tagClassDefinition,
							isDevDependency: declaredTag.GetIsDevDependency(),
							attrs:           attrs,
						})
					}

					usedTagClassesIndex++
				}
				tagClasses[tagClass.GetName()] = eval.NewImmutableList(tags)
			}
			if usedTagClassesIndex < usedTagClasses.Len() {
				return PatchedModuleExtensionReposValue[TMetadata]{}, fmt.Errorf("module instance %#v uses unknown tag class %#v", moduleInstance.String(), usedTagClasses.At(usedTagClassesIndex).GetName())
			}

			modules = append(modules, model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
				"is_root": eval.Bool(user.GetIsRoot()),
				"name":    eval.String(moduleInstance.GetModule().String()),
				"tags":    model_starlark.NewStructFromDict[TReference, TMetadata](nil, tagClasses),
				"version": eval.String(versionStr),
			}))
		}

		// Call into the implementation function to obtain a set of
		// repos declared by this module extension.
		thread.SetLocal(model_starlark.CanonicalPackageKey, moduleExtension.GetModuleInstance().GetBareCanonicalRepo().GetRootPackage())
		thread.SetLocal(model_starlark.ValueEncodingOptionsKey, valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil))

		repoRegistrar := model_starlark.NewRepoRegistrar(repos)
		thread.SetLocal(model_starlark.RepoRegistrarKey, repoRegistrar)
		thread.SetLocal(model_starlark.ExistingRulesResolverKey, moduleExtensionExistingRulesResolver[TReference]{})

		identifierGenerator, err := c.getReferenceEqualIdentifierGeneratorForKey(keyMessageTypeModuleExtensionRepos, key.Raw())
		if err != nil {
			return PatchedModuleExtensionReposValue[TMetadata]{}, err
		}
		thread.SetLocal(model_starlark.ReferenceEqualIdentifierGeneratorKey, identifierGenerator)

		moduleContext, err := c.newModuleOrRepositoryContext(ctx, e, []path.Component{
			path.MustNewComponent("modextwd"),
			path.MustNewComponent(moduleExtension.String()),
		})
		if err != nil {
			return PatchedModuleExtensionReposValue[TMetadata]{}, err
		}
		defer moduleContext.release()

		repositoryOS, err := newRepositoryOS[TReference, TMetadata](thread, repoPlatform.Message, repoEnvironmentVariables)
		if err != nil {
			return PatchedModuleExtensionReposValue[TMetadata]{}, err
		}
		moduleCtx := model_starlark.NewStructFromDict[TReference, TMetadata](nil, map[string]any{
			// Fields shared with repository_ctx.
			"download":                           eval.NewBuiltin("module_ctx.download", moduleContext.doDownload),
			"download_and_extract":               eval.NewBuiltin("module_ctx.download_and_extract", moduleContext.doDownloadAndExtract),
			"execute":                            eval.NewBuiltin("module_ctx.execute", moduleContext.doExecute),
			"extract":                            eval.NewBuiltin("module_ctx.extract", moduleContext.doExtract),
			"file":                               eval.NewBuiltin("module_ctx.file", moduleContext.doFile),
			"getenv":                             eval.NewBuiltin("module_ctx.getenv", moduleContext.doGetenv),
			"os":                                 repositoryOS,
			"path":                               eval.NewBuiltin("module_ctx.path", moduleContext.doPath),
			"read":                               eval.NewBuiltin("module_ctx.read", moduleContext.doRead),
			"report_progress":                    eval.NewBuiltin("module_ctx.report_progress", moduleContext.doReportProgress),
			"root_module_has_non_dev_dependency": eval.Bool(usedModuleExtension.GetRootModuleHasNonDevDependency()),
			"watch":                              eval.NewBuiltin("module_ctx.watch", moduleContext.doWatch),
			"which":                              eval.NewBuiltin("module_ctx.which", moduleContext.doWhich),

			// Fields specific to module_ctx.
			//
			// Facts are persisted by Bazel in the lockfile
			// across executions. Bonanza has no lockfile,
			// so there are never any facts from a previous
			// execution.
			//
			// TODO: Revisit this if we ever add support for
			// MODULE.bazel.lock.
			"facts": eval.NewDict(),
			"extension_metadata": eval.NewBuiltin(
				"module_ctx.extension_metadata",
				func(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
					// TODO: Properly implement this function.
					return eval.None, nil
				},
			),
			"is_dev_dependency": eval.NewBuiltin(
				"module_ctx.is_dev_dependency",
				func(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
					var tag bazelModuleTag
					if err := eval.UnpackArgs(
						thread, b.Name(), args,
						"tag", unpack.Bind(&tag, unpack.Type[bazelModuleTag]("bazel_module_tag")),
					); err != nil {
						return nil, err
					}
					return eval.Bool(tag.isDevDependency), nil
				},
			),
			"modules": eval.NewImmutableList(modules),
		})

		// TODO: Capture extension_metadata.
		_, err = eval.Call(thread, model_starlark.DecodeFunction[TReference, TMetadata](model_core.Nested(moduleExtensionDefinitionValue, moduleExtensionDefinition.GetImplementation())), eval.Args{Positional: /* args = */ []eval.Value{moduleCtx}, Named: /* kwargs = */ nil})
		if err != nil {
			return PatchedModuleExtensionReposValue[TMetadata]{}, formatStarlarkError(err)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(repos)) {
		repo := repos[name]
		delete(repos, name)
		if err := treeBuilder.PushLeaf(
			model_core.NewPatchedMessage(repo.Message.Build(), repo.Patcher),
			name,
		); err != nil {
			return PatchedModuleExtensionReposValue[TMetadata]{}, err
		}
	}

	reposList, err := treeBuilder.FinalizeList()
	if err != nil {
		return PatchedModuleExtensionReposValue[TMetadata]{}, err
	}

	value := (&model_analysis_pb.ModuleExtensionRepos_ValueBuilder{}).SetRepos(btree.BuildAll(reposList.Message))
	return model_core.NewPatchedMessage(
		value,
		reposList.Patcher,
	), nil
}

// repoListSummarizer is the summarizer of B-trees of type
// ModuleExtensionRepos.Value.RepoNode, whose parent nodes hold the name
// of the first repo contained in them.
var repoListSummarizer = btree.FirstKeySummarizer[model_starlark_pb.RepoView, model_analysis_pb.RepoListSummaryView, string]{
	LeafKey:   model_starlark_pb.RepoView.GetName,
	ParentKey: model_analysis_pb.RepoListSummaryView.GetFirstName,
	BuildKey: func(firstName string) protorecord.Built[model_analysis_pb.RepoListSummaryView] {
		return (&model_analysis_pb.RepoListSummaryBuilder{}).SetFirstName(firstName).Build()
	},
}

// moduleExtensionExistingRulesResolver is the ExistingRulesResolver
// that is used by module extensions.
//
// Bazel lets native.existing_rule() and native.existing_rules() return
// the repos that a module extension declared so far. This is a leftover
// from WORKSPACE, where helpers like maybe() used it to declare repos
// conditionally. As each module extension has its own namespace of
// repos, act as if no repos have been declared.
type moduleExtensionExistingRulesResolver[TReference any] struct{}

func (moduleExtensionExistingRulesResolver[TReference]) LookupExistingRule(targetName label.TargetName) (model_core.Message[model_starlark_pb.Target_DefinitionView, TReference], error) {
	return model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]{}, nil
}

func (moduleExtensionExistingRulesResolver[TReference]) ForEachExistingRule(yield func(targetName label.TargetName, definition model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]) error) error {
	return nil
}

func (moduleExtensionExistingRulesResolver[TReference]) GetTestSuiteTestReader() model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.TestSuite_TestNodeView]] {
	return nil
}
