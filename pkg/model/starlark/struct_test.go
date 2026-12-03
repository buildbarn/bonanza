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

func TestAllStructFields(t *testing.T) {
	strValue := func(s string) *model_starlark_pb.ValueBuilder {
		return newStringValue(s)
	}
	allFieldNames := func(structFields *model_starlark_pb.Struct_FieldsBuilder, errOut *error) []string {
		var names []string
		var structFieldsView model_core.Message[model_starlark_pb.Struct_FieldsView, object.LocalReference]
		if structFields != nil {
			structFieldsView = model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.Struct_FieldsView](structFields))
		}
		for name := range model_starlark.AllStructFields(
			t.Context(),
			nil,
			structFieldsView,
			errOut,
		) {
			names = append(names, name)
		}
		return names
	}

	t.Run("Success", func(t *testing.T) {
		var errIter error
		require.Equal(t, []string{"a", "b"}, allFieldNames((&model_starlark_pb.Struct_FieldsBuilder{}).
			SetKeys(protorecord.BuildRepeatedString("a", "b")).
			SetValues(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
				SetLeaf(strValue("1").Build()).Build(), (&model_starlark_pb.ValueListBuilder{}).
				SetLeaf(strValue("2").Build()).Build())), &errIter))
		require.NoError(t, errIter)
	})

	t.Run("InvalidValue", func(t *testing.T) {
		// Errors raised while processing values should be
		// reported, as opposed to the struct being truncated.
		var errIter error
		require.Equal(t, []string{"a"}, allFieldNames((&model_starlark_pb.Struct_FieldsBuilder{}).
			SetKeys(protorecord.BuildRepeatedString("a", "b")).
			SetValues(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
				SetLeaf(strValue("1").Build()).Build(), (&model_starlark_pb.ValueListBuilder{}).Build())), &errIter))
		require.EqualError(t, errIter, "node is neither a leaf nor a parent")
	})

	t.Run("FewerKeysThanValues", func(t *testing.T) {
		var errIter error
		require.Equal(t, []string{"a"}, allFieldNames((&model_starlark_pb.Struct_FieldsBuilder{}).
			SetKeys(protorecord.BuildRepeatedString("a")).
			SetValues(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
				SetLeaf(strValue("1").Build()).Build(), (&model_starlark_pb.ValueListBuilder{}).
				SetLeaf(strValue("2").Build()).Build())), &errIter))
		require.EqualError(t, errIter, "struct has fewer keys than values")
	})
}
