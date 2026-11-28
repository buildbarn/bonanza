package starlark

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/inlinedtree"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"
)

type registeredMacroInstance[TMetadata model_core.ReferenceMetadata] struct {
	definition model_core.PatchedMessage[protorecord.Built[model_starlark_pb.MacroInstance_DefinitionView], TMetadata]
	finalizer  model_starlark_pb.MacroInstance_Finalizer
}

type registeredMacroExpansionContext[TMetadata model_core.ReferenceMetadata] struct {
	context    model_core.PatchedMessage[*model_starlark_pb.MacroExpansionContextBuilder, TMetadata]
	definition *model_starlark_pb.MacroExpansionContext_DefinitionBuilder
	finalizer  model_starlark_pb.MacroInstance_Finalizer
}

// TargetRegistrar can be called into by functions like alias(),
// exports_files(), label_flag(), label_setting(), package_group() and
// invocations of rules and symbolic macros to register any targets and
// macro instances in the current package, or in the current macro
// instance.
type TargetRegistrar[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	// Immutable fields.
	context            context.Context
	encoder            model_encoding.DeterministicBinaryEncoder
	inlinedTreeOptions inlinedtree.Options
	objectManager      model_core.ObjectManager[TReference, TMetadata]
	macro              *registrarMacro[TReference]

	// The value of "visibility" arguments that are omitted, which
	// is equivalent to setting them to None.
	omittedVisibility visibilityArgument[TReference, TMetadata]

	// Mutable fields.
	defaultInheritableAttrs    model_core.Message[model_starlark_pb.InheritableAttrsView, TReference]
	setDefaultInheritableAttrs bool
	targets                    map[string]registeredTarget[TMetadata]
	macroInstances             map[string]registeredMacroInstance[TMetadata]
	macroExpansionContexts     map[string]registeredMacroExpansionContext[TMetadata]
}

// registrarMacro contains the properties of the macro instance whose
// implementation function is being invoked, if targets are registered
// from within a symbolic macro.
type registrarMacro[TReference any] struct {
	name              string
	definitionPackage pg_label.CanonicalPackage

	// The visibility of the macro instance, which is provided to
	// the implementation function as an opaque MacroVisibility
	// value.
	visibility model_core.Message[model_starlark_pb.PackageGroupView, TReference]

	// Names of targets that the macro instance may not declare, as
	// they are declared outside of the macro instance. These are
	// relative to the name of the macro instance, and sorted.
	forbiddenTargetNameSuffixes []string

	// Whether the macro instance is a finalizer, or is declared
	// while expanding a finalizer. This determines whether macro
	// instances declared by it are marked as CALLED_BY_FINALIZER.
	finalizer model_starlark_pb.MacroInstance_Finalizer
}

// NewTargetRegistrar creates a TargetRegistrar that at the time of
// creation contains no targets. The caller needs to provide default
// values for attributes that are provided to calls to repo() in
// REPO.bazel, so that they can be inherited by registered targets.
func NewTargetRegistrar[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](ctx context.Context, encoder model_encoding.DeterministicBinaryEncoder, inlinedTreeOptions inlinedtree.Options, objectManager model_core.ObjectManager[TReference, TMetadata], defaultInheritableAttrs model_core.Message[model_starlark_pb.InheritableAttrsView, TReference]) *TargetRegistrar[TReference, TMetadata] {
	return &TargetRegistrar[TReference, TMetadata]{
		context:                 ctx,
		encoder:                 encoder,
		inlinedTreeOptions:      inlinedTreeOptions,
		objectManager:           objectManager,
		omittedVisibility:       topLevelVisibilityArgument[TReference, TMetadata]{},
		defaultInheritableAttrs: defaultInheritableAttrs,
		targets:                 map[string]registeredTarget[TMetadata]{},
		macroInstances:          map[string]registeredMacroInstance[TMetadata]{},
		macroExpansionContexts:  map[string]registeredMacroExpansionContext[TMetadata]{},
	}
}

// NewMacroTargetRegistrar creates a TargetRegistrar for registering
// the targets and macro instances declared by the implementation
// function of a symbolic macro.
//
// The names of these need to be equal to the name of the macro
// instance, or be prefixed by it. Targets inherit attributes from the
// macro instance. By default, they are only visible to the package
// containing the macro's definition.
//
// Targets in the namespace of the macro instance that are referenced by
// the caller of the macro, but not declared by it, are registered
// implicitly. If the macro does not declare these targets, they are
// assumed to refer to source files. Targets that are declared outside
// of the macro instance may not be declared.
//
// Macro instances that are declared outside of the macro instance, but
// whose namespace is contained in the namespace of the macro instance,
// are provided by the macro expansion context. These need to be
// registered by calling RegisterNestedMacroInstance().
func NewMacroTargetRegistrar[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](ctx context.Context, encoder model_encoding.DeterministicBinaryEncoder, inlinedTreeOptions inlinedtree.Options, objectManager model_core.ObjectManager[TReference, TMetadata], macroName string, macroDefinitionPackage pg_label.CanonicalPackage, macroExpansionContextDefinition model_core.Message[model_starlark_pb.MacroExpansionContext_DefinitionView, TReference]) *TargetRegistrar[TReference, TMetadata] {
	inheritableAttrs := model_core.Nested(macroExpansionContextDefinition, macroExpansionContextDefinition.Message.GetRootMacroInstanceDefinition().GetInheritableAttrs())
	tr := NewTargetRegistrar(ctx, encoder, inlinedTreeOptions, objectManager, inheritableAttrs)
	tr.macro = &registrarMacro[TReference]{
		name:                        macroName,
		definitionPackage:           macroDefinitionPackage,
		visibility:                  model_core.Nested(inheritableAttrs, inheritableAttrs.Message.GetVisibility()),
		forbiddenTargetNameSuffixes: macroExpansionContextDefinition.Message.GetForbiddenTargetNameSuffixes(),
		finalizer:                   macroExpansionContextDefinition.Message.GetRootMacroInstanceDefinition().GetFinalizer(),
	}
	tr.omittedVisibility = macroVisibilityArgument[TReference, TMetadata]{}
	for _, suffix := range macroExpansionContextDefinition.Message.GetReferencedTargetNameSuffixes() {
		tr.targets[macroName+suffix] = registeredTarget[TMetadata]{}
	}
	return tr
}

// Discard all targets, so that any resources associated with them are
// released.
func (tr *TargetRegistrar[TReference, TMetadata]) Discard() {
	for _, target := range tr.targets {
		target.discard()
	}
	for _, macroInstance := range tr.macroInstances {
		macroInstance.definition.Discard()
	}
	for _, macroExpansionContext := range tr.macroExpansionContexts {
		macroExpansionContext.context.Discard()
	}
}

// GetTargetNames returns the set of target names in the current package
// that have been registered against this TargetRegistrar.
func (tr *TargetRegistrar[TReference, TMetadata]) GetTargetNames() []string {
	return slices.Sorted(maps.Keys(tr.targets))
}

// GetAndRemoveTarget gets the definition of the target from the
// TargetRegistrar and subsequently removes it. The caller then owns the
// message and its associated resources.
func (tr *TargetRegistrar[TReference, TMetadata]) GetAndRemoveTarget(name string) model_core.PatchedMessage[*model_starlark_pb.Target_DefinitionBuilder, TMetadata] {
	target := tr.targets[name]
	delete(tr.targets, name)
	if target.builder.IsSet() {
		return target.builder
	}
	// Referenced targets without a declaration are private source files.
	return model_core.NewSimplePatchedMessage[TMetadata](
		(&model_starlark_pb.Target_DefinitionBuilder{}).
			SetSourceFileTarget((&model_starlark_pb.SourceFileTargetBuilder{}).
				SetVisibility((&model_starlark_pb.PackageGroupBuilder{}).
					SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).Build()).Build()).Build()),
	)
}

// registeredTarget is a target that has been registered against a
// TargetRegistrar.
type registeredTarget[TMetadata model_core.ReferenceMetadata] struct {
	builder model_core.PatchedMessage[*model_starlark_pb.Target_DefinitionBuilder, TMetadata]

	// For rule targets that are tests, properties of the test that
	// are needed to fill in test suites. These cannot be obtained
	// from the builder.
	test *registeredTest

	// If set, Finalize fills in this test suite from the package's tests.
	implicitTestSuite *model_starlark_pb.TestSuiteBuilder
	testSuiteFilter   testSuiteFilter
}

// registeredTest contains the properties of a rule target that is a
// test that are needed by TargetRegistrar.Finalize().
type registeredTest struct {
	tags []string
	size model_starlark_pb.TestSize
}

func (t *registeredTarget[TMetadata]) isSet() bool {
	return t.builder.IsSet()
}

func (t *registeredTarget[TMetadata]) discard() {
	t.builder.Discard()
}

// GetMacroExpansionContextNames returns the names of the macro
// instances for which Finalize() created macro expansion contexts, in
// the order of CompareMacroInstanceNames().
func (tr *TargetRegistrar[TReference, TMetadata]) GetMacroExpansionContextNames() []string {
	return slices.SortedFunc(maps.Keys(tr.macroExpansionContexts), CompareMacroInstanceNames)
}

// GetAndRemoveMacroExpansionContext gets the context for expanding a
// macro instance from the TargetRegistrar and subsequently removes it.
// The caller then owns the message and its associated resources.
func (tr *TargetRegistrar[TReference, TMetadata]) GetAndRemoveMacroExpansionContext(name string) model_core.PatchedMessage[*model_starlark_pb.MacroExpansionContextBuilder, TMetadata] {
	macroExpansionContext := tr.macroExpansionContexts[name]
	delete(tr.macroExpansionContexts, name)
	macroExpansionContext.context.Message.SetDefinition(macroExpansionContext.definition.Build())
	return macroExpansionContext.context
}

// newVisibilityUnpackerInto returns an unpacker for "visibility"
// arguments of functions that declare targets and macro instances. At
// the top level of a BUILD file, visibility is provided as a list of
// labels. Within symbolic macros, it can only be set to the visibility
// that was provided to the macro's implementation function.
func (tr *TargetRegistrar[TReference, TMetadata]) newVisibilityUnpackerInto(currentPackage pg_label.CanonicalPackage) unpack.UnpackerInto[visibilityArgument[TReference, TMetadata]] {
	if tr.macro != nil {
		return macroVisibilityUnpackerInto[TReference, TMetadata]{}
	}
	return topLevelVisibilityUnpackerInto[TReference, TMetadata]{
		labels: unpack.IfNotNone(unpack.List(NewLabelOrStringUnpackerInto[TReference, TMetadata](currentPackage))),
	}
}

// getOmittedVisibility returns the value of "visibility" arguments
// that are omitted, which is equivalent to setting them to None. It can
// be used to initialize "visibility" arguments prior to unpacking.
func (tr *TargetRegistrar[TReference, TMetadata]) getOmittedVisibility() visibilityArgument[TReference, TMetadata] {
	return tr.omittedVisibility
}

// addPackageToVisibility adds a package to a package group, or creates
// a new package group containing only the package if none is provided.
func (tr *TargetRegistrar[TReference, TMetadata]) addPackageToVisibility(thread *eval.Thread, packageGroup model_core.Message[model_starlark_pb.PackageGroupView, TReference], canonicalPackage pg_label.CanonicalPackage) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata], error) {
	if !packageGroup.Message.IsSet() {
		group, err := NewPackageGroupFromVisibility[TMetadata](
			tr.context,
			[]pg_label.ResolvedLabel{canonicalPackage.AppendTargetName(packageTargetName).AsResolved()},
			tr.encoder,
			tr.inlinedTreeOptions,
			tr.objectManager,
		)
		if err != nil {
			return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata]{}, err
		}
		return model_core.NewPatchedMessage(group.Message.Build(), group.Patcher), nil
	}
	valueDecodingOptions, err := getValueDecodingOptions[TReference](thread)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata]{}, err
	}
	return AddPackageToPackageGroup(
		tr.context,
		valueDecodingOptions.Readers.PackageGroupOverrides,
		packageGroup,
		canonicalPackage,
		tr.encoder,
		tr.inlinedTreeOptions,
		tr.objectManager,
	)
}

// checkDeclarationName checks whether a target or macro instance with
// a given name may be registered. Targets and macro instances have
// separate namespaces, meaning that a target may have the same name as
// a macro instance.
func (tr *TargetRegistrar[TReference, TMetadata]) checkDeclarationName(name string) error {
	if tr.macro != nil && !IsValidMacroDeclarationName(tr.macro.name, name) {
		return fmt.Errorf("name %#v is not equal to the name of macro instance %#v, nor prefixed by it followed by \"_\", \"-\" or \".\"", name, tr.macro.name)
	}
	return nil
}

func (tr *TargetRegistrar[TReference, TMetadata]) registerExplicitTarget(name string, target model_core.PatchedMessage[*model_starlark_pb.Target_DefinitionBuilder, TMetadata], test *registeredTest) error {
	return tr.registerTarget(name, registeredTarget[TMetadata]{builder: target, test: test})
}

func (tr *TargetRegistrar[TReference, TMetadata]) registerTarget(name string, target registeredTarget[TMetadata]) error {
	if err := tr.checkDeclarationName(name); err != nil {
		return err
	}
	if tr.macro != nil {
		// Lookups of targets that are declared outside of the
		// macro instance don't expand the macro instance,
		// meaning it may not declare them.
		if _, ok := slices.BinarySearch(tr.macro.forbiddenTargetNameSuffixes, name[len(tr.macro.name):]); ok {
			return fmt.Errorf("target %#v is already declared outside of this macro instance", name)
		}
	}
	if existing := tr.targets[name]; existing.isSet() {
		target.discard()
		return fmt.Errorf("package contains multiple targets with name %#v", name)
	}
	tr.targets[name] = target
	return nil
}

func (tr *TargetRegistrar[TReference, TMetadata]) registerMacroInstance(name string, instance registeredMacroInstance[TMetadata]) error {
	if err := tr.checkDeclarationName(name); err != nil {
		instance.definition.Discard()
		return err
	}
	if tr.macroInstances[name].definition.IsSet() {
		instance.definition.Discard()
		return fmt.Errorf("package contains multiple macro instances with name %#v", name)
	}
	if tr.macro != nil && name == tr.macro.name {
		// Macro instances need to have a name that is distinct
		// from the macro instance that declares them, as there
		// would otherwise be no way to address them.
		instance.definition.Discard()
		return fmt.Errorf("macro instance %#v cannot declare a macro instance with the same name", name)
	}
	tr.macroInstances[name] = instance
	return nil
}

// RegisterNestedMacroInstance registers a macro instance that is
// declared outside of the macro instance whose implementation function
// is being invoked, but whose namespace is contained within the
// namespace of the latter. The TargetRegistrar treats it as if it were
// declared by the macro instance.
func (tr *TargetRegistrar[TReference, TMetadata]) RegisterNestedMacroInstance(instance model_core.Message[model_starlark_pb.MacroInstanceView, TReference]) error {
	definition := model_core.Nested(instance, instance.Message.GetDefinition())
	return tr.registerMacroInstance(tr.macro.name+instance.Message.GetNameSuffix(), registeredMacroInstance[TMetadata]{
		definition: model_core.Patch(tr.objectManager, definition),
		finalizer:  definition.Message.GetFinalizer(),
	})
}

// getNamespaceOwner returns the name of the macro instance whose
// namespace contains a given name. The names of the macro instances
// must be sorted using CompareMacroInstanceNames(), and their namespaces
// must be disjoint. This means that the namespace owner can only be
// the macro instance whose name precedes the provided name.
func getNamespaceOwner(macroInstanceNames []string, name string) (string, bool) {
	i, ok := slices.BinarySearchFunc(macroInstanceNames, name, CompareMacroInstanceNames)
	if ok {
		return name, true
	}
	if i > 0 && IsValidMacroDeclarationName(macroInstanceNames[i-1], name) {
		return macroInstanceNames[i-1], true
	}
	return "", false
}

// getNamesInNamespace returns the names in a sorted list that are part
// of the namespace of a macro instance, relative to its name. Names in
// the namespace are always within the range [name, name+"`"), as "`"
// sorts after "-", "." and "_".
func getNamesInNamespace(macroInstanceName string, sortedNames []string) []string {
	start, _ := slices.BinarySearch(sortedNames, macroInstanceName)
	end, _ := slices.BinarySearch(sortedNames, macroInstanceName+"`")
	var nameSuffixes []string
	for _, name := range sortedNames[start:end] {
		if IsValidMacroDeclarationName(macroInstanceName, name) {
			nameSuffixes = append(nameSuffixes, name[len(macroInstanceName):])
		}
	}
	return nameSuffixes
}

// getForbiddenTargetNameSuffixes computes the names of targets that a
// macro instance declared against this TargetRegistrar may not
// declare. These are the targets that are declared against this
// TargetRegistrar, and the targets that the current macro instance may
// not declare.
func (tr *TargetRegistrar[TReference, TMetadata]) getForbiddenTargetNameSuffixes(macroInstanceName string, targetNames []string) []string {
	forbiddenTargetNameSuffixes := getNamesInNamespace(macroInstanceName, targetNames)
	if tr.macro != nil {
		forbiddenTargetNameSuffixes = append(
			forbiddenTargetNameSuffixes,
			getNamesInNamespace(macroInstanceName[len(tr.macro.name):], tr.macro.forbiddenTargetNameSuffixes)...,
		)
		slices.Sort(forbiddenTargetNameSuffixes)
	}
	return forbiddenTargetNameSuffixes
}

// Finalize the targets that are registered against the
// TargetRegistrar. This needs to be called after all targets in the
// package have been declared, and before the targets are extracted
// using GetAndRemoveTarget().
//
// Targets that are referenced, but not declared explicitly, are
// assumed to refer to source files. However, if their names are in the
// namespace of a macro instance, the macro instance may declare them.
// Such targets are therefore forwarded to the macro instance.
//
// For each macro instance, a context for expanding it is created,
// which can be extracted using GetAndRemoveMacroExpansionContext().
// Macro instances whose namespace is contained within the namespace of
// another macro instance are stored in the context of the latter. This
// ensures that the namespaces of the macro expansion contexts are
// disjoint. Targets that are referenced or declared in the namespace
// of a macro instance are stored in its context, so that they can be
// processed when the macro instance is expanded. Macro instances may
// not declare targets that are declared by their callers. Unless they
// are declared while expanding a finalizer, the namespace of a
// finalizer may not contain non-finalizer macro instances.
//
// Test suites that don't list any tests explicitly are filled in with
// the tests in the package that are not tagged "manual" and pass the
// test suite's filters. This makes such test suites equivalent to ones
// listing these tests explicitly.
func (tr *TargetRegistrar[TReference, TMetadata]) Finalize(canonicalPackage pg_label.CanonicalPackage, valueEncodingOptions *ValueEncodingOptions[TReference, TMetadata]) error {
	// As the namespace of a macro instance is a contiguous range
	// of names that starts at the name of the macro instance,
	// macro instances whose namespace is contained within the
	// namespace of another macro instance directly follow it.
	// Create macro expansion contexts for all macro instances that
	// are not contained in another one's namespace.
	nameSuffixOffset := 0
	if tr.macro != nil {
		nameSuffixOffset = len(tr.macro.name)
	}
	var outerMacroInstanceNames []string
	nestedMacroInstanceNames := map[string][]string{}
	for _, name := range slices.SortedFunc(maps.Keys(tr.macroInstances), CompareMacroInstanceNames) {
		if n := len(outerMacroInstanceNames); n > 0 && IsValidMacroDeclarationName(outerMacroInstanceNames[n-1], name) {
			// Finalizers are expanded after all targets
			// declared by non-finalizer macro instances,
			// meaning they can't contain such macro
			// instances. Macro instances declared while
			// expanding a finalizer are marked as
			// CALLED_BY_FINALIZER, and are thus permitted.
			outerName := outerMacroInstanceNames[n-1]
			if tr.macroExpansionContexts[outerName].finalizer == model_starlark_pb.MacroInstance_FINALIZER &&
				tr.macroInstances[name].finalizer == model_starlark_pb.MacroInstance_NOT_A_FINALIZER {
				return fmt.Errorf("non-finalizer macro instance %#v cannot be part of the namespace of finalizer %#v", name, outerName)
			}
			nestedMacroInstanceNames[outerName] = append(nestedMacroInstanceNames[outerName], name)
		} else {
			outerMacroInstanceNames = append(outerMacroInstanceNames, name)
			instance := tr.macroInstances[name]
			delete(tr.macroInstances, name)
			definition := (&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
				SetRootMacroInstanceDefinition(instance.definition.Message)
			tr.macroExpansionContexts[name] = registeredMacroExpansionContext[TMetadata]{
				// The definition is extended below, meaning
				// it is only attached to the context once the
				// context is obtained.
				context: model_core.NewPatchedMessage((&model_starlark_pb.MacroExpansionContextBuilder{}).
					SetNameSuffix(name[nameSuffixOffset:]), instance.definition.Patcher),
				definition: definition,
				finalizer:  instance.finalizer,
			}
		}
	}

	for _, name := range tr.GetTargetNames() {
		if target := tr.targets[name]; !target.isSet() {
			if owner, ok := getNamespaceOwner(outerMacroInstanceNames, name); ok {
				tr.macroExpansionContexts[owner].definition.AddReferencedTargetNameSuffixes(name[len(owner):])
				delete(tr.targets, name)
			}
		}
	}

	targetNames := tr.GetTargetNames()
	for _, name := range outerMacroInstanceNames {
		macroExpansionContext := tr.macroExpansionContexts[name]
		macroExpansionContext.definition.SetForbiddenTargetNameSuffixes(tr.getForbiddenTargetNameSuffixes(name, targetNames))

		if nestedNames := nestedMacroInstanceNames[name]; len(nestedNames) > 0 {
			nestedMacroInstances, err := tr.buildNestedMacroInstances(name, nestedNames, valueEncodingOptions)
			if err != nil {
				return fmt.Errorf("failed to build list of nested macro instances of macro instance %#v: %w", name, err)
			}
			for _, entry := range nestedMacroInstances.Merge(macroExpansionContext.context.Patcher) {
				macroExpansionContext.definition.AddNestedMacroInstances(entry.Build())
			}
		}
	}

	type packageTest struct {
		label string
		test  *registeredTest
	}
	var packageTests []packageTest
	var testSuiteNames []string
	for _, name := range tr.GetTargetNames() {
		target := tr.targets[name]
		if test := target.test; test != nil {
			if _, isManual := slices.BinarySearch(test.tags, "manual"); isManual {
				continue
			}
			targetName, err := pg_label.NewTargetName(name)
			if err != nil {
				return fmt.Errorf("invalid target name %#v: %w", name, err)
			}
			packageTests = append(packageTests, packageTest{
				label: canonicalPackage.AppendTargetName(targetName).String(),
				test:  test,
			})
		} else if target.implicitTestSuite != nil {
			testSuiteNames = append(testSuiteNames, name)
		}
	}

	for _, name := range testSuiteNames {
		target := tr.targets[name]
		var tests []string
		for _, packageTest := range packageTests {
			if TestSuiteMatchesTest(target.testSuiteFilter, packageTest.test.tags, packageTest.test.size) {
				tests = append(tests, packageTest.label)
			}
		}
		testsList, err := buildTestSuiteTests(tests, valueEncodingOptions)
		if err != nil {
			return fmt.Errorf("failed to build list of tests of test suite %#v: %w", name, err)
		}
		for _, test := range testsList.Merge(target.builder.Patcher) {
			target.implicitTestSuite.AddTests(test.Build())
		}
		target.builder.Message.SetTestSuite(target.implicitTestSuite.Build())
	}
	return nil
}

// buildNestedMacroInstances removes macro instances from the
// TargetRegistrar, and stores them in a B-tree, so that they can be
// stored in the context for expanding the macro instance whose
// namespace contains them.
func (tr *TargetRegistrar[TReference, TMetadata]) buildNestedMacroInstances(outerName string, nestedNames []string, valueEncodingOptions *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[[]*model_starlark_pb.MacroInstance_EntryBuilder, TMetadata], error) {
	treeBuilder := newBTreeBuilder(valueEncodingOptions, (*model_starlark_pb.MacroInstance_EntryBuilder).HasParent,
		btree.Capturing(valueEncodingOptions.Context, valueEncodingOptions.ObjectCapturer, computeMacroInstanceListParentNode))
	defer treeBuilder.Discard()
	for _, name := range slices.Sorted(slices.Values(nestedNames)) {
		instance := tr.macroInstances[name]
		delete(tr.macroInstances, name)
		if err := treeBuilder.PushChild(model_core.NewPatchedMessage(
			(&model_starlark_pb.MacroInstance_EntryBuilder{}).
				SetLeaf((&model_starlark_pb.MacroInstanceBuilder{}).
					SetNameSuffix(name[len(outerName):]).
					SetDefinition(instance.definition.Message).Build()),
			instance.definition.Patcher,
		)); err != nil {
			return model_core.PatchedMessage[[]*model_starlark_pb.MacroInstance_EntryBuilder, TMetadata]{}, err
		}
	}
	return treeBuilder.FinalizeList()
}

func (tr *TargetRegistrar[TReference, TMetadata]) registerImplicitTarget(name string) {
	if tr.macro != nil {
		// Symbolic macros cannot declare source file targets.
		// These need to be referenced by the BUILD file.
		return
	}
	if _, ok := tr.targets[name]; !ok {
		tr.targets[name] = registeredTarget[TMetadata]{}
	}
}

// getTopLevelMacroInstanceVisibility computes the visibility of a macro
// instance that is declared at the top level of a BUILD file, if
// visibility is provided explicitly. Such macro instances are always
// visible to the package itself.
func getTopLevelMacroInstanceVisibility(visibility []pg_label.ResolvedLabel, currentPackage pg_label.CanonicalPackage) []pg_label.ResolvedLabel {
	newVisibility := make([]pg_label.ResolvedLabel, 0, len(visibility)+1)
	for _, l := range visibility {
		if canonicalLabel, err := l.AsCanonical(); err == nil && canonicalLabel.GetCanonicalPackage().GetPackagePath() == "visibility" {
			switch canonicalLabel.GetTargetName().String() {
			case "public":
				// Already visible everywhere.
				return []pg_label.ResolvedLabel{l}
			case "private":
				// Only visible to the package.
				continue
			}
		}
		newVisibility = append(newVisibility, l)
	}
	return append(newVisibility, currentPackage.AppendTargetName(packageTargetName).AsResolved())
}
