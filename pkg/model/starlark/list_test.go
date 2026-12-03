package starlark_test

import (
	"context"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"

	"github.com/stretchr/testify/require"
)

func TestAllListLeafElements(t *testing.T) {
	strValue := func(s string) *model_starlark_pb.ValueBuilder {
		return newStringValue(s)
	}
	rootList := model_core.NewSimpleMessage[object.LocalReference](listElementsToViews([]*model_starlark_pb.ValueListBuilder{
		(&model_starlark_pb.ValueListBuilder{}).
			SetLeaf(strValue("a").Build()),
		(&model_starlark_pb.ValueListBuilder{}).
			SetLeaf(strValue("b").Build()),
		{},
	}))

	for name, allElements := range map[string]func(errOut *error) func(yield func(model_core.Message[model_starlark_pb.ValueView, object.LocalReference]) bool){
		"AllListLeafElements": func(errOut *error) func(yield func(model_core.Message[model_starlark_pb.ValueView, object.LocalReference]) bool) {
			return model_starlark.AllListLeafElements(t.Context(), nil, rootList, errOut)
		},
		"AllListLeafElementsSkippingDuplicateParents": func(errOut *error) func(yield func(model_core.Message[model_starlark_pb.ValueView, object.LocalReference]) bool) {
			return model_starlark.AllListLeafElementsSkippingDuplicateParents(t.Context(), nil, rootList, map[model_core.Decodable[object.LocalReference]]struct{}{}, errOut)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Run("InvalidElement", func(t *testing.T) {
				// Errors raised while processing
				// elements should be reported, as
				// opposed to the list being truncated.
				var values []string
				var errIter error
				for value := range allElements(&errIter) {
					values = append(values, mustGetString(value.Message))
				}
				require.Equal(t, []string{"a", "b"}, values)
				require.EqualError(t, errIter, "node is neither a leaf nor a parent")
			})

			t.Run("StopEarly", func(t *testing.T) {
				// Stopping iteration before reaching
				// the invalid element should not cause
				// an error to be reported.
				var errIter error
				for value := range allElements(&errIter) {
					require.Equal(t, "a", mustGetString(value.Message))
					break
				}
				require.NoError(t, errIter)
			})
		})
	}
}

// newStringValue creates a Value message containing a string that is
// stored inline.
func newStringValue(s string) *model_starlark_pb.ValueBuilder {
	contents := &model_filesystem_pb.MaybeInlineFileContentsBuilder{}
	if s != "" {
		contents.SetContentsInline([]byte(s))
	}
	return (&model_starlark_pb.ValueBuilder{}).
		SetStr(contents.Build())
}

// mustGetString returns the contents of a Value message containing a
// string that is stored inline.
func mustGetString(value model_starlark_pb.ValueView) string {
	s, ok, err := model_starlark.GetString[object.LocalReference](context.Background(), nil, model_core.NewSimpleMessage[object.LocalReference](value), 1<<20)
	if err != nil || !ok {
		panic("value is not a string")
	}
	return s
}

// listElementsToViews converts a list of List.Element messages to
// views, so that they can be provided to functions that iterate lists.
func listElementsToViews(elements []*model_starlark_pb.ValueListBuilder) protorecord.RepeatedMessage[model_starlark_pb.ValueListView] {
	return model_core.MustBuildRepeatedMessage[model_starlark_pb.ValueListView](elements...)
}
