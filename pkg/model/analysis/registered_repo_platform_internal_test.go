package analysis

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	"bonanza.build/pkg/storage/object"

	"github.com/stretchr/testify/require"
)

// testCreatedObjectReader reads objects that are referenced through
// model_core.CreatedObjectTree, meaning no storage is needed.
type testCreatedObjectReader struct{}

func (testCreatedObjectReader) ReadObject(ctx context.Context, reference model_core.CreatedObjectTree) (model_core.Message[[]byte, model_core.CreatedObjectTree], error) {
	return model_core.NewMessage(reference.GetPayload(), object.OutgoingReferencesList[model_core.CreatedObjectTree](reference.Metadata)), nil
}

// testExistingObjectCapturer captures existing objects referenced
// through model_core.CreatedObjectTree, by returning them as is.
type testExistingObjectCapturer struct{}

func (testExistingObjectCapturer) CaptureExistingObject(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
	return reference
}

// builtToView converts a built list of environment variables to a view.
func builtToView(list protorecord.Built[protorecord.RepeatedMessage[model_command_pb.EnvironmentVariableListView]]) protorecord.RepeatedMessage[model_command_pb.EnvironmentVariableListView] {
	return protorecord.ToView((&list_pb.ListBuilder[model_command_pb.EnvironmentVariableListView]{}).SetElements(list).Build()).GetElements()
}

func TestRepoPlatformEnviron(t *testing.T) {
	ctx := t.Context()
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
	referenceFormat := object.SHA256V1ReferenceFormat

	newEnviron := func(t *testing.T, environment map[string]string) repoPlatformEnviron[model_core.CreatedObjectTree] {
		list, err := convertDictToEnvironmentVariableList(
			ctx,
			environment,
			encoder,
			referenceFormat,
			model_core.CreatedObjectCapturerFunc[model_core.CreatedObjectTree](func(ctx context.Context, createdObject model_core.CreatedObject[model_core.CreatedObjectTree]) (model_core.CreatedObjectTree, error) {
				return model_core.CreatedObjectTree(createdObject), nil
			}),
		)
		require.NoError(t, err)
		_, metadata := list.Patcher.SortAndSetReferences()
		root := builtToView(list.Message)
		return repoPlatformEnviron[model_core.CreatedObjectTree]{
			root: model_core.NewMessage(root, object.OutgoingReferencesList[model_core.CreatedObjectTree](metadata)),
			reader: model_parser.LookupParsedObjectReader(
				model_parser.NewParsedObjectPoolIngester[model_core.CreatedObjectTree](nil, testCreatedObjectReader{}),
				model_parser.NewChainedObjectParser(
					model_parser.NewEncodedObjectParser[model_core.CreatedObjectTree](encoder),
					model_parser.NewProtoObjectParser[model_core.CreatedObjectTree, list_pb.ListView[model_command_pb.EnvironmentVariableListView]](),
				),
			),
		}
	}

	t.Run("Empty", func(t *testing.T) {
		environ := newEnviron(t, map[string]string{})

		environment, err := environ.toMap(ctx)
		require.NoError(t, err)
		require.Empty(t, environment)
		require.Zero(t, builtToView(embedRepoPlatformEnviron(environ, testExistingObjectCapturer{}).Message).Len())
	})

	t.Run("Small", func(t *testing.T) {
		environ := newEnviron(t, map[string]string{
			"HOME": "/home/user",
			"PATH": "/bin:/usr/bin",
		})

		environment, err := environ.toMap(ctx)
		require.NoError(t, err)
		require.Equal(t, map[string]string{
			"HOME": "/home/user",
			"PATH": "/bin:/usr/bin",
		}, environment)
		require.Equal(t, 2, builtToView(embedRepoPlatformEnviron(environ, testExistingObjectCapturer{}).Message).Len())
	})

	t.Run("MultipleLevels", func(t *testing.T) {
		// Use enough environment variables that the B-tree
		// spans multiple objects, so that parent nodes need to
		// be followed.
		want := map[string]string{}
		for i := range 2000 {
			want[fmt.Sprintf("VAR_%04d", i)] = strings.Repeat(fmt.Sprintf("%04d", i), 25)
		}
		environ := newEnviron(t, want)
		require.Less(t, environ.root.Message.Len(), len(want))

		environment, err := environ.toMap(ctx)
		require.NoError(t, err)
		require.Equal(t, want, environment)

		// Embedding copies the root of the B-tree as is.
		embedded := embedRepoPlatformEnviron(environ, testExistingObjectCapturer{})
		embedded.Patcher.SortAndSetReferences()
		require.Equal(t, environ.root.Message.Len(), builtToView(embedded.Message).Len())
	})
}
