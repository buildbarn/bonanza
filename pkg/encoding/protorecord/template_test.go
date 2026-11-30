package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	"bonanza.build/pkg/proto/encoding/protorecord/testmessages"
	"bonanza.build/pkg/proto/encoding/protorecord/testtemplates"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

// countLeaves counts the leaves of a tree. As it is generic, it can be
// used for any instance of template Tree.
func countLeaves[TLeaf messagetype.MessageView[TLeaf], TSummary messagetype.MessageView[TSummary]](tree testtemplates.TreeView[TLeaf, TSummary]) int {
	switch tree.WhichLevel() {
	case testtemplates.Tree_Leaf_case:
		return 1
	case testtemplates.Tree_Parent_case:
		count := 0
		for child := range tree.GetParent().GetChildren().Values() {
			count += countLeaves(child)
		}
		return count
	default:
		return 0
	}
}

func TestTemplate(t *testing.T) {
	scalars := func(s string) protorecord.Built[testmessages.ScalarsView] {
		return (&testmessages.ScalarsBuilder{}).SetString_(s).Build()
	}
	annotation := func(s string) protorecord.Built[testmessages.AnnotationView] {
		return (&testmessages.AnnotationBuilder{}).SetText(s).Build()
	}
	leaf := func(s string) protorecord.Built[testtemplates.ScalarsTreeView] {
		return (&testtemplates.ScalarsTreeBuilder{}).SetLeaf(scalars(s)).Build()
	}

	// A tree having a parent with two leaves, one of which is a
	// parent itself.
	tree := (&testtemplates.ScalarsTreeBuilder{}).
		SetParent(
			(&testtemplates.ScalarsTree_ParentBuilder{}).
				AddChildren(leaf("a")).
				AddChildren(
					(&testtemplates.ScalarsTreeBuilder{}).
						SetParent(
							(&testtemplates.ScalarsTree_ParentBuilder{}).
								AddChildren(leaf("b")).
								AddChildren(leaf("c")).
								SetSummary(annotation("b-c")).
								Build(),
						).
						Build(),
				).
				SetSummary(annotation("a-c")).
				SetLink((&testmessages.LinkBuilder{}).SetIndex(0).Build()).
				Build(),
		).
		PutLeavesByName("y", scalars("second")).
		PutLeavesByName("x", scalars("first")).
		AddAllLeaves(scalars("a")).
		AddAllLeaves(scalars("b")).
		PutCounts("leaves", 3).
		Build()

	container := (&testtemplates.ContainerBuilder{}).
		SetTree(tree).
		AddPairs(
			(&testtemplates.PairBuilder[testmessages.ScalarsView, testtemplates.ScalarsTreeView]{}).
				SetFirst(scalars("first")).
				SetSecond(leaf("second")).
				Build(),
		).
		SetNestedPair(
			(&testtemplates.PairBuilder[
				testtemplates.PairView[testmessages.AnnotationView, testmessages.AnnotationView],
				testmessages.AnnotationView,
			]{}).
				SetFirst(
					(&testtemplates.PairBuilder[testmessages.AnnotationView, testmessages.AnnotationView]{}).
						SetFirst(annotation("inner")).
						Build(),
				).
				SetSecond(annotation("outer")).
				Build(),
		).
		SetPlain(scalars("plain")).
		Build()
	data := protorecord.Marshal(container)

	t.Run("Accessors", func(t *testing.T) {
		v, err := protorecord.Parse[testtemplates.ContainerView](data, 1)
		require.NoError(t, err)
		require.True(t, v.ContainsLinks())
		require.False(t, v.HasUnknownFields())

		tree := v.GetTree()
		require.Equal(t, 3, countLeaves(tree))
		require.Equal(t, testtemplates.Tree_Parent_case, tree.WhichLevel())
		parent := tree.GetParent()
		require.Equal(t, "a-c", parent.GetSummary().GetText())
		require.Equal(t, uint32(0), parent.GetLink().GetIndex())
		require.Equal(t, "a", parent.GetChildren().At(0).GetLeaf().GetString_())
		require.Equal(t, "c", parent.GetChildren().At(1).GetParent().GetChildren().At(1).GetLeaf().GetString_())

		// Entries of maps are sorted by key.
		entries := tree.GetLeavesByName()
		require.Len(t, entries, 2)
		require.Equal(t, "x", entries[0].GetKey())
		require.Equal(t, "first", entries[0].GetValue().GetString_())
		require.Equal(t, int64(3), tree.GetCounts()[0].GetValue())
		require.Equal(t, 2, tree.GetAllLeaves().Len())

		pair := v.GetPairs().At(0)
		require.Equal(t, "first", pair.GetFirst().GetString_())
		require.Equal(t, "second", pair.GetSecond().GetLeaf().GetString_())
		require.Equal(t, "inner", v.GetNestedPair().GetFirst().GetFirst().GetText())
		require.Equal(t, "outer", v.GetNestedPair().GetSecond().GetText())
		require.Equal(t, "plain", v.GetPlain().GetString_())
	})

	t.Run("Type", func(t *testing.T) {
		// Types of instances of templates are derived from the
		// types of their type arguments, and are named using
		// their canonical form, regardless of aliases.
		const (
			scalars    = "bonanza.encoding.protorecord.testmessages.Scalars"
			annotation = "bonanza.encoding.protorecord.testmessages.Annotation"
			pair       = "bonanza.encoding.protorecord.testtemplates.Pair"
			tree       = "bonanza.encoding.protorecord.testtemplates.Tree"
		)
		require.Equal(t, tree+"<"+scalars+","+annotation+">", protorecord.ToView(testtemplates.ScalarsTreeView{}.Type()).String())
		require.Equal(t, tree+"<"+scalars+","+annotation+">.Parent", protorecord.ToView(testtemplates.ScalarsTree_ParentView{}.Type()).String())
		require.Equal(
			t,
			pair+"<"+pair+"<"+annotation+","+annotation+">,"+tree+"<"+scalars+","+annotation+">>",
			protorecord.ToView(testtemplates.PairView[testtemplates.PairView[testmessages.AnnotationView, testmessages.AnnotationView], testtemplates.ScalarsTreeView]{}.Type()).String(),
		)

		// Types of messages that aren't instances of templates
		// consist of a name only.
		require.Equal(
			t,
			util.Must(protorecord.NewKey(messagetype.NewType("bonanza.encoding.protorecord.testmessages", messagetype.NewMessage("Scalars")))),
			util.Must(protorecord.NewKey(testmessages.ScalarsView{}.Type())),
		)

		// Types of instances can be compared.
		require.Equal(
			t,
			util.Must(protorecord.NewKey(testtemplates.ScalarsTreeView{}.Type())),
			util.Must(protorecord.NewKey(testtemplates.TreeView[testmessages.ScalarsView, testmessages.AnnotationView]{}.Type())),
		)
		require.NotEqual(
			t,
			util.Must(protorecord.NewKey(testtemplates.ScalarsTreeView{}.Type())),
			util.Must(protorecord.NewKey(testtemplates.TreeView[testmessages.AnnotationView, testmessages.ScalarsView]{}.Type())),
		)
	})

	t.Run("LinkOutOfBounds", func(t *testing.T) {
		// Links contained in fields whose type is an instance
		// of a template should be validated.
		_, err := protorecord.Parse[testtemplates.ContainerView](data, 0)
		require.Error(t, err)
	})

	t.Run("InvalidTypeArgument", func(t *testing.T) {
		// Fields whose type is a type parameter should be
		// validated against the schema of the type argument.
		// Field 1 of Annotation is a string, while it is a
		// boolean for Scalars.
		data := protorecord.Marshal(
			(&testtemplates.TreeBuilder[testmessages.AnnotationView, testmessages.AnnotationView]{}).
				SetLeaf(annotation("not a boolean")).
				Build(),
		)
		_, err := protorecord.Parse[testtemplates.TreeView[testmessages.AnnotationView, testmessages.AnnotationView]](data, 0)
		require.NoError(t, err)
		_, err = protorecord.Parse[testtemplates.ScalarsTreeView](data, 0)
		require.Error(t, err)
	})

	t.Run("UnknownFields", func(t *testing.T) {
		// Unknown fields contained in messages whose type is a
		// type argument should be detected. Field 4 of Scalars
		// is unknown to Annotation.
		unknownAnnotation := util.Must(protorecord.Parse[testmessages.AnnotationView](
			protorecord.Marshal((&testmessages.ScalarsBuilder{}).SetInt64(5).Build()),
			0,
		))
		pair := (&testtemplates.PairBuilder[testmessages.ScalarsView, testmessages.AnnotationView]{}).
			SetFirst(scalars("first")).
			SetSecond(protorecord.EmbedVerbatim(unknownAnnotation)).
			Build()
		_, err := protorecord.NewKey(pair)
		require.EqualError(t, err, "message contains fields that are unknown to the schema")
		require.True(t, protorecord.ToView(pair).HasUnknownFields())

		// Without unknown fields, instances of templates can be
		// converted to keys.
		key := util.Must(protorecord.NewKey(
			(&testtemplates.PairBuilder[testmessages.ScalarsView, testmessages.AnnotationView]{}).
				SetFirst(scalars("first")).
				SetSecond(annotation("second")).
				Build(),
		))
		require.Equal(t, "second", key.View().GetSecond().GetText())
	})
}
