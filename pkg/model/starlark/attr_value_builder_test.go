package starlark_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/stretchr/testify/require"
)

func TestAttrValueBuilder(t *testing.T) {
	str := func(s string) *model_starlark_pb.ValueBuilder { return newStringValue(s) }
	labelValue := func(s string) *model_starlark_pb.ValueBuilder {
		return (&model_starlark_pb.ValueBuilder{}).
			SetLabel(s)
	}
	list := func(values ...*model_starlark_pb.ValueBuilder) *model_starlark_pb.ValueBuilder {
		elements := make([]protorecord.Built[model_starlark_pb.ValueListView], 0, len(values))
		for _, value := range values {
			elements = append(elements, (&model_starlark_pb.ValueListBuilder{}).
				SetLeaf(value.Build()).Build())
		}
		return (&model_starlark_pb.ValueBuilder{}).SetList(
			(&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).SetElements(protorecord.BuildRepeatedMessage(elements...)).Build(),
		)
	}
	dict := func(keysAndValues ...*model_starlark_pb.ValueBuilder) *model_starlark_pb.ValueBuilder {
		entries := make([]protorecord.Built[model_starlark_pb.Dict_EntryNodeView], 0, len(keysAndValues)/2)
		for i := 0; i < len(keysAndValues); i += 2 {
			entries = append(entries, (&model_starlark_pb.Dict_EntryNodeBuilder{}).
				SetLeaf((&model_starlark_pb.Dict_EntryBuilder{}).
					SetKey(keysAndValues[i].Build()).
					SetValue(keysAndValues[i+1].Build()).Build()).Build())
		}
		return (&model_starlark_pb.ValueBuilder{}).SetDict(
			(&model_starlark_pb.DictBuilder{}).SetEntries(protorecord.BuildRepeatedMessage(entries...)).Build(),
		)
	}

	threadOptions := &model_starlark.ValueDecodingOptions[object.LocalReference]{
		Readers: &model_starlark.ValueReaders[object.LocalReference]{},
		LabelCreator: func(label.ResolvedLabel) (eval.Value, error) {
			return eval.String("from thread options"), nil
		},
	}
	newThread := func() *eval.Thread {
		thread := eval.NewThread(t.Context(), eval.Universe())
		thread.SetLocal(model_starlark.ValueDecodingOptionsKey, threadOptions)
		return thread
	}
	partOptions := &model_starlark.ValueDecodingOptions[object.LocalReference]{
		Readers: &model_starlark.ValueReaders[object.LocalReference]{},
		LabelCreator: func(resolvedLabel label.ResolvedLabel) (eval.Value, error) {
			return eval.String("target " + resolvedLabel.String()), nil
		},
	}
	decode := func(t *testing.T, thread *eval.Thread, value *model_starlark_pb.ValueBuilder) model_starlark.AttrValuePart {
		part, err := model_starlark.DecodeAttrValuePart[object.LocalReference, model_core.NoopReferenceMetadata](
			thread,
			model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView](value)),
			partOptions,
		)
		require.NoError(t, err)
		return part
	}
	build := func(t *testing.T, thread *eval.Thread, values ...*model_starlark_pb.ValueBuilder) (eval.Value, error) {
		var b model_starlark.AttrValueBuilder
		for _, value := range values {
			if err := b.Add(thread, decode(t, thread, value)); err != nil {
				return nil, err
			}
		}
		return b.Build(thread)
	}
	repr := func(t *testing.T, thread *eval.Thread, value eval.Value) string {
		s, err := eval.Repr(thread, value)
		require.NoError(t, err)
		return s
	}

	t.Run("Empty", func(t *testing.T) {
		thread := newThread()
		value, err := build(t, thread)
		require.NoError(t, err)
		require.Nil(t, value)
	})

	t.Run("ConcatenateLists", func(t *testing.T) {
		thread := newThread()
		value, err := build(t, thread, list(str("a"), str("b")), list(), list(str("c")))
		require.NoError(t, err)
		require.Equal(t, `["a", "b", "c"]`, repr(t, thread, value))

		// The resulting value should be immutable.
		require.ErrorContains(t, value.(eval.List).Append(thread, eval.None), "frozen")
	})

	t.Run("ConcatenateDicts", func(t *testing.T) {
		// Similar to the | operator, later entries should
		// overwrite earlier ones, while preserving their
		// position.
		thread := newThread()
		value, err := build(t, thread, dict(str("a"), str("1"), str("b"), str("2")), dict(str("c"), str("3"), str("a"), str("4")))
		require.NoError(t, err)
		require.Equal(t, `{"a": "4", "b": "2", "c": "3"}`, repr(t, thread, value))
		require.ErrorContains(t, value.(eval.Dict).SetKey(thread, eval.None, eval.None), "frozen")
	})

	t.Run("ConcatenateStrings", func(t *testing.T) {
		thread := newThread()
		value, err := build(t, thread, str("a"), str("b"), str("c"))
		require.NoError(t, err)
		require.Equal(t, eval.String("abc"), value)
	})

	t.Run("IncompatibleTypes", func(t *testing.T) {
		thread := newThread()
		_, err := build(t, thread, list(str("a")), str("b"))
		require.Error(t, err)
	})

	t.Run("Labels", func(t *testing.T) {
		// Labels should be converted using the provided
		// options, both when they are the value itself and when
		// they are contained in a list or dict. The options of
		// the thread should be left untouched.
		thread := newThread()
		for value, expected := range map[*model_starlark_pb.ValueBuilder]string{
			labelValue("@@a+//:b"):                 `"target @@a+//:b"`,
			list(labelValue("@@a+//:b")):           `["target @@a+//:b"]`,
			dict(labelValue("@@a+//:b"), str("c")): `{"target @@a+//:b": "c"}`,
			dict(str("c"), labelValue("@@a+//:b")): `{"c": "target @@a+//:b"}`,
		} {
			built, err := build(t, thread, value)
			require.NoError(t, err)
			require.Equal(t, expected, repr(t, thread, built))
		}
		require.Same(t, threadOptions, thread.Local(model_starlark.ValueDecodingOptionsKey))
	})

	t.Run("NestedLists", func(t *testing.T) {
		// Values of attributes of type string_list_dict contain
		// nested lists, which should remain readable.
		thread := newThread()
		value, err := build(t, thread, dict(str("a"), list(str("b"), str("c"))))
		require.NoError(t, err)
		require.Equal(t, `{"a": ["b", "c"]}`, repr(t, thread, value))
	})

	t.Run("AsList", func(t *testing.T) {
		thread := newThread()
		none := (&model_starlark_pb.ValueBuilder{}).
			SetNone((&wellknown.EmptyBuilder{}).Build())

		for _, tc := range []struct {
			value    *model_starlark_pb.ValueBuilder
			omitNone bool
			expected string
		}{
			{str("a"), false, `["a"]`},
			{str("a"), true, `["a"]`},
			{none, false, `[None]`},
			{none, true, `[]`},
		} {
			part, err := decode(t, thread, tc.value).AsList(thread, tc.omitNone)
			require.NoError(t, err)
			value, err := part.Value(thread)
			require.NoError(t, err)
			require.Equal(t, tc.expected, repr(t, thread, value))
		}
	})

	t.Run("SamePartInMultipleBuilders", func(t *testing.T) {
		// Extending one builder should not affect the other,
		// even though both started out using the same part.
		thread := newThread()
		part := decode(t, thread, list(str("a")))
		var b1, b2 model_starlark.AttrValueBuilder
		require.NoError(t, b1.Add(thread, part))
		require.NoError(t, b2.Add(thread, part))
		require.NoError(t, b1.Add(thread, decode(t, thread, list(str("b")))))
		require.NoError(t, b2.Add(thread, decode(t, thread, list(str("c")))))

		v1, err := b1.Build(thread)
		require.NoError(t, err)
		v2, err := b2.Build(thread)
		require.NoError(t, err)
		require.Equal(t, `["a", "b"]`, repr(t, thread, v1))
		require.Equal(t, `["a", "c"]`, repr(t, thread, v2))
	})
}
