package render_test

import (
	"context"
	"math/big"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/render"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestStarlarkRendererTarget(t *testing.T) {
	var sr render.StarlarkRenderer
	renderTarget := func(targetLabel string, definition *model_starlark_pb.Target_DefinitionBuilder, publicAttrNames []string, width int) string {
		return render.PlainText(
			render.Layout(
				sr.TargetView(
					util.Must(label.NewCanonicalLabel(targetLabel)),
					model_core.NewSimpleMessage[object.LocalReference](util.Must(protorecord.Parse[model_starlark_pb.Target_DefinitionView](definition.Build().Marshal(), protorecord.UnknownLinkTableSize))),
					publicAttrNames,
				),
				render.LayoutOptions{Width: width, IndentWidth: 4},
			),
			"    ",
		)
	}
	valueGroup := func(v *model_starlark_pb.ValueBuilder) *model_starlark_pb.Select_GroupBuilder {
		return (&model_starlark_pb.Select_GroupBuilder{}).
			SetNoMatchValue(v.Build())
	}
	str := func(s string) *model_starlark_pb.ValueBuilder {
		return newStringValue(s)
	}
	labelList := func(labels ...string) *model_starlark_pb.ValueBuilder {
		elements := make([]protorecord.Built[model_starlark_pb.ValueListView], 0, len(labels))
		for _, l := range labels {
			elements = append(elements, (&model_starlark_pb.ValueListBuilder{}).
				SetLeaf((&model_starlark_pb.ValueBuilder{}).
					SetLabel(l).Build()).Build())
		}
		return (&model_starlark_pb.ValueBuilder{}).
			SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
				SetElements(protorecord.BuildRepeatedMessage(elements...)).Build())
	}
	none := (&model_starlark_pb.ValueBuilder{}).
		SetNone((&wellknown.EmptyBuilder{}).Build())
	ruleTarget := (&model_starlark_pb.Target_DefinitionBuilder{}).
		SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
			SetRuleIdentifier("@@rules_cc+//cc:defs.bzl%cc_library").
			SetPublicAttrValues(protorecord.BuildRepeatedMessage(
				(&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildRepeatedMessage(valueGroup(labelList("@@main+//baz")).Build())).Build(),
				(&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildRepeatedMessage(valueGroup(none).Build())).Build(),
				(&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildRepeatedMessage(
						valueGroup(labelList("@@main+//foo:a.cc")).Build(),
						(&model_starlark_pb.Select_GroupBuilder{}).
							SetConditions(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_ConditionBuilder{}).
								SetConditionIdentifier("@@platforms//os:linux").
								SetValue(labelList("@@main+//foo:linux.cc").Build()).Build())).
							SetNoMatchValue(labelList().Build()).Build(),
					)).Build(),
				(&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildRepeatedMessage(valueGroup(str("a \"b\"")).Build())).Build(),
			)).
			SetTags(protorecord.BuildRepeatedString("manual")).
			// Empty lists of constraints should
			// not be displayed.
			SetTargetCompatibleWith(protorecord.BuildRepeatedMessage(valueGroup(labelList()).Build())).Build())

	t.Run("RuleTarget", func(t *testing.T) {
		// Attributes that are None use their default value,
		// and should be omitted. Each argument should be placed
		// on a separate line. Other than the name, arguments
		// should be sorted alphabetically.
		require.Equal(t, `cc_library(
    name = "bar",
    copts = "a \"b\"",
    deps = [Label("@@main+//baz")],
    srcs = [Label("@@main+//foo:a.cc")] + select({"@@platforms//os:linux": [Label("@@main+//foo:linux.cc")], "//conditions:default": []}),
    tags = ["manual"],
)`, renderTarget("@@main+//foo:bar", ruleTarget, []string{"deps", "hdrs", "srcs", "copts"}, 0))
	})

	t.Run("RuleTargetNarrow", func(t *testing.T) {
		// Values that don't fit on a single line should be
		// spread across multiple lines.
		require.Equal(t, `cc_library(
    name = "bar",
    copts = "a \"b\"",
    deps = [Label("@@main+//baz")],
    srcs = (
        [Label("@@main+//foo:a.cc")]
        + select(
            {
                "@@platforms//os:linux": [
                    Label("@@main+//foo:linux.cc"),
                ],
                "//conditions:default": [],
            },
        )
    ),
    tags = ["manual"],
)`, renderTarget("@@main+//foo:bar", ruleTarget, []string{"deps", "hdrs", "srcs", "copts"}, 60))
	})

	t.Run("TargetCompatibleWith", func(t *testing.T) {
		// Constraints should be displayed if they are not
		// empty, or are wrapped in a select() expression.
		for _, testCase := range []struct {
			groups []*model_starlark_pb.Select_GroupBuilder
			value  string
		}{
			{
				[]*model_starlark_pb.Select_GroupBuilder{valueGroup(labelList("@@platforms//os:linux"))},
				`[Label("@@platforms//os:linux")]`,
			},
			{
				[]*model_starlark_pb.Select_GroupBuilder{(&model_starlark_pb.Select_GroupBuilder{}).
					SetConditions(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_ConditionBuilder{}).
						SetConditionIdentifier("@@platforms//os:linux").
						SetValue(labelList().Build()).Build())).
					SetNoMatchValue(labelList("@@platforms//:incompatible").Build())},
				`select({"@@platforms//os:linux": [], "//conditions:default": [Label("@@platforms//:incompatible")]})`,
			},
		} {
			require.Equal(t, "cc_library(\n    name = \"bar\",\n    target_compatible_with = "+testCase.value+",\n)", renderTarget("@@main+//foo:bar", (&model_starlark_pb.Target_DefinitionBuilder{}).
				SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
					SetRuleIdentifier("@@rules_cc+//cc:defs.bzl%cc_library").
					SetTargetCompatibleWith(protorecord.BuildAll(testCase.groups)).Build()), nil, 0))
		}
	})

	t.Run("Test", func(t *testing.T) {
		// Attributes that are common to all tests should only
		// be displayed if their values differ from the default.
		intValue := func(i int64) *model_starlark_pb.ValueBuilder {
			return (&model_starlark_pb.ValueBuilder{}).
				SetInt(model_starlark.EncodeInt(big.NewInt(i)))
		}
		strList := func(values ...string) *model_starlark_pb.ValueBuilder {
			elements := make([]protorecord.Built[model_starlark_pb.ValueListView], 0, len(values))
			for _, v := range values {
				elements = append(elements, (&model_starlark_pb.ValueListBuilder{}).
					SetLeaf(str(v).Build()).Build())
			}
			return (&model_starlark_pb.ValueBuilder{}).
				SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
					SetElements(protorecord.BuildRepeatedMessage(elements...)).Build())
		}
		renderTest := func(test *model_starlark_pb.RuleTarget_TestBuilder) string {
			return renderTarget("@@main+//foo:bar", (&model_starlark_pb.Target_DefinitionBuilder{}).
				SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
					SetRuleIdentifier("@@rules_go+//go:def.bzl%go_test").
					SetTest(test.Build()).Build()), nil, 0)
		}

		require.Equal(t, "go_test(\n    name = \"bar\",\n)", renderTest((&model_starlark_pb.RuleTarget_TestBuilder{}).
			SetSize(model_starlark_pb.TestSize_MEDIUM).
			SetTimeout(model_starlark_pb.TestTimeout_MODERATE).
			SetShardCount(protorecord.BuildRepeatedMessage(valueGroup(intValue(1)).Build())).
			SetArgs(protorecord.BuildRepeatedMessage(valueGroup(strList()).Build()))))

		// The timeout should only be displayed if it differs
		// from the one corresponding to the size of the test.
		require.Equal(t, `go_test(
    name = "bar",
    args = ["--foo"],
    flaky = True,
    size = "small",
)`, renderTest((&model_starlark_pb.RuleTarget_TestBuilder{}).
			SetSize(model_starlark_pb.TestSize_SMALL).
			SetTimeout(model_starlark_pb.TestTimeout_SHORT).
			SetFlaky(true).
			SetShardCount(protorecord.BuildRepeatedMessage(valueGroup(intValue(1)).Build())).
			SetArgs(protorecord.BuildRepeatedMessage(valueGroup(strList("--foo")).Build()))))

		require.Equal(t, `go_test(
    name = "bar",
    local = True,
    shard_count = 3,
    size = "large",
    timeout = "short",
)`, renderTest((&model_starlark_pb.RuleTarget_TestBuilder{}).
			SetSize(model_starlark_pb.TestSize_LARGE).
			SetTimeout(model_starlark_pb.TestTimeout_SHORT).
			SetLocal(true).
			SetShardCount(protorecord.BuildRepeatedMessage(valueGroup(intValue(3)).Build())).
			SetArgs(protorecord.BuildRepeatedMessage(valueGroup(strList()).Build()))))
	})

	t.Run("MismatchingAttrNames", func(t *testing.T) {
		require.Equal(t, `cc_library(
    name = "bar",
    public_attrs = [ Rule target has 4 public attr values, while 0 public attr names were provided ],
)`, renderTarget("@@main+//foo:bar", ruleTarget, nil, 0))
	})

	t.Run("Alias", func(t *testing.T) {
		require.Equal(t, `alias(
    name = "bar",
    actual = Label("@@main+//foo:baz"),
)`, renderTarget("@@main+//foo:bar", (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetAlias((&model_starlark_pb.AliasBuilder{}).
				SetActual(valueGroup((&model_starlark_pb.ValueBuilder{}).
					SetLabel("@@main+//foo:baz")).Build()).Build()), nil, 0))
	})

	t.Run("TestSuite", func(t *testing.T) {
		// Tags should be reconstructed from the positive and
		// negative tags, sizes and the "manual" tag.
		require.Equal(t, `test_suite(
    name = "bar",
    tags = ["+manual", "-enormous", "-flaky", "-medium", "manual"],
    tests = ["@@main+//foo:a", "@@main+//foo:b"],
)`, renderTarget("@@main+//foo:bar", (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetTestSuite((&model_starlark_pb.TestSuiteBuilder{}).
				SetTests(protorecord.BuildRepeatedMessage((&model_starlark_pb.TestSuite_TestNodeBuilder{}).
					SetLeaf(wellknown.NewStringValue("@@main+//foo:a")).Build(), (&model_starlark_pb.TestSuite_TestNodeBuilder{}).
					SetLeaf(wellknown.NewStringValue("@@main+//foo:b")).Build())).
				SetPositiveTags(protorecord.BuildRepeatedString("manual")).
				SetNegativeTags(protorecord.BuildRepeatedString("flaky")).
				SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](model_starlark_pb.TestSize_SMALL, model_starlark_pb.TestSize_LARGE)).
				SetManual(true).Build()), nil, 0))

		// Test suites without any tags or tests should only
		// have a name.
		require.Equal(t, `test_suite(
    name = "bar",
)`, renderTarget("@@main+//foo:bar", (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetTestSuite((&model_starlark_pb.TestSuiteBuilder{}).
				SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](model_starlark_pb.TestSize_SMALL, model_starlark_pb.TestSize_MEDIUM, model_starlark_pb.TestSize_LARGE, model_starlark_pb.TestSize_ENORMOUS)).Build()), nil, 0))
	})

	t.Run("SourceFile", func(t *testing.T) {
		// Targets that are not declared by calling a function
		// should be rendered as comments.
		require.Equal(t, "# @@main+//foo:bar.txt (source file)", renderTarget("@@main+//foo:bar.txt", (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetSourceFileTarget((&model_starlark_pb.SourceFileTargetBuilder{}).Build()), nil, 0))
	})
}

type starlarkListViewReader map[object.LocalReference]model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.ValueListView], object.LocalReference]

func (r starlarkListViewReader) ReadObject(ctx context.Context, ref model_core.Decodable[object.LocalReference]) (model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.ValueListView], object.LocalReference], error) {
	return r[ref.Value], nil
}

func (starlarkListViewReader) GetDecodingParametersSizeBytes() int { return 0 }

func TestStarlarkRendererExternalListViews(t *testing.T) {
	child := object.MustNewSHA256V1LocalReference("8b1a9953c4611296a827abf8c47804d7e6c49c6b2c4e7e3f5d6a7b8c9d0e1f20", 123, 1, 1, 0)
	grandchild := object.MustNewSHA256V1LocalReference("0b1a9953c4611296a827abf8c47804d7e6c49c6b2c4e7e3f5d6a7b8c9d0e1f20", 456, 0, 0, 0)
	leaf := func(value string) *model_starlark_pb.ValueListBuilder {
		return (&model_starlark_pb.ValueListBuilder{}).
			SetLeaf(newStringValue(value).Build())
	}
	parent := (&model_starlark_pb.ValueListBuilder{}).
		SetParent((&model_starlark_pb.ValueList_ParentBuilder{}).
			SetReference((&model_core_pb.DecodableReferenceBuilder{}).
				SetReference((&model_core_pb.ReferenceBuilder{}).
					SetIndex(0).Build()).Build()).Build())
	view := func(element *model_starlark_pb.ValueListBuilder) model_starlark_pb.ValueListView {
		data := element.Build().Marshal()
		elementView, err := protorecord.Parse[model_starlark_pb.ValueListView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		return elementView
	}

	sr := render.StarlarkRenderer{
		Context: t.Context(),
		ListReader: starlarkListViewReader{
			child: model_core.NewMessage(
				protorecord.NewRepeatedMessageFromSlice([]model_starlark_pb.ValueListView{view(leaf("child")), view(parent)}),
				object.OutgoingReferencesList[object.LocalReference]{grandchild},
			),
			grandchild: model_core.NewSimpleMessage[object.LocalReference](
				protorecord.NewRepeatedMessageFromSlice([]model_starlark_pb.ValueListView{view(leaf("grandchild"))}),
			),
		},
	}
	root := (&model_starlark_pb.ValueBuilder{}).
		SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
			SetElements(protorecord.BuildRepeatedMessage(leaf("before").Build(), parent.Build(), leaf("after").Build())).Build())
	doc := sr.ValueView(model_core.NewMessage(util.Must(protorecord.Parse[model_starlark_pb.ValueView](root.Build().Marshal(), protorecord.UnknownLinkTableSize)), object.OutgoingReferencesList[object.LocalReference]{child}))
	require.Equal(t, `["before", "child", "grandchild", "after"]`, render.PlainText(
		render.Layout(doc, render.LayoutOptions{Width: 80, IndentWidth: 4}), "    ",
	))
}
