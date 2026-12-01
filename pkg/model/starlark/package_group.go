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
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/inlinedtree"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_format "bonanza.build/pkg/model/format"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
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

// packageGroupNodeToBuilder converts the data contained in a tree of packageGroupNode to
// its builder counterpart.
func packageGroupNodeToBuilder[TMetadata model_core.ReferenceMetadata](ctx context.Context, n *packageGroupNode, encoder model_encoding.DeterministicBinaryEncoder, inlinedTreeOptions inlinedtree.Options, objectCapturer model_core.CreatedObjectCapturer[TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata], error) {
	inlineCandidates := make(inlinedtree.CandidateList[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata], 0, 2)
	defer inlineCandidates.Discard()

	// Set the IncludeSubpackages field.
	inlineCandidates = append(inlineCandidates, inlinedtree.AlwaysInline(
		model_core.NewReferenceMessagePatcher[TMetadata](),
		func(subpackages model_core.PatchedMessage[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata]) {
			subpackages.Message.SetIncludeSubpackages(n.includeSubpackages)
		},
	))

	// If one or more subpackages are present, set the overrides field.
	if len(n.subpackages) > 0 {
		overrides := &list_pb.ListBuilder[model_starlark_pb.PackageGroup_PackageView]{}
		patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
		for _, component := range slices.Sorted(maps.Keys(n.subpackages)) {
			nChild := n.subpackages[component]
			subpackages, err := packageGroupNodeToBuilder[TMetadata](ctx, nChild, encoder, inlinedTreeOptions, objectCapturer)
			if err != nil {
				return model_core.PatchedMessage[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata]{}, err
			}
			overrides.AddElements((&model_starlark_pb.PackageGroup_PackageBuilder{}).
				SetComponent(component).
				SetIncludePackage(nChild.includePackage).
				SetSubpackages(subpackages.Message.Build()).Build())
			patcher.Merge(subpackages.Patcher)
		}
		inlineCandidates = append(inlineCandidates, inlinedtree.Candidate[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata]{
			ExternalMessage: model_core.NewPatchedMessage(model_format.Builder[*list_pb.ListBuilder[model_starlark_pb.PackageGroup_PackageView]]{}.NewMarshaler(overrides), patcher),
			Encoder:         encoder,
			ParentAppender: inlinedtree.Capturing(ctx, objectCapturer, func(
				subpackages model_core.PatchedMessage[*model_starlark_pb.PackageGroup_SubpackagesBuilder, TMetadata],
				externalObject *model_core.Decodable[model_core.MetadataEntry[TMetadata]],
			) {
				if externalObject == nil {
					subpackages.Message.SetOverridesInline(overrides.Build())
				} else {
					subpackages.Message.SetOverridesExternal(subpackages.Patcher.AddDecodableReference(*externalObject).Build())
				}
			}),
		})
	}

	return inlinedtree.Build(inlineCandidates, inlinedTreeOptions)
}

// NewPackageGroupFromVisibility generates a PackageGroup message based
// on a sequence of "visibility" labels provided to repo(), package(),
// or rule targets.
func NewPackageGroupFromVisibility[TMetadata model_core.ReferenceMetadata](ctx context.Context, visibility []pg_label.ResolvedLabel, encoder model_encoding.DeterministicBinaryEncoder, inlinedTreeOptions inlinedtree.Options, objectCapturer model_core.CreatedObjectCapturer[TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.PackageGroupBuilder, TMetadata], error) {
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

	treeBuilder, err := packageGroupNodeToBuilder[TMetadata](ctx, &tree, encoder, inlinedTreeOptions, objectCapturer)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.PackageGroupBuilder, TMetadata]{}, err
	}

	sort.Strings(includePackageGroups)
	return model_core.NewPatchedMessage(
		(&model_starlark_pb.PackageGroupBuilder{}).SetTree(treeBuilder.Message.Build()).SetIncludePackageGroups(slices.Compact(includePackageGroups)),
		treeBuilder.Patcher,
	), nil
}

// ReadPackageGroupOverrides obtains the inline or external overrides of a package group node.
func ReadPackageGroupOverrides[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.PackageGroup_PackageView]],
	subpackages model_core.Message[model_starlark_pb.PackageGroup_SubpackagesView, TReference],
) (model_core.Message[list_pb.ListView[model_starlark_pb.PackageGroup_PackageView], TReference], error) {
	switch subpackages.Message.WhichOverrides() {
	case model_starlark_pb.PackageGroup_Subpackages_OverridesInline_case:
		return model_core.Nested(subpackages, subpackages.Message.GetOverridesInline()), nil
	case model_starlark_pb.PackageGroup_Subpackages_OverridesExternal_case:
		overrides, err := model_parser.Dereference(ctx, reader, model_core.Nested(subpackages, subpackages.Message.GetOverridesExternal()))
		if err != nil {
			return overrides, fmt.Errorf("failed to load overrides: %w", err)
		}
		return overrides, nil
	default:
		return model_core.Message[list_pb.ListView[model_starlark_pb.PackageGroup_PackageView], TReference]{}, nil
	}
}

// decodePackageGroupNode converts a tree of packages stored in a
// PackageGroup message back to a tree of packageGroupNode, so that it
// can be modified.
func decodePackageGroupNode[TReference any](
	ctx context.Context,
	overridesReader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.PackageGroup_PackageView]],
	subpackages model_core.Message[model_starlark_pb.PackageGroup_SubpackagesView, TReference],
	includePackage bool,
) (*packageGroupNode, error) {
	n := &packageGroupNode{
		includePackage:     includePackage,
		includeSubpackages: subpackages.Message.GetIncludeSubpackages(),
		subpackages:        map[string]*packageGroupNode{},
	}

	overrides, err := ReadPackageGroupOverrides(ctx, overridesReader, subpackages)
	if err != nil {
		return nil, err
	}

	for p := range overrides.Message.GetElements().Values() {
		child, err := decodePackageGroupNode(ctx, overridesReader, model_core.Nested(overrides, p.GetSubpackages()), p.GetIncludePackage())
		if err != nil {
			return nil, fmt.Errorf("package %#v: %w", p.GetComponent(), err)
		}
		n.subpackages[p.GetComponent()] = child
	}
	return n, nil
}

// AddPackageToPackageGroup returns a copy of a PackageGroup message to
// which a single package has been added. If the package is already
// part of the package group, the original message is returned.
func AddPackageToPackageGroup[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	overridesReader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.PackageGroup_PackageView]],
	packageGroup model_core.Message[model_starlark_pb.PackageGroupView, TReference],
	canonicalPackage pg_label.CanonicalPackage,
	encoder model_encoding.DeterministicBinaryEncoder,
	inlinedTreeOptions inlinedtree.Options,
	objectManager model_core.ObjectManager[TReference, TMetadata],
) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata], error) {
	tree, err := decodePackageGroupNode(ctx, overridesReader, model_core.Nested(packageGroup, packageGroup.Message.GetTree()), false)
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

	treeBuilder, err := packageGroupNodeToBuilder[TMetadata](ctx, tree, encoder, inlinedTreeOptions, objectManager)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.PackageGroupView], TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(
		(&model_starlark_pb.PackageGroupBuilder{}).
			SetTree(treeBuilder.Message.Build()).
			SetIncludePackageGroups(packageGroup.Message.GetIncludePackageGroups()).Build(),
		treeBuilder.Patcher,
	), nil
}

// ObjectManagerForTesting is used to generate mocks for
// NewPackageGroupFromVisibility()'s unit tests.
type ObjectManagerForTesting = model_core.ObjectManager[object.LocalReference, model_core.CreatedObjectTree]
