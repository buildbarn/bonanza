package starlark_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"

	"github.com/stretchr/testify/require"
)

func TestAllDictLeafEntries(t *testing.T) {
	strValue := func(s string) *model_starlark_pb.ValueBuilder {
		return newStringValue(s)
	}
	rootDict := model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.DictView]((&model_starlark_pb.DictBuilder{}).
		SetEntries(protorecord.BuildRepeatedMessage((&model_starlark_pb.Dict_EntryNodeBuilder{}).
			SetLeaf((&model_starlark_pb.Dict_EntryBuilder{}).
				SetKey(strValue("a").Build()).
				SetValue(strValue("1").Build()).Build()).Build(), (&model_starlark_pb.Dict_EntryNodeBuilder{}).Build()))))

	t.Run("InvalidEntry", func(t *testing.T) {
		// Errors raised while processing entries should be
		// reported, as opposed to the dict being truncated.
		var keys []string
		var errIter error
		for key := range model_starlark.AllDictLeafEntries(t.Context(), nil, rootDict, &errIter) {
			keys = append(keys, mustGetString(key.Message))
		}
		require.Equal(t, []string{"a"}, keys)
		require.EqualError(t, errIter, "node is neither a leaf nor a parent")
	})

	t.Run("StopEarly", func(t *testing.T) {
		// Stopping iteration before reaching the invalid
		// entry should not cause an error to be reported.
		var errIter error
		for key := range model_starlark.AllDictLeafEntries(t.Context(), nil, rootDict, &errIter) {
			require.Equal(t, "a", mustGetString(key.Message))
			break
		}
		require.NoError(t, errIter)
	})
}
