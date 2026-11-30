package analysis

import (
	"container/heap"
	"context"
	"errors"
	"slices"

	"bonanza.build/pkg/ds"
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_parser "bonanza.build/pkg/model/parser"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

// packageTargetsCursor is used by ComputePackageTargetsValue to
// traverse a B-tree of targets, so that it can be merged with other
// B-trees of targets.
type packageTargetsCursor[TReference any] struct {
	// Lists of entries that still need to be processed, each with
	// the index of the next entry to process. The last list
	// contains entries at the deepest level of the B-tree that is
	// currently being traversed.
	lists []packageTargetsList[TReference]

	// The name of the first target contained in the entry that is
	// to be processed next.
	firstName string
}

// packageTargetsList is a list of entries in a B-tree of targets,
// together with the index of the next entry to process.
type packageTargetsList[TReference any] struct {
	targets model_core.Message[protorecord.Repeated[model_analysis_pb.TargetListView], TReference]
	next    int
}

func newPackageTargetsList[TReference any](targets model_core.Message[protorecord.Repeated[model_analysis_pb.TargetListView], TReference]) packageTargetsList[TReference] {
	return packageTargetsList[TReference]{
		targets: model_core.Nested(targets, targets.Message),
	}
}

func (l *packageTargetsList[TReference]) isExhausted() bool {
	return l.next >= l.targets.Message.Len()
}

// newPackageTargetsCursor creates a cursor for traversing a non-empty
// B-tree of targets.
func newPackageTargetsCursor[TReference any](targets model_core.Message[protorecord.Repeated[model_analysis_pb.TargetListView], TReference]) (*packageTargetsCursor[TReference], error) {
	pc := &packageTargetsCursor[TReference]{
		lists: []packageTargetsList[TReference]{newPackageTargetsList(targets)},
	}
	return pc, pc.updateFirstName()
}

// updateFirstName updates the cached name of the first target in the
// entry that is to be processed next.
func (pc *packageTargetsCursor[TReference]) updateFirstName() error {
	switch head := pc.head(); head.Message.WhichLevel() {
	case model_core_btree_pb.Node_Leaf_case:
		pc.firstName = head.Message.GetLeaf().GetName()
	case model_core_btree_pb.Node_Parent_case:
		pc.firstName = head.Message.GetParent().GetSummary().GetFirstName()
	default:
		return errors.New("invalid target level type")
	}
	return nil
}

// head returns the entry that is to be processed next.
func (pc *packageTargetsCursor[TReference]) head() model_core.Message[model_analysis_pb.TargetListView, TReference] {
	list := pc.lists[len(pc.lists)-1]
	return model_core.Nested(list.targets, list.targets.Message.At(list.next))
}

// advance removes the entry that is to be processed next. If the entry
// is a parent node, its children may be provided, so that they are
// processed instead. It returns false if no entries remain.
func (pc *packageTargetsCursor[TReference]) advance(children model_core.Message[protorecord.Repeated[model_analysis_pb.TargetListView], TReference]) (bool, error) {
	pc.lists[len(pc.lists)-1].next++
	if !children.Message.IsEmpty() {
		pc.lists = append(pc.lists, newPackageTargetsList(children))
	}
	for len(pc.lists) > 0 && pc.lists[len(pc.lists)-1].isExhausted() {
		pc.lists = pc.lists[:len(pc.lists)-1]
	}
	if len(pc.lists) == 0 {
		return false, nil
	}
	return true, pc.updateFirstName()
}

// packageTargetsCursorHeap is a heap of cursors of B-trees of targets,
// ordered by the name of the first target in the entry that is to be
// processed next.
type packageTargetsCursorHeap[TReference any] struct {
	ds.Slice[*packageTargetsCursor[TReference]]
}

func (h packageTargetsCursorHeap[TReference]) Less(i, j int) bool {
	return h.Slice[i].firstName < h.Slice[j].firstName
}

func (c *baseComputer[TReference, TMetadata]) ComputePackageTargetsValue(ctx context.Context, key model_analysis_pb.PackageTargets_KeyView, e PackageTargetsEnvironment[TReference, TMetadata]) (PatchedPackageTargetsValue[TMetadata], error) {
	analysisEncoders, gotAnalysisEncoders := getAnalysisEncoders(e)

	packageValue := e.GetPackageValue((&model_analysis_pb.Package_KeyBuilder{}).
		SetLabel(key.GetPackage()).
		SetMacroInstanceName(key.GetMacroInstanceName()))
	if !packageValue.IsSet() || !gotAnalysisEncoders {
		return PatchedPackageTargetsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	analysisReaders := &analysisEncoders.Readers
	// Create cursors for the targets declared by the package or
	// macro instance itself, and for all targets declared by the
	// macro instances it declares.
	var cursors packageTargetsCursorHeap[TReference]
	addCursor := func(targets model_core.Message[protorecord.Repeated[model_analysis_pb.TargetListView], TReference]) error {
		if !targets.Message.IsEmpty() {
			cursor, err := newPackageTargetsCursor(targets)
			if err != nil {
				return err
			}
			cursors.Slice = append(cursors.Slice, cursor)
		}
		return nil
	}
	if err := addCursor(model_core.Nested(packageValue, packageValue.Message.GetTargets())); err != nil {
		return PatchedPackageTargetsValue[TMetadata]{}, err
	}

	// Request the targets of all macro instances before returning
	// ErrMissingDependency, so that they can be expanded in
	// parallel.
	missingDependencies := false
	var errIter error
	for entry := range btree.AllLeaves(
		ctx,
		analysisReaders.MacroExpansionContextEntry,
		model_core.Nested(packageValue, packageValue.Message.GetMacroExpansionContexts()),
		func(entry model_core.Message[model_starlark_pb.MacroExpansionContext_EntryView, TReference]) (model_core_pb.DecodableReferenceView, error) {
			return entry.Message.GetParent().GetReference(), nil
		},
		&errIter,
	) {
		level := entry.Message.GetLeaf()
		if !level.IsSet() {
			return PatchedPackageTargetsValue[TMetadata]{}, errors.New("not a valid leaf entry")
		}
		if key.GetExcludeFinalizers() && level.GetDefinition().GetRootMacroInstanceDefinition().GetFinalizer() == model_starlark_pb.MacroInstance_FINALIZER {
			continue
		}
		macroInstanceTargets := e.GetPackageTargetsValue((&model_analysis_pb.PackageTargets_KeyBuilder{}).
			SetPackage(key.GetPackage()).
			SetMacroInstanceName(append(slices.Clip(key.GetMacroInstanceName()), level.GetNameSuffix())).
			SetExcludeFinalizers(key.GetExcludeFinalizers()))
		if !macroInstanceTargets.IsSet() {
			missingDependencies = true
			continue
		}
		if err := addCursor(model_core.Nested(macroInstanceTargets, macroInstanceTargets.Message.GetTargets())); err != nil {
			return PatchedPackageTargetsValue[TMetadata]{}, err
		}
	}
	if errIter != nil {
		return PatchedPackageTargetsValue[TMetadata]{}, errIter
	}
	if missingDependencies {
		return PatchedPackageTargetsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	if len(cursors.Slice) == 1 {
		// Only a single list of targets is non-empty, meaning it
		// can be returned as is.
		targets := cursors.Slice[0].lists[0].targets
		patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
		createMetadata := model_core.NewExistingObjectMetadataCreator(targets.OutgoingReferences, e)
		value := &model_analysis_pb.PackageTargets_ValueBuilder{}
		for target := range targets.Message.Values() {
			value.AddTargets(model_core.EmbedView(patcher, model_core.Nested(targets, target), createMetadata))
		}
		return model_core.NewPatchedMessage(value, patcher), nil
	}

	// Merge all lists of targets. Subtrees that don't overlap with
	// any of the other lists are copied without being traversed.
	heap.Init(&cursors)

	treeBuilder := c.newPackageTargetsTreeBuilder(ctx, analysisEncoders, e)
	defer treeBuilder.Discard()
	for cursors.Len() > 0 {
		cursor := heap.Pop(&cursors).(*packageTargetsCursor[TReference])
		entry := cursor.head()
		var children model_core.Message[protorecord.Repeated[model_analysis_pb.TargetListView], TReference]
		switch entry.Message.WhichLevel() {
		case model_core_btree_pb.Node_Leaf_case:
			node, err := btree.NewNodeFromView(targetListSummarizer{}, entry, e)
			if err != nil {
				return PatchedPackageTargetsValue[TMetadata]{}, err
			}
			if err := treeBuilder.PushChild(node); err != nil {
				return PatchedPackageTargetsValue[TMetadata]{}, err
			}
		case model_core_btree_pb.Node_Parent_case:
			parent := entry.Message.GetParent()
			if cursors.Len() == 0 || parent.GetSummary().GetLastName() < cursors.Slice[0].firstName {
				// None of the other lists contain any
				// targets in the range of this subtree.
				// Copy it in its entirety.
				node, err := btree.NewNodeFromView(targetListSummarizer{}, entry, e)
				if err != nil {
					return PatchedPackageTargetsValue[TMetadata]{}, err
				}
				if err := treeBuilder.PushChild(node); err != nil {
					return PatchedPackageTargetsValue[TMetadata]{}, err
				}
			} else {
				// Subtree overlaps with other lists.
				// Merge its children.
				var err error
				children, err = model_parser.Dereference(ctx, analysisReaders.PackageValueTarget, model_core.Nested(entry, parent.GetReference()))
				if err != nil {
					return PatchedPackageTargetsValue[TMetadata]{}, err
				}
			}
		default:
			return PatchedPackageTargetsValue[TMetadata]{}, errors.New("invalid target level type")
		}

		if nonEmpty, err := cursor.advance(children); err != nil {
			return PatchedPackageTargetsValue[TMetadata]{}, err
		} else if nonEmpty {
			heap.Push(&cursors, cursor)
		}
	}

	targetsList, err := treeBuilder.FinalizeList()
	if err != nil {
		return PatchedPackageTargetsValue[TMetadata]{}, err
	}
	value := &model_analysis_pb.PackageTargets_ValueBuilder{}
	value.SetTargets(btree.BuildAll(targetsList.Message))
	return model_core.NewPatchedMessage(value, targetsList.Patcher), nil
}

// PackageTargetsEnvironmentForTesting is used to generate mocks for
// testing ComputePackageTargetsValue().
type PackageTargetsEnvironmentForTesting PackageTargetsEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
