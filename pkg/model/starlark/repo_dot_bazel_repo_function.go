package starlark

import (
	"context"
	"fmt"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"
)

// NewDefaultInheritableAttrsBuilder builds the inherited defaults used
// when neither repo() nor package() has provided any.
func NewDefaultInheritableAttrsBuilder() *model_starlark_pb.InheritableAttrsBuilder {
	return (&model_starlark_pb.InheritableAttrsBuilder{}).SetVisibility((&model_starlark_pb.PackageGroupBuilder{}).SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).Build()).Build())
}

// NewRepoDotBazelRepoFunction creates an implementation of the repo()
// function that may be invoked from within REPO.bazel files. Upon
// invocation, the default inheritable attributes are extracted from
// the arguments and stored in defaultAttrs. The function may only be
// invoked once.
//
// The resulting function is intended to be provided to
// dotbazel.ParseRepo(). Labels provided as strings are resolved using
// the label resolver that is stored in the thread under
// LabelResolverKey.
func NewRepoDotBazelRepoFunction[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	encoder model_encoding.DeterministicBinaryEncoder,
	chunkingParameters chunking.Parameters,
	objectCapturer model_core.ObjectCapturer[TReference, TMetadata],
	defaultAttrs *model_core.PatchedMessage[*model_starlark_pb.InheritableAttrsBuilder, TMetadata],
) eval.BuiltinFunc {
	return func(thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
		if defaultAttrs.IsSet() {
			return nil, fmt.Errorf("%s: function can only be invoked once", b.Name())
		}
		newDefaultAttrs, err := getDefaultInheritableAttrs[TReference, TMetadata](
			thread.Context(),
			thread,
			b,
			args,
			model_core.NewSimpleMessage[TReference](protorecord.ToView(NewDefaultInheritableAttrsBuilder().Build())),
			encoder,
			chunkingParameters,
			objectCapturer,
		)
		if err != nil {
			return nil, err
		}
		*defaultAttrs = newDefaultAttrs
		return eval.None, nil
	}
}

// getDefaultInheritableAttrs parses the arguments provided to
// REPO.bazel's repo() function or BUILD.bazel's package() function.
func getDefaultInheritableAttrs[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	thread *eval.Thread,
	b *eval.Builtin,
	args eval.Args,
	previousInheritableAttrs model_core.Message[model_starlark_pb.InheritableAttrsView, TReference],
	encoder model_encoding.DeterministicBinaryEncoder,
	chunkingParameters chunking.Parameters,
	objectCapturer model_core.ObjectCapturer[TReference, TMetadata],
) (model_core.PatchedMessage[*model_starlark_pb.InheritableAttrsBuilder, TMetadata], error) {
	if len(args.Positional) > 0 {
		return model_core.PatchedMessage[*model_starlark_pb.InheritableAttrsBuilder, TMetadata]{}, fmt.Errorf("%s: got %d positional arguments, want 0", b.Name(), len(args.Positional))
	}

	var applicableLicenses []string
	deprecation := previousInheritableAttrs.Message.GetDeprecation()
	packageMetadata := previousInheritableAttrs.Message.GetPackageMetadata().ToSlice()
	testOnly := previousInheritableAttrs.Message.GetTestonly()
	var visibility []pg_label.ResolvedLabel
	canonicalPackage, err := CurrentFilePackage(thread)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.InheritableAttrsBuilder, TMetadata]{}, err
	}
	labelUnpackerInto := NewLabelOrStringUnpackerInto[TReference, TMetadata](canonicalPackage)
	labelStringListUnpackerInto := unpack.List(unpack.Stringer(labelUnpackerInto))
	var features []string
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"default_applicable_licenses?", unpack.Bind(&applicableLicenses, labelStringListUnpackerInto),
		"default_deprecation?", unpack.Bind(&deprecation, unpack.String),
		"default_package_metadata?", unpack.Bind(&packageMetadata, labelStringListUnpackerInto),
		"default_testonly?", unpack.Bind(&testOnly, unpack.Bool),
		"default_visibility?", unpack.Bind(&visibility, unpack.List(labelUnpackerInto)),
		"features?", unpack.Bind(&features, unpack.List(unpack.String)),
	); err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.InheritableAttrsBuilder, TMetadata]{}, err
	}

	// default_applicable_licenses is an alias for default_package_metadata.
	if len(applicableLicenses) > 0 {
		if len(packageMetadata) > 0 {
			return model_core.PatchedMessage[*model_starlark_pb.InheritableAttrsBuilder, TMetadata]{}, fmt.Errorf("%s: default_applicable_licenses and default_package_metadata are mutually exclusive", b.Name())
		}
		packageMetadata = applicableLicenses
	}

	// Features provided to package() are merged on top of the
	// ones provided to repo().
	previousFeatures, err := NewFeatureSet(
		previousInheritableAttrs.Message.GetEnabledFeatures().ToSlice(),
		previousInheritableAttrs.Message.GetDisabledFeatures().ToSlice(),
	)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.InheritableAttrsBuilder, TMetadata]{}, fmt.Errorf("%s: %w", b.Name(), err)
	}
	mergedFeatures := previousFeatures.Merge(ParseFeatures(features))

	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	var visibilityPackageGroup protorecord.Built[model_starlark_pb.PackageGroupView]
	if len(visibility) > 0 {
		group, err := NewPackageGroupFromVisibility[TMetadata](ctx, visibility, encoder, chunkingParameters, objectCapturer)
		if err != nil {
			return model_core.PatchedMessage[*model_starlark_pb.InheritableAttrsBuilder, TMetadata]{}, err
		}
		visibilityPackageGroup = group.Merge(patcher).Build()
	} else {
		visibilityPackageGroup = model_core.Patch(objectCapturer, model_core.Nested(previousInheritableAttrs, previousInheritableAttrs.Message.GetVisibility())).Merge(patcher)
	}

	return model_core.NewPatchedMessage(
		(&model_starlark_pb.InheritableAttrsBuilder{}).
			SetDeprecation(deprecation).
			SetDisabledFeatures(protorecord.BuildRepeatedString(mergedFeatures.GetDisabled()...)).
			SetEnabledFeatures(protorecord.BuildRepeatedString(mergedFeatures.GetEnabled()...)).
			SetPackageMetadata(protorecord.BuildRepeatedString(packageMetadata...)).
			SetTestonly(testOnly).
			SetVisibility(visibilityPackageGroup),
		patcher,
	), nil
}
