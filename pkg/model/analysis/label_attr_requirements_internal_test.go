package analysis

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/glob"
	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestLabelAttrRequirementsAllowFiles(t *testing.T) {
	newRequirements := func(t *testing.T, allowFiles *model_starlark_pb.Attr_AllowFilesBuilder, allowSingleFile bool) *labelAttrRequirements[object.LocalReference, model_core.CreatedObjectTree] {
		labelOptions := (&model_starlark_pb.Attr_LabelOptionsBuilder{}).
			SetAllowFiles(allowFiles.Build()).
			SetProviders(protorecord.BuildRepeatedMessage((&model_starlark_pb.ProviderSetBuilder{}).Build()))
		attr := (&model_starlark_pb.AttrBuilder{}).
			SetLabelList((&model_starlark_pb.Attr_LabelListTypeBuilder{}).
				SetListValueOptions(labelOptions.Build()).Build())
		if allowSingleFile {
			attr.SetLabel((&model_starlark_pb.Attr_LabelTypeBuilder{}).
				SetValueOptions(labelOptions.Build()).
				SetAllowSingleFile(true).Build())
		}
		valueReaders := &model_starlark.ValueReaders[object.LocalReference]{}
		thread := eval.NewThread(t.Context(), eval.Universe())
		thread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{
			Readers: valueReaders,
		})
		requirements, err := newLabelAttrRequirements[object.LocalReference, model_core.CreatedObjectTree](
			t.Context(),
			thread,
			valueReaders,
			protoToView[model_starlark_pb.AttrView](attr),
		)
		require.NoError(t, err)
		return requirements
	}
	check := func(r *labelAttrRequirements[object.LocalReference, model_core.CreatedObjectTree], targetLabel string, isFileTarget bool, providerInstances []*model_starlark_pb.StructBuilder) error {
		targetProviders := testMessageBuilderView[model_analysis_pb.TargetProviders_ValueView](model_core.NewSimpleMessage[object.LocalReference](setTestMessages((&model_analysis_pb.TargetProviders_ValueBuilder{}).
			SetIsFileTarget(isFileTarget), providerInstances, (*model_analysis_pb.TargetProviders_ValueBuilder).SetProviderInstances)))
		return r.check(targetLabel, targetProviders)
	}

	// Provider instances of a target whose DefaultInfo.files
	// contains the provided files.
	newProviderInstances := func(files ...*model_starlark_pb.FileBuilder) []*model_starlark_pb.StructBuilder {
		elements := make([]protorecord.Built[model_starlark_pb.ValueListView], 0, len(files))
		for _, file := range files {
			elements = append(elements, (&model_starlark_pb.ValueListBuilder{}).
				SetLeaf((&model_starlark_pb.ValueBuilder{}).
					SetFile(file.Build()).Build()).Build())
		}
		return []*model_starlark_pb.StructBuilder{(&model_starlark_pb.StructBuilder{}).
			SetFields((&model_starlark_pb.Struct_FieldsBuilder{}).
				SetKeys(protorecord.BuildRepeatedString("files")).
				SetValues(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
					SetLeaf((&model_starlark_pb.ValueBuilder{}).
						SetDepset((&model_starlark_pb.DepsetBuilder{}).
							SetElements(protorecord.BuildRepeatedMessage(elements...)).Build()).Build()).Build())).Build()).
			SetProviderInstanceProperties((&model_starlark_pb.Provider_InstancePropertiesBuilder{}).
				SetProviderIdentifier(defaultInfoProviderIdentifier.String()).Build())}
	}
	newOutputFile := func(fileLabel string, fileType model_starlark_pb.File_Owner_Type) *model_starlark_pb.FileBuilder {
		return (&model_starlark_pb.FileBuilder{}).
			SetLabel(fileLabel).
			SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
				SetTargetName("rule").
				SetType(fileType).Build())
	}

	// Provider instances of a file target, whose DefaultInfo.files
	// only contains the file itself.
	newSourceFileProviderInstances := func(fileLabel string) []*model_starlark_pb.StructBuilder {
		return newProviderInstances((&model_starlark_pb.FileBuilder{}).
			SetLabel(fileLabel))
	}
	newSuffixes := func(suffixes ...string) *model_starlark_pb.Attr_AllowFilesBuilder {
		return (&model_starlark_pb.Attr_AllowFilesBuilder{}).
			SetFilenamePattern(util.Must(glob.NewNFAFromSuffixes(suffixes)).Bytes())
	}

	t.Run("NoFiles", func(t *testing.T) {
		// If allow_files is not set, file targets are not
		// permitted. Rule targets are permitted, regardless of
		// the files they yield.
		r := newRequirements(t, nil, false)
		require.EqualError(
			t,
			check(r, "@@main+//:foo.txt", true, newSourceFileProviderInstances("@@main+//:foo.txt")),
			"target \"@@main+//:foo.txt\" is a file target, which is not permitted as allow_files is not set",
		)
		require.NoError(t, check(r, "@@main+//:rule", false, nil))
		require.NoError(t, check(r, "@@main+//:rule", false, newProviderInstances(
			newOutputFile("@@main+//:a.cc", model_starlark_pb.File_Owner_FILE),
		)))
	})

	t.Run("AllFiles", func(t *testing.T) {
		// If allow_files=True, all targets are permitted,
		// regardless of the files they yield.
		r := newRequirements(t, &model_starlark_pb.Attr_AllowFilesBuilder{}, false)
		require.NoError(t, check(r, "@@main+//:foo.txt", true, newSourceFileProviderInstances("@@main+//:foo.txt")))
		require.NoError(t, check(r, "@@main+//:rule", false, nil))
	})

	t.Run("Suffixes", func(t *testing.T) {
		r := newRequirements(t, newSuffixes(".txt"), false)

		// As DefaultInfo.files of file targets only contains
		// the file itself, file targets are matched by name.
		require.NoError(t, check(r, "@@main+//:foo.txt", true, newSourceFileProviderInstances("@@main+//:foo.txt")))
		require.NoError(t, check(r, "@@main+//:dir/foo.txt", true, newSourceFileProviderInstances("@@main+//:dir/foo.txt")))
		require.EqualError(
			t,
			check(r, "@@main+//:foo.cc", true, newSourceFileProviderInstances("@@main+//:foo.cc")),
			"target \"@@main+//:foo.cc\" does not produce any files permitted by allow_files",
		)

		// Rule targets need to yield at least one file with a
		// matching name, or a directory. Files that don't
		// match are permitted.
		require.NoError(t, check(r, "@@main+//:rule", false, newProviderInstances(
			newOutputFile("@@main+//:a.cc", model_starlark_pb.File_Owner_FILE),
			newOutputFile("@@main+//:b.txt", model_starlark_pb.File_Owner_FILE),
		)))
		require.NoError(t, check(r, "@@main+//:rule", false, newProviderInstances(
			newOutputFile("@@main+//:dir", model_starlark_pb.File_Owner_DIRECTORY),
		)))
		require.EqualError(
			t,
			check(r, "@@main+//:rule", false, newProviderInstances(
				newOutputFile("@@main+//:a.cc", model_starlark_pb.File_Owner_FILE),
			)),
			"target \"@@main+//:rule\" does not produce any files permitted by allow_files",
		)
		require.EqualError(
			t,
			check(r, "@@main+//:rule", false, newProviderInstances()),
			"target \"@@main+//:rule\" does not produce any files permitted by allow_files",
		)
		require.EqualError(
			t,
			check(r, "@@main+//:rule", false, nil),
			"target with label \"@@main+//:rule\" did not yield provider \"@@builtins_core+//:exports.bzl%DefaultInfo\"",
		)
	})

	t.Run("SingleFile", func(t *testing.T) {
		// allow_single_file=True requires targets to yield
		// exactly one file.
		r := newRequirements(t, &model_starlark_pb.Attr_AllowFilesBuilder{}, true)
		require.NoError(t, check(r, "@@main+//:foo.cc", true, newSourceFileProviderInstances("@@main+//:foo.cc")))
		require.NoError(t, check(r, "@@main+//:rule", false, newProviderInstances(
			newOutputFile("@@main+//:a.cc", model_starlark_pb.File_Owner_FILE),
		)))
		require.EqualError(
			t,
			check(r, "@@main+//:rule", false, newProviderInstances(
				newOutputFile("@@main+//:a.cc", model_starlark_pb.File_Owner_FILE),
				newOutputFile("@@main+//:b.cc", model_starlark_pb.File_Owner_FILE),
			)),
			"target \"@@main+//:rule\" must produce a single file, but it produces 2 files",
		)
	})

	t.Run("SingleFileWithSuffixes", func(t *testing.T) {
		r := newRequirements(t, newSuffixes(".cc"), true)
		require.NoError(t, check(r, "@@main+//:rule", false, newProviderInstances(
			newOutputFile("@@main+//:a.cc", model_starlark_pb.File_Owner_FILE),
		)))
		require.EqualError(
			t,
			check(r, "@@main+//:rule", false, newProviderInstances(
				newOutputFile("@@main+//:a.h", model_starlark_pb.File_Owner_FILE),
			)),
			"target \"@@main+//:rule\" does not produce any files permitted by allow_files",
		)
	})

	t.Run("FileTargetsSkipProviders", func(t *testing.T) {
		// Like Bazel, file targets are not checked against
		// the required providers.
		r := newRequirements(t, &model_starlark_pb.Attr_AllowFilesBuilder{}, false)
		r.requiredProviders = protosToViews[model_starlark_pb.ProviderSetView]([]*model_starlark_pb.ProviderSetBuilder{(&model_starlark_pb.ProviderSetBuilder{}).
			SetProviderIdentifiers(protorecord.BuildRepeatedString("@@rules_cc+//cc:defs.bzl%CcInfo"))})
		require.NoError(t, check(r, "@@main+//:foo.cc", true, newSourceFileProviderInstances("@@main+//:foo.cc")))
		require.EqualError(
			t,
			check(r, "@@main+//:rule", false, newProviderInstances()),
			"target \"@@main+//:rule\" does not have all mandatory providers of any of the sets [@@rules_cc+//cc:defs.bzl%CcInfo]",
		)
	})
}
