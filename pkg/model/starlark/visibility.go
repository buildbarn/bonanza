package starlark

import (
	"fmt"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"
)

// MacroVisibility is the value of the "visibility" argument that is
// provided to the implementation function of a symbolic macro. It is
// opaque, as its only purpose is to be forwarded to the targets and
// macro instances declared by the macro. As the implementation function
// only has access to the visibility of the macro instance that is being
// expanded, the actual visibility is tracked by TargetRegistrar.
type MacroVisibility struct{}

var _ eval.Value = MacroVisibility{}

// Repr writes the representation of a Starlark macro visibility
// object.
func (MacroVisibility) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<visibility>")
	return nil
}

// Type returns the type name of Starlark macro visibility objects.
func (MacroVisibility) Type() string {
	return "visibility"
}

// Truth returns whether a Starlark macro visibility object is "truthy"
// or "falsy". These objects are always "truthy".
func (MacroVisibility) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

// visibilityArgument contains the value of a "visibility" argument that
// is provided to a function that declares a target or macro instance.
// Separate implementations are used for the top level of a BUILD file
// and for symbolic macros.
type visibilityArgument[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] interface {
	// getTargetVisibility computes the visibility of a target. At
	// the top level of a BUILD file, targets for which no
	// visibility is provided explicitly use the package's default
	// visibility, unless defaultVisibilityOverride is set.
	getTargetVisibility(tr *TargetRegistrar[TReference, TMetadata], thread *eval.Thread, defaultVisibilityOverride *model_starlark_pb.PackageGroupBuilder) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata], error)

	// getMacroInstanceVisibility computes the visibility of a macro
	// instance. In addition to the packages that are provided
	// explicitly, macro instances are always visible to the
	// location from which the macro is called.
	getMacroInstanceVisibility(tr *TargetRegistrar[TReference, TMetadata], thread *eval.Thread, currentPackage pg_label.CanonicalPackage) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata], error)
}

// topLevelVisibilityArgument contains the value of a "visibility"
// argument that is provided at the top level of a BUILD file. It is
// either None or a list of labels.
type topLevelVisibilityArgument[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	labels []pg_label.ResolvedLabel
}

func (v topLevelVisibilityArgument[TReference, TMetadata]) getTargetVisibility(tr *TargetRegistrar[TReference, TMetadata], thread *eval.Thread, defaultVisibilityOverride *model_starlark_pb.PackageGroupBuilder) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata], error) {
	if len(v.labels) > 0 {
		group, err := NewPackageGroupFromVisibility[TMetadata](tr.context, v.labels, tr.encoder, tr.chunkingParameters, tr.objectManager)
		if err != nil {
			return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata]{}, err
		}
		return model_core.NewPatchedMessage(group.Message.Build(), group.Patcher), nil
	}
	if defaultVisibilityOverride != nil {
		return model_core.NewSimplePatchedMessage[TMetadata](defaultVisibilityOverride.Build()), nil
	}

	// Inherit visibility from repo() or package().
	return model_core.Patch(tr.objectManager, model_core.Nested(tr.defaultInheritableAttrs, tr.defaultInheritableAttrs.Message.GetVisibility())), nil
}

func (v topLevelVisibilityArgument[TReference, TMetadata]) getMacroInstanceVisibility(tr *TargetRegistrar[TReference, TMetadata], thread *eval.Thread, currentPackage pg_label.CanonicalPackage) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata], error) {
	if len(v.labels) == 0 {
		// No explicit visibility provided. Just like rule
		// targets, inherit the visibility from repo() in the
		// REPO.bazel file or package() in the BUILD.bazel file.
		// This ensures that rules can be replaced by macros
		// without affecting visibility.
		return tr.addPackageToVisibility(
			thread,
			model_core.Nested(tr.defaultInheritableAttrs, tr.defaultInheritableAttrs.Message.GetVisibility()),
			currentPackage,
		)
	}
	group, err := NewPackageGroupFromVisibility[TMetadata](
		tr.context,
		getTopLevelMacroInstanceVisibility(v.labels, currentPackage),
		tr.encoder,
		tr.chunkingParameters,
		tr.objectManager,
	)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(group.Message.Build(), group.Patcher), nil
}

type topLevelVisibilityUnpackerInto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	labels unpack.UnpackerInto[[]pg_label.ResolvedLabel]
}

func (ui topLevelVisibilityUnpackerInto[TReference, TMetadata]) UnpackInto(thread *eval.Thread, v eval.Value, dst *visibilityArgument[TReference, TMetadata]) error {
	var labels []pg_label.ResolvedLabel
	if err := ui.labels.UnpackInto(thread, v, &labels); err != nil {
		return err
	}
	*dst = topLevelVisibilityArgument[TReference, TMetadata]{labels: labels}
	return nil
}

func (ui topLevelVisibilityUnpackerInto[TReference, TMetadata]) Canonicalize(thread *eval.Thread, v eval.Value) (eval.Value, error) {
	return ui.labels.Canonicalize(thread, v)
}

func (topLevelVisibilityUnpackerInto[TReference, TMetadata]) GetConcatenationOperator() syntax.Token {
	return 0
}

// macroVisibilityArgument contains the value of a "visibility" argument
// that is provided within a symbolic macro. It is either None or the
// visibility that was provided to the macro's implementation function.
type macroVisibilityArgument[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	forwarded bool
}

func (v macroVisibilityArgument[TReference, TMetadata]) getTargetVisibility(tr *TargetRegistrar[TReference, TMetadata], thread *eval.Thread, defaultVisibilityOverride *model_starlark_pb.PackageGroupBuilder) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata], error) {
	// Targets and macro instances declared by symbolic macros are
	// always visible to the package containing the macro's
	// definition. The package's default visibility does not apply.
	return v.getMacroInstanceVisibility(tr, thread, tr.macro.definitionPackage)
}

func (v macroVisibilityArgument[TReference, TMetadata]) getMacroInstanceVisibility(tr *TargetRegistrar[TReference, TMetadata], thread *eval.Thread, currentPackage pg_label.CanonicalPackage) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata], error) {
	// The location from which the macro is called is the package
	// containing the definition of the macro instance that is
	// being expanded.
	var visibility model_core.Message[model_starlark_pb.PackageGroupView, TReference]
	if v.forwarded {
		visibility = tr.macro.visibility
	}
	return tr.addPackageToVisibility(thread, visibility, tr.macro.definitionPackage)
}

type macroVisibilityUnpackerInto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct{}

func (macroVisibilityUnpackerInto[TReference, TMetadata]) UnpackInto(thread *eval.Thread, v eval.Value, dst *visibilityArgument[TReference, TMetadata]) error {
	switch v.(type) {
	case eval.NoneType:
		*dst = macroVisibilityArgument[TReference, TMetadata]{}
	case MacroVisibility:
		*dst = macroVisibilityArgument[TReference, TMetadata]{forwarded: true}
	default:
		return fmt.Errorf("got %s, while within symbolic macros visibility can only be None or the visibility provided to the macro's implementation function", v.Type())
	}
	return nil
}

func (ui macroVisibilityUnpackerInto[TReference, TMetadata]) Canonicalize(thread *eval.Thread, v eval.Value) (eval.Value, error) {
	var visibility visibilityArgument[TReference, TMetadata]
	if err := ui.UnpackInto(thread, v, &visibility); err != nil {
		return nil, err
	}
	return v, nil
}

func (macroVisibilityUnpackerInto[TReference, TMetadata]) GetConcatenationOperator() syntax.Token {
	return 0
}
