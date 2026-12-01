package codegen

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord/schema"

	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestCheckNotDirectlyEmbeddableUses(t *testing.T) {
	notDirectlyEmbeddable := &schema.Message{FullName: "example.Spillable", NotDirectlyEmbeddable: true}
	list := &schema.Message{FullName: "example.List"}
	list.TypeParameters = []*schema.TypeParameter{{Template: list, Name: "T"}}
	pair := &schema.Message{FullName: "example.Pair"}
	pair.TypeParameters = []*schema.TypeParameter{{Template: pair, Name: "A"}, {Template: pair, Name: "B", Index: 1}}
	plain := &schema.Message{FullName: "example.Plain"}

	t.Run("Singular", func(t *testing.T) {
		// Singular fields can use the message directly.
		require.NoError(t, checkNotDirectlyEmbeddableUses(&schema.Field{
			FullName: "example.Outer.a",
			Kind:     protoreflect.MessageKind,
			Message:  notDirectlyEmbeddable,
		}))
	})

	t.Run("Repeated", func(t *testing.T) {
		require.EqualError(t, checkNotDirectlyEmbeddableUses(&schema.Field{
			FullName: "example.Outer.a",
			Kind:     protoreflect.MessageKind,
			IsList:   true,
			Message:  notDirectlyEmbeddable,
		}), "field example.Outer.a is a repeated field of message example.Spillable, which has option not_directly_embeddable set")
	})

	t.Run("TypeArgument", func(t *testing.T) {
		// Type arguments are checked recursively.
		require.EqualError(t, checkNotDirectlyEmbeddableUses(&schema.Field{
			FullName: "example.Outer.a",
			Kind:     protoreflect.MessageKind,
			Message:  pair,
			TypeArguments: []*schema.TypeExpression{
				{Message: plain},
				{Message: list, Arguments: []*schema.TypeExpression{{Message: notDirectlyEmbeddable}}},
			},
		}), "field example.Outer.a has type argument example.Spillable, which has option not_directly_embeddable set")
	})
}
