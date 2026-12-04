package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	testlinks_pb "bonanza.build/pkg/proto/encoding/protorecord/testlinks"
	"bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestKey(t *testing.T) {
	scalars := func(s string) protorecord.Built[testmessages.ScalarsView] {
		return (&testmessages.ScalarsBuilder{}).SetInt64(42).SetString_(s).Build()
	}

	// A message containing field 16, which is unknown to message
	// Nested.
	unknownNested := util.Must(protorecord.Parse[testmessages.NestedView](
		(&testmessages.ScalarsBuilder{}).SetColor(testmessages.Color_COLOR_RED).Build().Marshal(),
		0,
	))

	t.Run("Equality", func(t *testing.T) {
		// Keys of messages that are built separately should be
		// equal if and only if the messages are equal.
		k1 := util.Must(protorecord.NewKey(scalars("hello")))
		k2 := util.Must(protorecord.NewKey(scalars("hello")))
		k3 := util.Must(protorecord.NewKey(scalars("world")))
		require.True(t, k1 == k2)
		require.False(t, k1 == k3)

		// Keys can be used as keys of maps.
		m := map[protorecord.Key[testmessages.ScalarsView]]int{k1: 1}
		m[k2]++
		require.Equal(t, map[protorecord.Key[testmessages.ScalarsView]]int{k1: 2}, m)
	})

	t.Run("RoundTrip", func(t *testing.T) {
		k := util.Must(protorecord.NewKey(scalars("hello")))
		v := k.View()
		require.Equal(t, int64(42), v.GetInt64())
		require.Equal(t, "hello", v.GetString_())

		// Keys can be stored in messages under construction.
		nested := (&testmessages.NestedBuilder{}).SetScalars(k.Built()).Build()
		require.Equal(t, "hello", protorecord.ToView(nested).GetScalars().GetString_())

		// Messages obtained from views of keys can be converted
		// to keys again.
		require.Equal(t, k, util.Must(protorecord.NewKey(protorecordtest.EmbedWithSameLinks(v))))
	})

	t.Run("Unset", func(t *testing.T) {
		_, err := protorecord.NewKey(protorecord.Built[testmessages.ScalarsView]{})
		require.EqualError(t, err, "message is not set")
	})

	t.Run("Links", func(t *testing.T) {
		_, err := protorecord.NewKey(
			(&testlinks_pb.LinksBuilder{}).
				SetLinks(protorecord.BuildRepeatedMessage((&testlinks_pb.LinkBuilder{}).SetIndex(0).Build())).
				Build(),
		)
		require.EqualError(t, err, "message contains links")
	})

	t.Run("UnknownFields", func(t *testing.T) {
		require.True(t, unknownNested.HasUnknownFields())
		_, err := protorecord.NewKey(protorecordtest.EmbedWithSameLinks(unknownNested))
		require.EqualError(t, err, "message contains fields that are unknown to the schema")
	})

	t.Run("NestedUnknownFields", func(t *testing.T) {
		// Unknown fields contained in nested messages should
		// propagate to their parents, both when building and
		// when using views.
		for name, parent := range map[string]protorecord.Built[testmessages.NestedView]{
			"Singular": (&testmessages.NestedBuilder{}).
				SetChild(protorecordtest.EmbedWithSameLinks(unknownNested)).
				Build(),
			"List": (&testmessages.NestedBuilder{}).
				SetChildren(protorecord.BuildRepeatedMessage((&testmessages.NestedBuilder{}).Build(), protorecordtest.EmbedWithSameLinks(unknownNested))).
				Build(),
		} {
			t.Run(name, func(t *testing.T) {
				_, err := protorecord.NewKey(parent)
				require.EqualError(t, err, "message contains fields that are unknown to the schema")
				require.True(t, protorecord.ToView(parent).HasUnknownFields())
			})
		}
	})

	t.Run("NoUnknownFields", func(t *testing.T) {
		parent := (&testmessages.NestedBuilder{}).
			SetChild((&testmessages.NestedBuilder{}).SetScalars(scalars("hello")).Build()).
			SetChildren(protorecord.BuildRepeatedMessage((&testmessages.NestedBuilder{}).Build(), (&testmessages.NestedBuilder{}).SetText("x").Build())).
			Build()
		view := protorecord.ToView(parent)
		require.False(t, view.HasUnknownFields())
		require.Equal(t, util.Must(protorecord.NewKey(parent)), util.Must(protorecord.NewKey(protorecordtest.EmbedWithSameLinks(view))))
	})
}
