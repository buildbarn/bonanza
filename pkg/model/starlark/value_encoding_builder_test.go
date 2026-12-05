package starlark_test

import (
	"math/big"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestEncodeValueMatchesProto(t *testing.T) {
	// Values that are constructed using builders must be marshaled
	// identically to the equivalent regular messages. This
	// includes members of oneofs containing zero values, which
	// protobuf-go always emits.
	options := &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.NoopReferenceMetadata]{
		ObjectEncoder:            model_encoding.NewChainedDeterministicBinaryEncoder(nil),
		ObjectChunkingParameters: util.Must(chunking.NewParameters(1024, 8*1024, object.SHA256V1ReferenceFormat)),
	}
	for _, tc := range []struct {
		name     string
		value    eval.Value
		expected *model_starlark_pb.ValueBuilder
	}{
		{"None", eval.None, (&model_starlark_pb.ValueBuilder{}).
			SetNone((&wellknown.EmptyBuilder{}).Build())},
		{"False", eval.False, (&model_starlark_pb.ValueBuilder{}).
			SetBool(false)},
		{"True", eval.True, (&model_starlark_pb.ValueBuilder{}).
			SetBool(true)},
		{"Zero", eval.MakeInt(0), (&model_starlark_pb.ValueBuilder{}).
			SetInt(model_starlark.EncodeInt(big.NewInt(0)))},
		{"Negative", eval.MakeInt(-42), (&model_starlark_pb.ValueBuilder{}).
			SetInt(model_starlark.EncodeInt(big.NewInt(-42)))},
		{"EmptyTuple", eval.NewTuple(nil), (&model_starlark_pb.ValueBuilder{}).
			SetTuple((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).Build())},
		{"EmptyList", eval.NewList(nil), (&model_starlark_pb.ValueBuilder{}).
			SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).Build())},
		{"NestedTuple", eval.NewTuple([]eval.Value{eval.False, eval.NewTuple([]eval.Value{eval.None})}), (&model_starlark_pb.ValueBuilder{}).
			SetTuple((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
				SetElements(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
					SetLeaf((&model_starlark_pb.ValueBuilder{}).
						SetBool(false).Build()).Build(), (&model_starlark_pb.ValueListBuilder{}).
					SetLeaf((&model_starlark_pb.ValueBuilder{}).
						SetTuple((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
							SetElements(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
								SetLeaf((&model_starlark_pb.ValueBuilder{}).
									SetNone((&wellknown.EmptyBuilder{}).Build()).Build()).Build())).Build()).Build()).Build())).Build())},
		{"ListOfFalse", eval.NewList([]eval.Value{eval.False}), (&model_starlark_pb.ValueBuilder{}).
			SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
				SetElements(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
					SetLeaf((&model_starlark_pb.ValueBuilder{}).
						SetBool(false).Build()).Build())).Build())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := model_starlark.EncodeValue(newTestThread(t), tc.value, nil, nil, options)
			require.NoError(t, err)
			protorecordtest.RequireEqualBuilders(t, tc.expected, encoded.Message)
		})
	}
}
