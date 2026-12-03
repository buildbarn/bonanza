package starlark_test

import (
	"fmt"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestAttrConfigurable(t *testing.T) {
	execGlobals := func(code string) (map[string]eval.Value, error) {
		return execBzlFile(
			newTestThread(t),
			util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl")),
			"def _impl(ctx):\n    pass\n"+code,
			nil,
		)
	}
	exec := func(code string) error {
		_, err := execGlobals(code)
		return err
	}

	// Only attributes of symbolic macros may be marked as not
	// being configurable. Explicitly marking attributes as being
	// configurable is permitted everywhere.
	for _, call := range []string{
		"repository_rule(implementation = _impl, attrs = %s)",
		"rule(implementation = _impl, attrs = %s)",
		"tag_class(attrs = %s)",
	} {
		require.NoError(t, exec(fmt.Sprintf(call, `{"a": attr.string(configurable = True), "b": attr.output()}`)))
		require.ErrorContains(
			t,
			exec(fmt.Sprintf(call, `{"a": attr.string(), "b": attr.string(configurable = False)}`)),
			"attr \"b\": configurable may only be set to False for attributes of symbolic macros",
		)
	}
	require.NoError(t, exec(`macro(implementation = _impl, attrs = {"a": attr.string(), "b": attr.string(configurable = False)})`))

	// Aspects don't permit output attrs, so test them separately.
	require.NoError(t, exec(`aspect(implementation = _impl, attrs = {"a": attr.string(configurable = True)})`))
	require.ErrorContains(
		t,
		exec(`aspect(implementation = _impl, attrs = {"a": attr.string(), "b": attr.string(configurable = False)})`),
		"attr \"b\": configurable may only be set to False for attributes of symbolic macros",
	)

	t.Run("Output", func(t *testing.T) {
		// Outputs are never configurable.
		globals, err := execGlobals("OUTPUT = attr.output()\nOUTPUT_LIST = attr.output_list()\n")
		require.NoError(t, err)
		for _, name := range []string{"OUTPUT", "OUTPUT_LIST"} {
			encodedAttr, err := encodeValueView(globals[name].(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(newTestThread(t), nil, nil, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{}))
			require.NoError(t, err)
			require.False(t, encodedAttr.Message.GetAttr().GetConfigurable())
		}
	})

	t.Run("Encode", func(t *testing.T) {
		// Whether an attribute is configurable should be
		// preserved when encoding and decoding it.
		for _, configurable := range []bool{true, false} {
			encodedAttr, err := encodeValueView(model_starlark.NewAttr[object.LocalReference, model_core.CreatedObjectTree](
				model_starlark.NewStringAttrType[object.LocalReference, model_core.CreatedObjectTree](nil),
				/* defaultValue = */ nil,
				configurable,
			).EncodeValue(newTestThread(t), nil, nil, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{}))
			require.NoError(t, err)
			require.Equal(t, configurable, encodedAttr.Message.GetAttr().GetConfigurable())

			thread := newTestThread(t)
			thread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{})
			decodedAttr, err := model_starlark.DecodeValue[object.LocalReference, model_core.CreatedObjectTree](
				thread,
				model_core.NewSimpleMessage[object.LocalReference](encodedAttr.Message),
				nil,
			)
			require.NoError(t, err)
			reencodedAttr, err := encodeValueView(decodedAttr.(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(thread, nil, nil, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{}))
			require.NoError(t, err)
			protorecordtest.RequireEqual(t, encodedAttr.Message, reencodedAttr.Message)
		}
	})
}

func TestAttrAllowEmpty(t *testing.T) {
	execGlobals := func(code string) (map[string]eval.Value, error) {
		return execBzlFile(
			newTestThread(t),
			util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl")),
			code,
			nil,
		)
	}
	encode := func(t *testing.T, value eval.Value) model_starlark_pb.AttrView {
		encodedValue, err := encodeValueView(value.(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(newTestThread(t), nil, nil, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{}))
		require.NoError(t, err)
		return encodedValue.Message.GetAttr()
	}

	for _, function := range []string{
		"int_list",
		"label_keyed_string_dict",
		"label_list",
		"output_list",
		"string_dict",
		"string_keyed_label_dict",
		"string_list",
		"string_list_dict",
	} {
		t.Run(function, func(t *testing.T) {
			globals, err := execGlobals(fmt.Sprintf(
				"DEFAULT = attr.%s()\nALLOWED = attr.%s(allow_empty = True)\nDISALLOWED = attr.%s(allow_empty = False)\n",
				function, function, function,
			))
			require.NoError(t, err)
			repr, err := eval.Repr(newTestThread(t), globals["DEFAULT"])
			require.NoError(t, err)
			require.Equal(t, "<attr."+function+">", repr)

			// Empty values should be permitted by default,
			// like in Bazel.
			for name, expectedAllowEmpty := range map[string]bool{
				"DEFAULT":    true,
				"ALLOWED":    true,
				"DISALLOWED": false,
			} {
				encodedAttr := encode(t, globals[name])
				compositeOptions, ok := model_starlark.GetAttrCompositeOptions(encodedAttr)
				require.True(t, ok)
				require.Equal(t, expectedAllowEmpty, compositeOptions.GetAllowEmpty(), name)

				// The option should be preserved when
				// decoding and reencoding the attr.
				thread := newTestThread(t)
				thread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{})
				decodedAttr, err := model_starlark.DecodeValue[object.LocalReference, model_core.CreatedObjectTree](
					thread,
					model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView]((&model_starlark_pb.ValueBuilder{}).
						SetAttr(protorecordtest.EmbedWithSameLinks(encodedAttr)))),
					nil,
				)
				require.NoError(t, err)
				protorecordtest.RequireEqual(t, encodedAttr, encode(t, decodedAttr))
			}
		})
	}

	t.Run("PositionalArguments", func(t *testing.T) {
		// Like in Bazel, attr.int_list() and attr.string_list()
		// accept mandatory and allow_empty as positional
		// arguments. Other functions only accept allow_empty.
		globals, err := execGlobals(
			"INT_LIST = attr.int_list(True, False)\n" +
				"STRING_LIST = attr.string_list(True, False)\n" +
				"STRING_DICT = attr.string_dict(False)\n",
		)
		require.NoError(t, err)
		for _, name := range []string{"INT_LIST", "STRING_LIST"} {
			encodedAttr := encode(t, globals[name])
			require.False(t, encodedAttr.GetDefault().IsSet(), name)
			compositeOptions, _ := model_starlark.GetAttrCompositeOptions(encodedAttr)
			require.False(t, compositeOptions.GetAllowEmpty(), name)
			require.True(t, encodedAttr.GetConfigurable(), name)
		}
		compositeOptions, _ := model_starlark.GetAttrCompositeOptions(encode(t, globals["STRING_DICT"]))
		require.False(t, compositeOptions.GetAllowEmpty())
	})

	t.Run("NonComposite", func(t *testing.T) {
		_, ok := model_starlark.GetAttrCompositeOptions(model_core.MustBuildView[model_starlark_pb.AttrView]((&model_starlark_pb.AttrBuilder{}).
			SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).Build())))
		require.False(t, ok)
	})
}

func TestAttrValues(t *testing.T) {
	// The list of allowed values of attr.int() and attr.string()
	// should be preserved when encoding and decoding attrs.
	globals, err := execBzlFile(
		newTestThread(t),
		util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl")),
		"INT = attr.int(values = [1, 2])\nSTRING = attr.string(mandatory = True, values = [\"a\", \"b\"])\n",
		nil,
	)
	require.NoError(t, err)
	for name, expectedType := range map[string]*model_starlark_pb.AttrBuilder{
		"INT": (&model_starlark_pb.AttrBuilder{}).
			SetInt((&model_starlark_pb.Attr_IntTypeBuilder{}).
				SetValues(protorecord.BuildRepeatedInt[int32](1, 2)).Build()),
		"STRING": (&model_starlark_pb.AttrBuilder{}).
			SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).
				SetValues(protorecord.BuildRepeatedString("a", "b")).Build()),
	} {
		encodedValue, err := encodeValueView(globals[name].(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(newTestThread(t), nil, nil, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{}))
		require.NoError(t, err)
		encodedAttr := encodedValue.Message.GetAttr()
		// Only compare the type of the attr, ignoring the
		// default value (field 1) and whether it is
		// configurable (field 15).
		protorecordtest.RequireEqual(t, expectedType, protorecord.NewValidatedMessage(protorecordtest.WithoutFields(t, encodedAttr.Raw(), 1, 15)))

		thread := newTestThread(t)
		thread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{})
		decodedAttr, err := model_starlark.DecodeValue[object.LocalReference, model_core.CreatedObjectTree](
			thread,
			model_core.NewSimpleMessage[object.LocalReference](encodedValue.Message),
			nil,
		)
		require.NoError(t, err)
		reencodedValue, err := encodeValueView(decodedAttr.(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(thread, nil, nil, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{}))
		require.NoError(t, err)
		protorecordtest.RequireEqual(t, encodedValue.Message, reencodedValue.Message)
	}
}

func TestAttrProviders(t *testing.T) {
	encodeProviders := func(t *testing.T, providers string) protorecord.RepeatedMessage[model_starlark_pb.ProviderSetView] {
		globals, err := execBzlFile(
			newTestThread(t),
			util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl")),
			"A = provider()\nB = provider()\nC = provider()\nATTR = attr.label_list(providers = "+providers+")\n",
			nil,
		)
		require.NoError(t, err)
		encodedAttr, err := encodeValueView(globals["ATTR"].(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(newTestThread(t), nil, nil, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{}))
		require.NoError(t, err)
		return encodedAttr.Message.GetAttr().GetLabelList().GetListValueOptions().GetProviders()
	}
	newProviderSet := func(providerIdentifiers ...string) *model_starlark_pb.ProviderSetBuilder {
		return (&model_starlark_pb.ProviderSetBuilder{}).
			SetProviderIdentifiers(protorecord.BuildRepeatedString(providerIdentifiers...))
	}

	t.Run("Default", func(t *testing.T) {
		// Not specifying any providers yields a single empty
		// set, which is satisfied by any target.
		providerSets := encodeProviders(t, "[]")
		require.Equal(t, 1, providerSets.Len())
		protorecordtest.RequireEqual(t, newProviderSet(), providerSets.At(0))
	})

	t.Run("FlatList", func(t *testing.T) {
		// A flat list of providers corresponds to a single set.
		// Providers in a set are sorted and deduplicated.
		protorecordtest.RequireEqual(
			t,
			newProviderSet("@@rules+//:defs.bzl%A", "@@rules+//:defs.bzl%B"),
			encodeProviders(t, "[B, A, B]").At(0),
		)
	})

	t.Run("NestedLists", func(t *testing.T) {
		// Sets are sorted and deduplicated as well.
		providerSets := encodeProviders(t, "[[C], [B, A], [A, B]]")
		require.Equal(t, 2, providerSets.Len())
		protorecordtest.RequireEqual(t, newProviderSet("@@rules+//:defs.bzl%A", "@@rules+//:defs.bzl%B"), providerSets.At(0))
		protorecordtest.RequireEqual(t, newProviderSet("@@rules+//:defs.bzl%C"), providerSets.At(1))
	})

	t.Run("Supersets", func(t *testing.T) {
		// Sets that are a superset of another set are
		// redundant, and should be removed.
		providerSets := encodeProviders(t, "[[A, B, C], [B], [A, C], [C, B]]")
		require.Equal(t, 2, providerSets.Len())
		protorecordtest.RequireEqual(t, newProviderSet("@@rules+//:defs.bzl%A", "@@rules+//:defs.bzl%C"), providerSets.At(0))
		protorecordtest.RequireEqual(t, newProviderSet("@@rules+//:defs.bzl%B"), providerSets.At(1))
	})

	t.Run("EmptySet", func(t *testing.T) {
		// An empty set is satisfied by any target, meaning that
		// it subsumes all other sets.
		providerSets := encodeProviders(t, "[[A], []]")
		require.Equal(t, 1, providerSets.Len())
		protorecordtest.RequireEqual(t, newProviderSet(), providerSets.At(0))
	})

	t.Run("UnnamedProvider", func(t *testing.T) {
		// Providers are named when they are assigned to a
		// global. Providers that are not assigned to a global
		// can't be referenced by identifier.
		_, err := execBzlFile(
			newTestThread(t),
			util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl")),
			"ATTR = attr.label_list(providers = [provider()])\n",
			nil,
		)
		require.ErrorContains(t, err, "attr.label_list: for parameter providers: provider does not have a name")
	})
}

func TestAttrSkipAnalysisTimeFileTypeCheck(t *testing.T) {
	encodeAllowFiles := func(t *testing.T, code string) model_starlark_pb.Attr_AllowFilesView {
		globals, err := execBzlFile(
			newTestThread(t),
			util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl")),
			"ATTR = "+code+"\n",
			nil,
		)
		require.NoError(t, err)
		encodedAttr, err := encodeValueView(globals["ATTR"].(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(newTestThread(t), nil, nil, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{}))
		require.NoError(t, err)
		attr := encodedAttr.Message.GetAttr()
		if labelList := attr.GetLabelList(); labelList.IsSet() {
			return labelList.GetListValueOptions().GetAllowFiles()
		}
		return attr.GetLabel().GetValueOptions().GetAllowFiles()
	}

	t.Run("WithoutFlag", func(t *testing.T) {
		require.NotEmpty(t, encodeAllowFiles(t, `attr.label_list(allow_files = [".cc"])`).GetFilenamePattern())
	})

	t.Run("Extensions", func(t *testing.T) {
		// The flag causes file extensions to be discarded, as
		// if allow_files = True was provided.
		protorecordtest.RequireEqual(
			t,
			&model_starlark_pb.Attr_AllowFilesBuilder{},
			encodeAllowFiles(t, `attr.label_list(allow_files = [".cc"], flags = ["SKIP_ANALYSIS_TIME_FILETYPE_CHECK"])`),
		)
		protorecordtest.RequireEqual(
			t,
			&model_starlark_pb.Attr_AllowFilesBuilder{},
			encodeAllowFiles(t, `attr.label(allow_single_file = [".cc"], flags = ["SKIP_ANALYSIS_TIME_FILETYPE_CHECK"])`),
		)
	})

	t.Run("NoFiles", func(t *testing.T) {
		// File targets remain prohibited.
		require.False(t, encodeAllowFiles(t, `attr.label_list(flags = ["SKIP_ANALYSIS_TIME_FILETYPE_CHECK"])`).IsSet())
	})
}

func TestSubruleAttrs(t *testing.T) {
	exec := func(code string) error {
		_, err := execBzlFile(
			newTestThread(t),
			util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl")),
			"def _impl(ctx):\n    pass\n"+code,
			nil,
		)
		return err
	}

	t.Run("Valid", func(t *testing.T) {
		require.NoError(t, exec(`subrule(implementation = _impl, attrs = {
    "_a": attr.label(),
    "_b": attr.label(cfg = "exec", executable = True),
    "_c": attr.label_list(cfg = config.none()),
})`))
	})

	t.Run("Public", func(t *testing.T) {
		require.ErrorContains(
			t,
			exec(`subrule(implementation = _impl, attrs = {"a": attr.label()})`),
			"attr \"a\": subrule attrs must be private",
		)
	})

	t.Run("NonLabel", func(t *testing.T) {
		require.ErrorContains(
			t,
			exec(`subrule(implementation = _impl, attrs = {"_a": attr.string()})`),
			"attr \"_a\": subrule attrs must be of type label or label_list, not string",
		)
	})

	t.Run("Mandatory", func(t *testing.T) {
		require.ErrorContains(
			t,
			exec(`subrule(implementation = _impl, attrs = {"_a": attr.label(mandatory = True)})`),
			"attr \"_a\": subrule attrs must have a default value",
		)
	})

	t.Run("UserDefinedTransition", func(t *testing.T) {
		require.ErrorContains(
			t,
			exec(`
def _transition_impl(settings, attr):
    return {}

_transition = transition(implementation = _transition_impl, inputs = [], outputs = [])

subrule(implementation = _impl, attrs = {"_a": attr.label(cfg = _transition)})`),
			"attr \"_a\": subrule attrs cannot use user-defined transitions",
		)
	})
}

func TestVisitAttrValueLabels(t *testing.T) {
	labelValue := func(l string) *model_starlark_pb.ValueBuilder {
		return (&model_starlark_pb.ValueBuilder{}).
			SetLabel(l)
	}
	strValue := func(s string) *model_starlark_pb.ValueBuilder {
		return newStringValue(s)
	}
	visitLabels := func(value *model_starlark_pb.ValueBuilder) []string {
		var labels []string
		require.NoError(t, model_starlark.VisitAttrValueLabels(
			t.Context(),
			&model_starlark.ValueReaders[object.LocalReference]{},
			model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView](value)),
			func(l label.ResolvedLabel) error {
				labels = append(labels, l.String())
				return nil
			},
		))
		return labels
	}

	t.Run("Label", func(t *testing.T) {
		require.Equal(t, []string{"@@a+//:b"}, visitLabels(labelValue("@@a+//:b")))
	})

	t.Run("List", func(t *testing.T) {
		require.Equal(t, []string{"@@a+//:b", "@@a+//:c"}, visitLabels((&model_starlark_pb.ValueBuilder{}).
			SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
				SetElements(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
					SetLeaf(labelValue("@@a+//:b").Build()).Build(), (&model_starlark_pb.ValueListBuilder{}).
					SetLeaf(labelValue("@@a+//:c").Build()).Build())).Build())))
	})

	t.Run("Dict", func(t *testing.T) {
		// Labels may be contained in both keys (e.g.,
		// attr.label_keyed_string_dict()) and values (e.g.,
		// attr.string_keyed_label_dict()).
		require.Equal(t, []string{"@@a+//:b", "@@a+//:c"}, visitLabels((&model_starlark_pb.ValueBuilder{}).
			SetDict((&model_starlark_pb.DictBuilder{}).
				SetEntries(protorecord.BuildRepeatedMessage((&model_starlark_pb.Dict_EntryNodeBuilder{}).
					SetLeaf((&model_starlark_pb.Dict_EntryBuilder{}).
						SetKey(labelValue("@@a+//:b").Build()).
						SetValue(strValue("x").Build()).Build()).Build(), (&model_starlark_pb.Dict_EntryNodeBuilder{}).
					SetLeaf((&model_starlark_pb.Dict_EntryBuilder{}).
						SetKey(strValue("y").Build()).
						SetValue(labelValue("@@a+//:c").Build()).Build()).Build())).Build())))
	})

	t.Run("InvalidLabel", func(t *testing.T) {
		require.ErrorContains(t, model_starlark.VisitAttrValueLabels(
			t.Context(),
			&model_starlark.ValueReaders[object.LocalReference]{},
			model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView](labelValue("foo"))),
			func(l label.ResolvedLabel) error {
				return nil
			},
		), "invalid label \"foo\": ")
	})

	t.Run("NoLabels", func(t *testing.T) {
		// Values that can't contain labels, and functions
		// that compute default values, should be ignored.
		require.Empty(t, visitLabels(strValue("x")))
		require.Empty(t, visitLabels((&model_starlark_pb.ValueBuilder{}).
			SetFunction((&model_starlark_pb.FunctionBuilder{}).Build())))
	})
}
