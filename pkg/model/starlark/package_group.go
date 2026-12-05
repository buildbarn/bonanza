package starlark

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/spill"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"
)

// packageGroupNode is a simplified representation of the
// PackageGroup.Package and PackageGroup.Subpackages messages. It is
// used to construct new trees contained in PackageGroup.
type packageGroupNode struct {
	includePackage     bool
	includeSubpackages bool
	subpackages        map[string]*packageGroupNode
}

func (n *packageGroupNode) getOrCreate(name string) *packageGroupNode {
	if n.includeSubpackages {
		panic("attempted to look up node under node that already includes all children")
	}
	nSub, ok := n.subpackages[name]
	if !ok {
		nSub = &packageGroupNode{
			subpackages: map[string]*packageGroupNode{},
		}
		n.subpackages[name] = nSub
	}
	return nSub
}

// lookupPackage looks up the node that corresponds to a given canonical
// package name.
func (n *packageGroupNode) lookupPackage(canonicalPackage pg_label.CanonicalPackage) *packageGroupNode {
	nWalk := n.getOrCreate(canonicalPackage.GetCanonicalRepo().String())
	packagePath := canonicalPackage.GetPackagePath()
	for {
		if nWalk.includeSubpackages {
			return nil
		}
		if packagePath == "" {
			return nWalk
		}
		if split := strings.IndexByte(packagePath, '/'); split < 0 {
			nWalk = nWalk.getOrCreate(packagePath)
			packagePath = ""
		} else {
			nWalk = nWalk.getOrCreate(packagePath[:split])
			packagePath = packagePath[split+1:]
		}
	}
}

// packageGroupPackageNodeSummarizer is the summarizer of B-trees of
// type PackageGroup.PackageNode, whose parent nodes hold the component
// of the first package contained in them.
var packageGroupPackageNodeSummarizer = btree.FirstKeySummarizer[model_starlark_pb.PackageGroup_PackageView, model_starlark_pb.PackageGroupPackageNodeSummaryView, string]{
	LeafKey:   model_starlark_pb.PackageGroup_PackageView.GetComponent,
	ParentKey: model_starlark_pb.PackageGroupPackageNodeSummaryView.GetFirstComponent,
	BuildKey: func(firstComponent string) protorecord.Built[model_starlark_pb.PackageGroupPackageNodeSummaryView] {
		return (&model_starlark_pb.PackageGroupPackageNodeSummaryBuilder{}).SetFirstComponent(firstComponent).Build()
	},
}

// newPackageGroupBTreeOptions returns the options that are needed to
// construct the trees of package groups.
func newPackageGroupBTreeOptions[TMetadata model_core.ReferenceMetadata](encoder model_encoding.DeterministicBinaryEncoder, chunkingParameters chunking.Parameters, objectCapturer model_core.CreatedObjectCapturer[TMetadata]) btree.Options[TMetadata] {
	return btree.Options[TMetadata]{
		Capturer:           objectCapturer,
		Encoder:            encoder,
		ChunkingParameters: chunkingParameters,
	}
}

// packageGroupNodeToBuilder converts the data contained in a tree of
// packageGroupNode to its builder counterpart. The overrides of each
// level are stored in a B-tree, whose root is spilled into a separate
// object if the level is large.
func packageGroupNodeToBuilder[TMetadata model_core.ReferenceMetadata](ctx context.Context, n *packageGroupNode, options btree.Options[TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata], error) {
	subpackages := model_core.NewSimplePatchedMessage[TMetadata](
		(&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).SetIncludeSubpackages(n.includeSubpackages),
	)
	if len(n.subpackages) == 0 {
		return subpackages, nil
	}

	overridesBuilder := btree.NewBuilder(
		ctx,
		options,
		btree.Summarizer[model_starlark_pb.PackageGroup_PackageView, model_starlark_pb.PackageGroupPackageNodeSummaryView, string](packageGroupPackageNodeSummarizer),
	)
	defer overridesBuilder.Discard()
	for _, component := range slices.Sorted(maps.Keys(n.subpackages)) {
		nChild := n.subpackages[component]
		childSubpackages, err := packageGroupNodeToBuilder(ctx, nChild, options)
		if err != nil {
			return model_core.PatchedMessage[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata]{}, err
		}
		if err := overridesBuilder.PushLeaf(
			model_core.NewPatchedMessage(
				(&model_starlark_pb.PackageGroup_PackageBuilder{}).
					SetComponent(component).
					SetIncludePackage(nChild.includePackage).
					SetSubpackages(childSubpackages.Message.Build()).
					Build(),
				childSubpackages.Patcher,
			),
			component,
		); err != nil {
			return model_core.PatchedMessage[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata]{}, err
		}
	}
	overrides, err := overridesBuilder.FinalizeList()
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata]{}, err
	}

	return spill.Build(
		ctx,
		spill.Options[TMetadata]{
			Capturer:         options.Capturer,
			Encoder:          options.Encoder,
			ReferenceFormat:  options.ChunkingParameters.GetReferenceFormat(),
			MinimumSizeBytes: options.ChunkingParameters.GetMinimumSizeBytes(),
		},
		subpackages,
		spill.NewListField(
			(*model_starlark_pb.PackageGroup_SubpackagesBuilder).SetOverrides,
			model_core.NewPatchedMessage(btree.BuildAll(overrides.Message), overrides.Patcher),
		),
	)
}

// NewPackageGroupFromVisibility generates a PackageGroup message based
// on a sequence of "visibility" labels provided to repo(), package(),
// or rule targets.
func NewPackageGroupFromVisibility[TMetadata model_core.ReferenceMetadata](ctx context.Context, visibility []pg_label.ResolvedLabel, encoder model_encoding.DeterministicBinaryEncoder, chunkingParameters chunking.Parameters, objectCapturer model_core.CreatedObjectCapturer[TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.PackageGroupBuilder, TMetadata], error) {
	tree := packageGroupNode{
		subpackages: map[string]*packageGroupNode{},
	}
	var includePackageGroups []string

	for _, resolvedLabel := range visibility {
		canonicalLabel, err := resolvedLabel.AsCanonical()
		if err != nil {
			// Label points to an invalid repo. For
			// consistency with Bazel, discard the entry.
			//
			// TODO: Maybe we should record that this
			// happened as part of the resulting
			// PackageGroup? That way we can improve
			// visibility related error messages to state
			// that this may be caused by invalid labels.
			continue
		}

		canonicalPackage := canonicalLabel.GetCanonicalPackage()
		packagePath := canonicalPackage.GetPackagePath()
		targetName := canonicalLabel.GetTargetName().String()
		if packagePath == "visibility" {
			// Special labels under //visibility:*.
			switch targetName {
			case "private":
				if len(visibility) > 1 {
					return model_core.PatchedMessage[*model_starlark_pb.PackageGroupBuilder, TMetadata]{}, errors.New("//visibility:private may not be combined with other labels")
				}
				return model_core.NewSimplePatchedMessage[TMetadata]((&model_starlark_pb.PackageGroupBuilder{}).
					SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).Build())), nil
			case "public":
				if len(visibility) > 1 {
					return model_core.PatchedMessage[*model_starlark_pb.PackageGroupBuilder, TMetadata]{}, errors.New("//visibility:public may not be combined with other labels")
				}
				return model_core.NewSimplePatchedMessage[TMetadata]((&model_starlark_pb.PackageGroupBuilder{}).
					SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).SetIncludeSubpackages(true).Build())), nil
			}
		}

		switch targetName {
		case "__pkg__":
			// Include a single package.
			if n := tree.lookupPackage(canonicalPackage); n != nil {
				n.includePackage = true
			}
		case "__subpackages__":
			// Include a package and all of its children.
			if n := tree.lookupPackage(canonicalPackage); n != nil {
				*n = packageGroupNode{
					includePackage:     true,
					includeSubpackages: true,
				}
			}
		default:
			// Reference to another package group that
			// should be merged into this set of packages.
			includePackageGroups = append(includePackageGroups, canonicalLabel.String())
		}
	}

	treeBuilder, err := packageGroupNodeToBuilder(ctx, &tree, newPackageGroupBTreeOptions(encoder, chunkingParameters, objectCapturer))
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.PackageGroupBuilder, TMetadata]{}, err
	}

	sort.Strings(includePackageGroups)
	return model_core.NewPatchedMessage(
		(&model_starlark_pb.PackageGroupBuilder{}).SetTree(treeBuilder.Message.Build()).SetIncludePackageGroups(protorecord.BuildRepeatedString(slices.Compact(includePackageGroups)...)),
		treeBuilder.Patcher,
	), nil
}

// LookupPackageGroupPackage looks up the package with a given
// component in a level of the tree of a package group. If no such
// package exists, a message that is not set is returned.
func LookupPackageGroupPackage[TReference any](
	ctx context.Context,
	readers *ValueReaders[TReference],
	subpackages model_core.Message[model_starlark_pb.PackageGroup_SubpackagesView, TReference],
	component string,
) (model_core.Message[model_starlark_pb.PackageGroup_PackageView, TReference], error) {
	overrides, err := spill.GetList(ctx, readers.PackageGroupSubpackages, subpackages, model_starlark_pb.PackageGroup_SubpackagesView.GetOverrides)
	if err != nil {
		return model_core.Message[model_starlark_pb.PackageGroup_PackageView, TReference]{}, fmt.Errorf("failed to load overrides: %w", err)
	}
	return btree.Find(
		ctx,
		readers.PackageGroupPackage,
		overrides,
		packageGroupPackageNodeSummarizer,
		func(leaf model_starlark_pb.PackageGroup_PackageView) int {
			return strings.Compare(component, leaf.GetComponent())
		},
		func(firstComponent string) int {
			return strings.Compare(component, firstComponent)
		},
	)
}

// decodePackageGroupNode converts a tree of packages stored in a
// PackageGroup message back to a tree of packageGroupNode, so that it
// can be modified.
func decodePackageGroupNode[TReference any](
	ctx context.Context,
	readers *ValueReaders[TReference],
	subpackages model_core.Message[model_starlark_pb.PackageGroup_SubpackagesView, TReference],
	includePackage bool,
) (*packageGroupNode, error) {
	n := &packageGroupNode{
		includePackage:     includePackage,
		includeSubpackages: subpackages.Message.GetIncludeSubpackages(),
		subpackages:        map[string]*packageGroupNode{},
	}

	overrides, err := spill.GetList(ctx, readers.PackageGroupSubpackages, subpackages, model_starlark_pb.PackageGroup_SubpackagesView.GetOverrides)
	if err != nil {
		return nil, fmt.Errorf("failed to load overrides: %w", err)
	}
	var errIter error
	for p := range btree.AllLeaves(ctx, readers.PackageGroupPackage, overrides, &errIter) {
		child, err := decodePackageGroupNode(ctx, readers, model_core.Nested(p, p.Message.GetSubpackages()), p.Message.GetIncludePackage())
		if err != nil {
			return nil, fmt.Errorf("package %#v: %w", p.Message.GetComponent(), err)
		}
		n.subpackages[p.Message.GetComponent()] = child
	}
	if errIter != nil {
		return nil, errIter
	}
	return n, nil
}

// AddPackageToPackageGroup returns a copy of a PackageGroup message to
// which a single package has been added. If the package is already
// part of the package group, the original message is returned.
func AddPackageToPackageGroup[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	readers *ValueReaders[TReference],
	packageGroup model_core.Message[model_starlark_pb.PackageGroupView, TReference],
	canonicalPackage pg_label.CanonicalPackage,
	encoder model_encoding.DeterministicBinaryEncoder,
	chunkingParameters chunking.Parameters,
	objectManager model_core.ObjectManager[TReference, TMetadata],
) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata], error) {
	tree, err := decodePackageGroupNode(ctx, readers, model_core.Nested(packageGroup, packageGroup.Message.GetTree()), false)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata]{}, err
	}
	if tree.includeSubpackages {
		// Package group is public.
		return model_core.Patch(objectManager, packageGroup), nil
	}
	n := tree.lookupPackage(canonicalPackage)
	if n == nil || n.includePackage {
		// Package is already part of the package group.
		return model_core.Patch(objectManager, packageGroup), nil
	}
	n.includePackage = true

	treeBuilder, err := packageGroupNodeToBuilder(ctx, tree, newPackageGroupBTreeOptions[TMetadata](encoder, chunkingParameters, objectManager))
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(
		(&model_starlark_pb.PackageGroupBuilder{}).
			SetTree(treeBuilder.Message.Build()).
			SetIncludePackageGroups(model_core.Patch(objectManager, model_core.Nested(packageGroup, packageGroup.Message.GetIncludePackageGroups())).Merge(treeBuilder.Patcher)).Build(),
		treeBuilder.Patcher,
	), nil
}

// ObjectManagerForTesting is used to generate mocks for
// NewPackageGroupFromVisibility()'s unit tests.
type ObjectManagerForTesting = model_core.ObjectManager[object.LocalReference, model_core.CreatedObjectTree]
