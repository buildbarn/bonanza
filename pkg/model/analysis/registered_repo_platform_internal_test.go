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
		elements := make([]model_command_pb.EnvironmentVariableListView, 0, len(list.Message))
		for _, element := range list.Message {
			elements = append(elements, protorecord.ToView(element))
		}
		root := protorecord.NewRepeatedFromSlice(elements)
		return repoPlatformEnviron[model_core.CreatedObjectTree]{
			root: model_core.NewMessage(root, object.OutgoingReferencesList[model_core.CreatedObjectTree](metadata)),
			reader: model_parser.LookupParsedObjectReader(
				model_parser.NewParsedObjectPoolIngester[model_core.CreatedObjectTree](nil, testCreatedObjectReader{}),
				model_parser.NewChainedObjectParser(
					model_parser.NewEncodedObjectParser[model_core.CreatedObjectTree](encoder),
					model_parser.NewProtoListObjectParser[model_core.CreatedObjectTree, model_command_pb.EnvironmentVariableListView](),
				),
			),
		}
	}

	t.Run("Empty", func(t *testing.T) {
		environ := newEnviron(t, map[string]string{})

		_, ok, err := environ.lookup(ctx, "PATH")
		require.NoError(t, err)
		require.False(t, ok)

		environment, err := environ.toMap(ctx)
		require.NoError(t, err)
		require.Empty(t, environment)
		require.Empty(t, embedRepoPlatformEnviron(environ, testExistingObjectCapturer{}).Message)
	})

	t.Run("Small", func(t *testing.T) {
		environ := newEnviron(t, map[string]string{
			"HOME": "/home/user",
			"PATH": "/bin:/usr/bin",
		})

		value, ok, err := environ.lookup(ctx, "PATH")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, "/bin:/usr/bin", value)

		_, ok, err = environ.lookup(ctx, "LANG")
		require.NoError(t, err)
		require.False(t, ok)

		environment, err := environ.toMap(ctx)
		require.NoError(t, err)
		require.Equal(t, map[string]string{
			"HOME": "/home/user",
			"PATH": "/bin:/usr/bin",
		}, environment)
		require.Len(t, embedRepoPlatformEnviron(environ, testExistingObjectCapturer{}).Message, 2)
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

		for _, name := range []string{"VAR_0000", "VAR_1234", "VAR_1999"} {
			value, ok, err := environ.lookup(ctx, name)
			require.NoError(t, err)
			require.True(t, ok, name)
			require.Equal(t, want[name], value)
		}
		_, ok, err := environ.lookup(ctx, "VAR_2000")
		require.NoError(t, err)
		require.False(t, ok)

		environment, err := environ.toMap(ctx)
		require.NoError(t, err)
		require.Equal(t, want, environment)

		// Embedding copies the root of the B-tree as is.
		embedded := embedRepoPlatformEnviron(environ, testExistingObjectCapturer{})
		require.Len(t, embedded.Message, environ.root.Message.Len())
		embedded.Discard()
	})
}
