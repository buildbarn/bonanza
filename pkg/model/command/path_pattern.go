package command

import (
	"context"
	"iter"
	"maps"
	"slices"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/spill"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_command_pb "bonanza.build/pkg/proto/model/command"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// pathPatternChild is a child of a PathPattern under construction.
type pathPatternChild[TMetadata model_core.ReferenceMetadata] struct {
	name    string
	pattern model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]
}

// NewPathPatternMatchingEverything returns a PathPattern message that
// matches a path, and if it is a directory, all of its children.
func NewPathPatternMatchingEverything[TMetadata model_core.ReferenceMetadata]() model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata] {
	return model_core.NewSimplePatchedMessage[TMetadata]((&model_command_pb.PathPatternBuilder{}).Build())
}

// newPathPattern creates a PathPattern message, given its children
// sorted by name. The children are stored in a B-tree, whose root is
// spilled into a separate object if the pattern is large. If no
// children are provided, the pattern matches everything. Ownership of
// the patterns of the children is transferred to newPathPattern().
func newPathPattern[TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	options btree.Options[TMetadata],
	children []pathPatternChild[TMetadata],
) (model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata], error) {
	if len(children) == 0 {
		return NewPathPatternMatchingEverything[TMetadata](), nil
	}

	childrenBuilder := btree.NewBuilder(
		ctx,
		options,
		btree.Summarizer[model_command_pb.PathPattern_ChildView, wellknown.EmptyView, struct{}](btree.NoSummarizer[model_command_pb.PathPattern_ChildView]{}),
	)
	defer childrenBuilder.Discard()
	for i, child := range children {
		if err := childrenBuilder.PushLeaf(
			model_core.NewPatchedMessage(
				(&model_command_pb.PathPattern_ChildBuilder{}).
					SetName(child.name).
					SetPattern(child.pattern.Message).
					Build(),
				child.pattern.Patcher,
			),
			struct{}{},
		); err != nil {
			for _, remainingChild := range children[i+1:] {
				remainingChild.pattern.Discard()
			}
			return model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]{}, err
		}
	}
	childList, err := childrenBuilder.FinalizeList()
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]{}, err
	}

	pattern, err := spill.Build(
		ctx,
		spill.Options[TMetadata]{
			Capturer:         options.Capturer,
			Encoder:          options.Encoder,
			ReferenceFormat:  options.ChunkingParameters.GetReferenceFormat(),
			MinimumSizeBytes: options.ChunkingParameters.GetMinimumSizeBytes(),
		},
		model_core.NewSimplePatchedMessage[TMetadata](&model_command_pb.PathPatternBuilder{}),
		spill.NewListField(
			(*model_command_pb.PathPatternBuilder).SetChildren,
			model_core.NewPatchedMessage(btree.BuildAll(childList.Message), childList.Patcher),
		),
	)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(pattern.Message.Build(), pattern.Patcher), nil
}

// PrependDirectoryToPathPattern prepends a single pathname component
// to a PathPattern, by creating a pattern that only matches a child
// with a given name, to which the provided pattern is applied.
//
// One use case for this is when a target action's command is
// computed. A PathPattern will already be present, but it does not yet
// have the "bazel-out/${configuration}/bin" path prefix.
func PrependDirectoryToPathPattern[TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	options btree.Options[TMetadata],
	name string,
	pattern model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata],
) (model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata], error) {
	return newPathPattern(ctx, options, []pathPatternChild[TMetadata]{{
		name:    name,
		pattern: pattern,
	}})
}

// PathPatternSet is a set of relative pathname strings that should be
// captured by a remote worker after execution of an action completes.
type PathPatternSet[TMetadata model_core.ReferenceMetadata] struct {
	children map[string]*PathPatternSet[TMetadata]
	included bool
}

// Add a relative pathname string to the set.
func (s *PathPatternSet[TMetadata]) Add(path iter.Seq[string]) {
	for component := range path {
		sChild, ok := s.children[component]
		if !ok {
			if s.children == nil {
				s.children = map[string]*PathPatternSet[TMetadata]{}
			}
			sChild = &PathPatternSet[TMetadata]{}
			s.children[component] = sChild
		}
		s = sChild
	}
	s.included = true
}

// Build converts the set of relative pathname strings to a PathPattern
// message that can be embedded in a Command message, which is to be
// processed by a remote worker.
func (s *PathPatternSet[TMetadata]) Build(
	ctx context.Context,
	options btree.Options[TMetadata],
) (model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata], error) {
	if s.included {
		return NewPathPatternMatchingEverything[TMetadata](), nil
	}
	if len(s.children) == 0 {
		panic("leaf path should have been included in the path pattern set")
	}

	children := make([]pathPatternChild[TMetadata], 0, len(s.children))
	for _, name := range slices.Sorted(maps.Keys(s.children)) {
		pattern, err := s.children[name].Build(ctx, options)
		if err != nil {
			for _, child := range children {
				child.pattern.Discard()
			}
			return model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata]{}, err
		}
		children = append(children, pathPatternChild[TMetadata]{
			name:    name,
			pattern: pattern,
		})
	}
	return newPathPattern(ctx, options, children)
}

// PathPatternGetChildren returns the children of a path pattern,
// sorted by name. If the pattern matches everything, nil is returned.
// Patterns that don't match everything always have at least one child.
func PathPatternGetChildren[TReference any](
	ctx context.Context,
	patternReader model_parser.MessageObjectReader[TReference, model_command_pb.PathPatternView],
	childListReader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_command_pb.PathPattern_ChildNodeView]],
	pattern model_core.Message[model_command_pb.PathPatternView, TReference],
) ([]model_core.Message[model_command_pb.PathPattern_ChildView, TReference], error) {
	if !pattern.Message.GetChildren().IsSet() {
		return nil, nil
	}
	childList, err := spill.GetList(ctx, patternReader, pattern, model_command_pb.PathPatternView.GetChildren)
	if err != nil {
		return nil, err
	}
	var children []model_core.Message[model_command_pb.PathPattern_ChildView, TReference]
	var errIter error
	for child := range btree.AllLeaves(ctx, childListReader, childList, &errIter) {
		children = append(children, child)
	}
	if errIter != nil {
		return nil, errIter
	}
	if len(children) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Path pattern has an empty list of children")
	}
	return children, nil
}
