package starlark_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestBuildSettingScopeUnpackerInto(t *testing.T) {
	ctrl := gomock.NewController(t)
	unpacker := model_starlark.NewBuildSettingScopeUnpackerInto[object.LocalReference, model_core.CreatedObjectTree](
		util.Must(label.NewCanonicalPackage("@@main+//foo")),
	)
	newThread := func() *eval.Thread {
		thread := newTestThread(t)
		thread.SetLocal(model_starlark.LabelResolverKey, NewMockLabelResolver(ctrl))
		return thread
	}

	t.Run("Success", func(t *testing.T) {
		for input, expected := range map[string]*model_starlark_pb.BuildSettingScopeBuilder{
			"target": (&model_starlark_pb.BuildSettingScopeBuilder{}).
				SetTarget((&wellknown.EmptyBuilder{}).Build()),
			"project": (&model_starlark_pb.BuildSettingScopeBuilder{}).
				SetProject((&wellknown.EmptyBuilder{}).Build()),
			"universal": (&model_starlark_pb.BuildSettingScopeBuilder{}).
				SetUniversal((&wellknown.EmptyBuilder{}).Build()),
			"exec:--:host_flag": (&model_starlark_pb.BuildSettingScopeBuilder{}).
				SetExec("@@main+//foo:host_flag"),
			"exec:--//bar:host": (&model_starlark_pb.BuildSettingScopeBuilder{}).
				SetExec("@@main+//bar:host"),
			"exec:--@@other+//:baz": (&model_starlark_pb.BuildSettingScopeBuilder{}).
				SetExec("@@other+//:baz"),
		} {
			var scope *model_starlark_pb.BuildSettingScopeBuilder
			require.NoError(t, unpacker.UnpackInto(newThread(), eval.String(input), &scope), input)
			protorecordtest.RequireEqual(t, expected, scope)
		}
	})

	t.Run("Canonicalize", func(t *testing.T) {
		v, err := unpacker.Canonicalize(newThread(), eval.String("exec:--:host_flag"))
		require.NoError(t, err)
		require.Equal(t, eval.String("exec:--@@main+//foo:host_flag"), v)
	})

	t.Run("Failure", func(t *testing.T) {
		for _, input := range []eval.Value{
			eval.String(""),
			eval.String("default"),
			eval.String("Target"),
			eval.String("exec:--"),
			eval.MakeInt(42),
		} {
			var scope *model_starlark_pb.BuildSettingScopeBuilder
			require.Error(t, unpacker.UnpackInto(newThread(), input, &scope), util.Must(eval.Repr(newThread(), input)))
		}
	})
}
