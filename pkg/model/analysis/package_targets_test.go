package analysis_test

import (
	"context"
	"fmt"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_format "bonanza.build/pkg/model/format"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestPackageTargets(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	expectPackage := func(e *MockPackageTargetsEnvironmentForTesting, d declarations, macroInstanceName ...string) {
		e.EXPECT().GetPackageValue(
			eqKey((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString(macroInstanceName...))),
		).Return(testMessageBuilderView[model_analysis_pb.Package_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](setTestMessages(setTestMessages(&model_analysis_pb.Package_ValueBuilder{}, d.targets, (*model_analysis_pb.Package_ValueBuilder).SetTargets), d.macroExpansionContexts, (*model_analysis_pb.Package_ValueBuilder).SetMacroExpansionContexts))))
	}
	// expectMacroInstanceTargets sets up the expectation for
	// obtaining all targets declared by a macro instance, which
	// PackageTargets computes recursively.
	expectMacroInstanceTargets := func(e *MockPackageTargetsEnvironmentForTesting, macroInstanceName []string, targets ...*model_analysis_pb.TargetListBuilder) {
		e.EXPECT().GetPackageTargetsValue(
			eqKey((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString(macroInstanceName...))),
		).Return(testMessageBuilderView[model_analysis_pb.PackageTargets_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](setTestMessages(&model_analysis_pb.PackageTargets_ValueBuilder{}, targets, (*model_analysis_pb.PackageTargets_ValueBuilder).SetTargets))))
	}
	expectCaptureObjects := func(e *MockPackageTargetsEnvironmentForTesting) {
		e.EXPECT().CaptureCreatedObject(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, createdObject model_core.CreatedObject[model_core.CreatedObjectTree]) (model_core.CreatedObjectTree, error) {
				return model_core.CreatedObjectTree(createdObject), nil
			}).
			AnyTimes()
		e.EXPECT().CaptureExistingObject(gomock.Any()).
			DoAndReturn(func(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
				return reference
			}).
			AnyTimes()
	}
	targetsReader := model_parser.LookupParsedObjectReader(
		bct.parsedObjectPoolIngester,
		model_parser.NewFormatObjectParser[model_core.CreatedObjectTree](model_format.NewProto[list_pb.ListView[model_analysis_pb.TargetListView]]()),
	)
	// newTargetsObject creates an object containing a list of
	// targets, which can be referenced by parent nodes.
	newTargetsObject := func(targets ...*model_analysis_pb.TargetListBuilder) model_core.Decodable[model_core.CreatedObject[model_core.CreatedObjectTree]] {
		return newObject(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
			return (&list_pb.ListBuilder[model_analysis_pb.TargetListView]{}).SetElements(protorecord.BuildAll[model_analysis_pb.TargetListView](targets))
		})
	}
	newParent := func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree], createdObject model_core.Decodable[model_core.CreatedObject[model_core.CreatedObjectTree]], firstName, lastName string) *model_analysis_pb.TargetListBuilder {
		return (&model_analysis_pb.TargetListBuilder{}).
			SetParent((&model_analysis_pb.TargetList_ParentBuilder{}).
				SetReference(attachObject(patcher, createdObject).Build()).
				SetSummary((&model_analysis_pb.TargetListSummaryBuilder{}).
					SetFirstName(firstName).
					SetLastName(lastName).Build()).Build())
	}
	// getAllLeaves returns the names of all targets contained in a
	// B-tree of targets. It also validates that the first and last
	// names stored in parent nodes are correct.
	var getAllLeaves func(t *testing.T, targets model_core.Message[protorecord.RepeatedMessage[model_analysis_pb.TargetListView], model_core.CreatedObjectTree]) (names []string, parents int)
	getAllLeaves = func(t *testing.T, targets model_core.Message[protorecord.RepeatedMessage[model_analysis_pb.TargetListView], model_core.CreatedObjectTree]) ([]string, int) {
		var names []string
		parents := 0
		for entry := range targets.Message.Values() {
			switch entry.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				names = append(names, entry.GetLeaf().GetName())
			case model_core_btree_pb.Node_Parent_case:
				reference, err := model_core.FlattenDecodableReference(model_core.Nested(targets, entry.GetParent().GetReference()))
				require.NoError(t, err)
				children, err := targetsReader.ReadObject(ctx, reference)
				require.NoError(t, err)
				childNames, childParents := getAllLeaves(t, model_core.Nested(children, children.Message.GetElements()))
				require.NotEmpty(t, childNames)
				require.Equal(t, childNames[0], entry.GetParent().GetSummary().GetFirstName())
				require.Equal(t, childNames[len(childNames)-1], entry.GetParent().GetSummary().GetLastName())
				names = append(names, childNames...)
				parents += 1 + childParents
			default:
				require.Fail(t, "invalid level")
			}
		}
		return names, parents
	}
	// toMessage converts the result of ComputePackageTargetsValue()
	// to a message that can be traversed.
	toMessage := func(builder model_core.PatchedMessage[*model_analysis_pb.PackageTargets_ValueBuilder, model_core.CreatedObjectTree]) model_core.Message[protorecord.RepeatedMessage[model_analysis_pb.TargetListView], model_core.CreatedObjectTree] {
		m, metadata := model_core.SortAndSetReferences(model_core.BuildPatched(builder))
		return model_core.NewMessage(m.Message.GetTargets(), object.OutgoingReferencesList[model_core.CreatedObjectTree](metadata))
	}

	computePackageTargets := func(e *MockPackageTargetsEnvironmentForTesting, macroInstanceName ...string) (model_analysis_pb.PackageTargets_ValueView, error) {
		value, err := bct.computer.ComputePackageTargetsValue(ctx, testBuilderView[model_analysis_pb.PackageTargets_KeyView]((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString(macroInstanceName...))), e)
		if err != nil {
			return model_analysis_pb.PackageTargets_ValueView{}, err
		}
		topLevel, _ := model_core.SortAndSetReferences(model_core.BuildPatched(value))
		return topLevel.Message, nil
	}

	t.Run("NoMacroInstances", func(t *testing.T) {
		// If the package does not contain any macro instances,
		// the targets of the package should be returned as is.
		e := NewMockPackageTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations(
			newRuleTargetDeclaration("a", "@@rules+//:defs.bzl%my_rule"),
			newSourceFileTargetDeclaration("b.txt"),
		))

		targets, err := computePackageTargets(e)
		require.NoError(t, err)
		requireEqualBuilderView(t, (&model_analysis_pb.PackageTargets_ValueBuilder{}).
			SetTargets(protorecord.BuildRepeatedMessage(newRuleTargetDeclaration("a", "@@rules+//:defs.bzl%my_rule").Build(), newSourceFileTargetDeclaration("b.txt").Build())), targets)
	})

	t.Run("MacroInstances", func(t *testing.T) {
		// The targets of all macro instances declared at the
		// top level of the package should be merged into the
		// list of targets of the package. The resulting list
		// should be sorted by name. Targets declared by callers
		// may be part of the namespace of a macro instance.
		e := NewMockPackageTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations(
			newRuleTargetDeclaration("a_main", "@@rules+//:defs.bzl%top_level"),
			newRuleTargetDeclaration("b", "@@rules+//:defs.bzl%top_level"),
		).withMacroExpansionContexts("a", "c"))
		expectMacroInstanceTargets(e, []string{"a"},
			newRuleTargetDeclaration("a", "@@rules+//:defs.bzl%in_a"),
			newRuleTargetDeclaration("a_nested_x", "@@rules+//:defs.bzl%in_a_nested"),
			newRuleTargetDeclaration("a_out", "@@rules+//:defs.bzl%in_a"),
		)
		expectMacroInstanceTargets(e, []string{"c"})

		targets, err := computePackageTargets(e)
		require.NoError(t, err)
		requireEqualBuilderView(t, (&model_analysis_pb.PackageTargets_ValueBuilder{}).
			SetTargets(protorecord.BuildRepeatedMessage(newRuleTargetDeclaration("a", "@@rules+//:defs.bzl%in_a").Build(), newRuleTargetDeclaration("a_main", "@@rules+//:defs.bzl%top_level").Build(), newRuleTargetDeclaration("a_nested_x", "@@rules+//:defs.bzl%in_a_nested").Build(), newRuleTargetDeclaration("a_out", "@@rules+//:defs.bzl%in_a").Build(), newRuleTargetDeclaration("b", "@@rules+//:defs.bzl%top_level").Build())), targets)
	})

	t.Run("WithinMacroInstance", func(t *testing.T) {
		// Targets of macro instances should be computed by
		// merging the targets declared by the macro instance
		// with those of the macro instances it declares.
		e := NewMockPackageTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations(
			newRuleTargetDeclaration("a", "@@rules+//:defs.bzl%in_a"),
			newRuleTargetDeclaration("a_out", "@@rules+//:defs.bzl%in_a"),
		).withMacroExpansionContexts("_nested"), "a")
		expectMacroInstanceTargets(e, []string{"a", "_nested"},
			newRuleTargetDeclaration("a_nested_x", "@@rules+//:defs.bzl%in_a_nested"),
		)

		targets, err := computePackageTargets(e, "a")
		require.NoError(t, err)
		requireEqualBuilderView(t, (&model_analysis_pb.PackageTargets_ValueBuilder{}).
			SetTargets(protorecord.BuildRepeatedMessage(newRuleTargetDeclaration("a", "@@rules+//:defs.bzl%in_a").Build(), newRuleTargetDeclaration("a_nested_x", "@@rules+//:defs.bzl%in_a_nested").Build(), newRuleTargetDeclaration("a_out", "@@rules+//:defs.bzl%in_a").Build())), targets)
	})

	t.Run("ParentNodes", func(t *testing.T) {
		// Subtrees that don't overlap with any other lists of
		// targets should be copied without being traversed.
		// Subtrees that do overlap should be traversed.
		copiedObject := newTargetsObject(
			newRuleTargetDeclaration("a", "@@rules+//:defs.bzl%top_level"),
			newRuleTargetDeclaration("b", "@@rules+//:defs.bzl%top_level"),
		)
		e := NewMockPackageTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectCaptureObjects(e)
		e.EXPECT().GetPackageValue(
			eqKey((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo")),
		).Return(testMessageBuilderView[model_analysis_pb.Package_ValueView](newMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Package_ValueBuilder {
			return setTestMessages((&model_analysis_pb.Package_ValueBuilder{}).
				SetTargets(protorecord.BuildRepeatedMessage(newParent(patcher, copiedObject, "a", "b").Build(), newParent(patcher, newTargetsObject(
					newRuleTargetDeclaration("e", "@@rules+//:defs.bzl%top_level"),
					newRuleTargetDeclaration("x", "@@rules+//:defs.bzl%top_level"),
				), "e", "x").Build())), []*model_starlark_pb.MacroExpansionContextListBuilder{
				newMacroExpansionContextDeclaration("m"),
			}, (*model_analysis_pb.Package_ValueBuilder).SetMacroExpansionContexts)
		})))
		expectMacroInstanceTargets(e, []string{"m"},
			newRuleTargetDeclaration("m", "@@rules+//:defs.bzl%in_m"),
		)

		value, err := bct.computer.ComputePackageTargetsValue(ctx, testBuilderView[model_analysis_pb.PackageTargets_KeyView]((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo")), e)
		require.NoError(t, err)
		targets := toMessage(value)
		require.Equal(t, 4, targets.Message.Len())
		require.Equal(t, util.Must(protorecord.Marshal((&model_analysis_pb.TargetList_ParentBuilder{}).
			SetReference((&model_core_pb.DecodableReferenceBuilder{}).
				SetReference(new(model_core_pb.Reference(0))).Build()).
			SetSummary((&model_analysis_pb.TargetListSummaryBuilder{}).
				SetFirstName("a").
				SetLastName("b").Build()).Build())),
			targets.Message.At(0).GetParent().Raw())
		require.Equal(t, copiedObject.Value.GetLocalReference(), targets.OutgoingReferences.GetOutgoingReference(0).GetLocalReference())
		names, _ := getAllLeaves(t, targets)
		require.Equal(t, []string{"a", "b", "e", "m", "x"}, names)
	})

	t.Run("ThreeWayMerge", func(t *testing.T) {
		// Parent nodes may only be copied if they don't overlap
		// with any of the other lists, not just the one that
		// happens to be stored first in the heap.
		e := NewMockPackageTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectCaptureObjects(e)
		e.EXPECT().GetPackageValue(
			eqKey((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo")),
		).Return(testMessageBuilderView[model_analysis_pb.Package_ValueView](newMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Package_ValueBuilder {
			return setTestMessages((&model_analysis_pb.Package_ValueBuilder{}).
				SetTargets(protorecord.BuildRepeatedMessage(newRuleTargetDeclaration("a", "@@rules+//:defs.bzl%top_level").Build(), newParent(patcher, newTargetsObject(
					newRuleTargetDeclaration("b_a", "@@rules+//:defs.bzl%top_level"),
					newRuleTargetDeclaration("b_y", "@@rules+//:defs.bzl%top_level"),
				), "b_a", "b_y").Build())), []*model_starlark_pb.MacroExpansionContextListBuilder{
				newMacroExpansionContextDeclaration("b"),
				newMacroExpansionContextDeclaration("b_q"),
			}, (*model_analysis_pb.Package_ValueBuilder).SetMacroExpansionContexts)
		})))
		expectMacroInstanceTargets(e, []string{"b"},
			newRuleTargetDeclaration("b", "@@rules+//:defs.bzl%in_b"),
			newRuleTargetDeclaration("b_z", "@@rules+//:defs.bzl%in_b"),
		)
		expectMacroInstanceTargets(e, []string{"b_q"},
			newRuleTargetDeclaration("b_q", "@@rules+//:defs.bzl%in_b_q"),
		)

		value, err := bct.computer.ComputePackageTargetsValue(ctx, testBuilderView[model_analysis_pb.PackageTargets_KeyView]((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo")), e)
		require.NoError(t, err)
		names, _ := getAllLeaves(t, toMessage(value))
		require.Equal(t, []string{"a", "b", "b_a", "b_q", "b_y", "b_z"}, names)
	})

	t.Run("Large", func(t *testing.T) {
		// Merge lists of targets that are large enough to
		// require the creation of parent nodes. Then merge the
		// resulting list once more, so that parent nodes are
		// partially copied.
		newTargets := func(format string, count int) []*model_analysis_pb.TargetListBuilder {
			targets := make([]*model_analysis_pb.TargetListBuilder, 0, count)
			for i := range count {
				targets = append(targets, newRuleTargetDeclaration(fmt.Sprintf(format, i), "@@rules+//:defs.bzl%a_rule_with_a_reasonably_long_identifier"))
			}
			return targets
		}
		topLevelTargets := append(newTargets("a%05d", 2000), newTargets("n%05d", 2000)...)

		e := NewMockPackageTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectCaptureObjects(e)
		expectPackage(e, newDeclarations(topLevelTargets...).withMacroExpansionContexts("m"))
		expectMacroInstanceTargets(e, []string{"m"}, newTargets("m_%05d", 2000)...)
		value, err := bct.computer.ComputePackageTargetsValue(ctx, testBuilderView[model_analysis_pb.PackageTargets_KeyView]((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo")), e)
		require.NoError(t, err)
		merged := toMessage(value)
		names, parents := getAllLeaves(t, merged)
		require.Len(t, names, 6000)
		require.IsIncreasing(t, names)
		require.Greater(t, parents, 1)

		e = NewMockPackageTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectCaptureObjects(e)
		packageValue := (&model_analysis_pb.Package_ValueBuilder{}).
			SetMacroExpansionContexts(protorecord.BuildRepeatedMessage(newMacroExpansionContextDeclaration("m").Build()))
		packageValue.SetTargets(protorecordtest.EmbedWithSameLinks(merged.Message))
		e.EXPECT().GetPackageValue(
			eqKey((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo")),
		).Return(testMessageBuilderView[model_analysis_pb.Package_ValueView](model_core.Nested(merged, packageValue)))
		expectMacroInstanceTargets(e, []string{"m"},
			newRuleTargetDeclaration("m_01000x", "@@rules+//:defs.bzl%in_m"),
		)
		value, err = bct.computer.ComputePackageTargetsValue(ctx, testBuilderView[model_analysis_pb.PackageTargets_KeyView]((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo")), e)
		require.NoError(t, err)
		names, _ = getAllLeaves(t, toMessage(value))
		require.Len(t, names, 6001)
		require.IsIncreasing(t, names)
		require.Contains(t, names, "m_01000x")
	})

	t.Run("ExcludeFinalizers", func(t *testing.T) {
		// When computing the targets that finalizers may
		// observe, targets declared by finalizers should be
		// omitted. This also applies to finalizers declared
		// within non-finalizer macro instances.
		finalizer := newMacroExpansionContextDeclarationWithDefinition("f", newTestMacroExpansionContextDefinition(model_starlark_pb.MacroInstance_FINALIZER))
		d := newDeclarations(
			newRuleTargetDeclaration("x", "@@rules+//:defs.bzl%top_level"),
		).withMacroExpansionContexts("a")
		d.macroExpansionContexts = append(d.macroExpansionContexts, finalizer)

		for _, excludeFinalizers := range []bool{false, true} {
			e := NewMockPackageTargetsEnvironmentForTesting(ctrl)
			e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
			expectCaptureObjects(e)
			expectPackage(e, d)
			expectedMacroInstanceNames := []string{"a"}
			if !excludeFinalizers {
				expectedMacroInstanceNames = append(expectedMacroInstanceNames, "f")
			}
			for _, name := range expectedMacroInstanceNames {
				e.EXPECT().GetPackageTargetsValue(
					eqKey((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString(name)).SetExcludeFinalizers(excludeFinalizers)),
				).Return(testMessageBuilderView[model_analysis_pb.PackageTargets_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.PackageTargets_ValueBuilder{}).
					SetTargets(protorecord.BuildRepeatedMessage(newRuleTargetDeclaration(name+"_1", "@@rules+//:defs.bzl%in_"+name).Build())))))
			}

			value, err := bct.computer.ComputePackageTargetsValue(ctx, testBuilderView[model_analysis_pb.PackageTargets_KeyView]((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo").SetExcludeFinalizers(excludeFinalizers)), e)
			require.NoError(t, err)
			var targetNames []string
			for target := range toMessage(value).Message.Values() {
				targetNames = append(targetNames, target.GetLeaf().GetName())
			}
			if excludeFinalizers {
				require.Equal(t, []string{"a_1", "x"}, targetNames)
			} else {
				require.Equal(t, []string{"a_1", "f_1", "x"}, targetNames)
			}
		}
	})

	t.Run("MissingDependencies", func(t *testing.T) {
		// All macro instances should be requested before
		// returning ErrMissingDependency.
		e := NewMockPackageTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations().withMacroExpansionContexts("a", "b"))
		for _, name := range []string{"a", "b"} {
			e.EXPECT().GetPackageTargetsValue(
				eqKey((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString(name))),
			).Return(model_core.Message[model_analysis_pb.PackageTargets_ValueView, model_core.CreatedObjectTree]{})
		}

		_, err := computePackageTargets(e)
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})
}
