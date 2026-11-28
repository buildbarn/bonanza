package analysis

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"

	"github.com/stretchr/testify/require"
)

func TestParseAspectParameterValue(t *testing.T) {
	boolAttr := (&model_starlark_pb.NamedAttrBuilder{}).
		SetName("flag").
		SetAttr((&model_starlark_pb.AttrBuilder{}).
			SetBool((&wellknown.EmptyBuilder{}).Build()).Build())
	intAttr := (&model_starlark_pb.NamedAttrBuilder{}).
		SetName("count").
		SetAttr((&model_starlark_pb.AttrBuilder{}).
			SetInt((&model_starlark_pb.Attr_IntTypeBuilder{}).Build()).Build())
	stringAttr := (&model_starlark_pb.NamedAttrBuilder{}).
		SetName("mode").
		SetAttr((&model_starlark_pb.AttrBuilder{}).
			SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).Build()).Build())

	t.Run("Bool", func(t *testing.T) {
		for _, value := range []string{"true", "True", "1"} {
			v, err := parseAspectParameterValue(protoToView[model_starlark_pb.NamedAttrView](boolAttr), value)
			require.NoError(t, err)
			require.Equal(t, eval.True, v)
		}
		for _, value := range []string{"false", "False", "0"} {
			v, err := parseAspectParameterValue(protoToView[model_starlark_pb.NamedAttrView](boolAttr), value)
			require.NoError(t, err)
			require.Equal(t, eval.False, v)
		}
		_, err := parseAspectParameterValue(protoToView[model_starlark_pb.NamedAttrView](boolAttr), "yes")
		require.EqualError(t, err, "value \"yes\" of parameter \"flag\" is not a valid boolean value")
	})

	t.Run("Int", func(t *testing.T) {
		v, err := parseAspectParameterValue(protoToView[model_starlark_pb.NamedAttrView](intAttr), "-42")
		require.NoError(t, err)
		require.Equal(t, eval.MakeInt(-42), v)

		_, err = parseAspectParameterValue(protoToView[model_starlark_pb.NamedAttrView](intAttr), "4294967296")
		require.EqualError(t, err, "value \"4294967296\" of parameter \"count\" is not a valid integer value")
	})

	t.Run("String", func(t *testing.T) {
		v, err := parseAspectParameterValue(protoToView[model_starlark_pb.NamedAttrView](stringAttr), "fast")
		require.NoError(t, err)
		require.Equal(t, eval.String("fast"), v)
	})
}
