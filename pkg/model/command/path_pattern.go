package command

import (
	"context"
	"iter"
	"maps"
	"slices"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/inlinedtree"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_format "bonanza.build/pkg/model/format"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_command_pb "bonanza.build/pkg/proto/model/command"
)

// GetPathPatternWithChildren returns a PathPattern message that either
// has its children inlined into it, or referenced as an external
// object.
func GetPathPatternWithChildren[TMetadata model_core.ReferenceMetadata](
	children model_core.PatchedMessage[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata],
	externalObject *model_core.Decodable[model_core.MetadataEntry[TMetadata]],
	patcher *model_core.ReferenceMessagePatcher[TMetadata],
) *model_command_pb.PathPatternBuilder {
	pattern := &model_command_pb.PathPatternBuilder{}
	if children.Message == nil {
		return pattern
	}
	if externalObject == nil {
		return pattern.SetChildrenInline(children.Message.Build())
	}
	return pattern.SetChildrenExternal(patcher.AddDecodableReference(*externalObject).Build())
}

// NewPathPatternWithInlineChildren returns a PathPattern message that
// has its children inlined into it. If no children are provided, the
// pattern matches everything. The result can be stored in a Spillable
// field, which takes care of storing it in a separate object if
// needed.
func NewPathPatternWithInlineChildren[TMetadata model_core.ReferenceMetadata](
	children model_core.PatchedMessage[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata],
) model_core.PatchedMessage[protorecord.Built[model_command_pb.PathPatternView], TMetadata] {
	return model_core.NewPatchedMessage(GetPathPatternWithChildren(children, nil, children.Patcher).Build(), children.Patcher)
}

// PathPatternChildrenMarshaler prepares optional children for use as
// an inlining candidate. A nil builder denotes an unrestricted pattern.
func PathPatternChildrenMarshaler[TMetadata model_core.ReferenceMetadata](children model_core.PatchedMessage[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata]) model_core.PatchedMessage[protorecord.MessageBuilder, TMetadata] {
	if children.Message == nil {
		return model_core.NewPatchedMessage(protorecord.MessageBuilder(nil), children.Patcher)
	}
	return children.ToMarshaler(model_format.Builder[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView]]{})
}

// GetPathPatternInlineCandidate creates a candidate for either inlining
// a path pattern child, or storing it externally. This candidate can be
// provided to inlinedtree.Build() to construct a PathPattern, which may
// get spread out across multiple objects if it gets too big.
func GetPathPatternInlineCandidate[TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	name string,
	grandChildren model_core.PatchedMessage[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata],
	encoder model_encoding.DeterministicBinaryEncoder,
	objectCapturer model_core.CreatedObjectCapturer[TMetadata],
) inlinedtree.Candidate[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata] {
	return inlinedtree.Candidate[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata]{
		ExternalMessage: PathPatternChildrenMarshaler(grandChildren),
		Encoder:         encoder,
		ParentAppender: inlinedtree.Capturing(ctx, objectCapturer, func(
			children model_core.PatchedMessage[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata],
			externalObject *model_core.Decodable[model_core.MetadataEntry[TMetadata]],
		) {
			children.Message.AddElements((&model_command_pb.PathPattern_ChildBuilder{}).
				SetName(name).
				SetPattern(GetPathPatternWithChildren(grandChildren, externalObject, children.Patcher).Build()).Build())
		}),
	}
}

// PrependDirectoryToPathPatternChildren prepends a single pathname
// component to a PathPattern.
//
// One use case for this is when a target action's comand is computed. A
// PathPattern will already be present, but it does not yet have the
// "bazel-out/${configuration}/bin" path prefix.
func PrependDirectoryToPathPatternChildren[TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	name string,
	grandChildren model_core.PatchedMessage[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata],
	encoder model_encoding.DeterministicBinaryEncoder,
	inlinedTreeOptions inlinedtree.Options,
	objectCapturer model_core.CreatedObjectCapturer[TMetadata],
) (model_core.PatchedMessage[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata], error) {
	return inlinedtree.Build(
		inlinedtree.CandidateList[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata]{
			GetPathPatternInlineCandidate(ctx, name, grandChildren, encoder, objectCapturer),
		},
		inlinedTreeOptions,
	)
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

// ToBuilder converts the set of relative pathname strings contained in
// the set to a PathPattern message that can be embedded in a Command
// message, which is to be processed by a remote worker.
func (s *PathPatternSet[TMetadata]) ToBuilder(
	ctx context.Context,
	encoder model_encoding.DeterministicBinaryEncoder,
	inlinedTreeOptions inlinedtree.Options,
	objectCapturer model_core.CreatedObjectCapturer[TMetadata],
) (model_core.PatchedMessage[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata], error) {
	if s.included {
		return model_core.NewSimplePatchedMessage[TMetadata]((*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView])(nil)), nil
	}

	if len(s.children) == 0 {
		panic("leaf path should have been included in the path pattern set")
	}

	inlineCandidates := make(inlinedtree.CandidateList[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata], 0, len(s.children))
	defer inlineCandidates.Discard()

	for _, name := range slices.Sorted(maps.Keys(s.children)) {
		grandChildren, err := s.children[name].ToBuilder(ctx, encoder, inlinedTreeOptions, objectCapturer)
		if err != nil {
			return model_core.PatchedMessage[*list_pb.ListBuilder[model_command_pb.PathPattern_ChildView], TMetadata]{}, err
		}
		inlineCandidates = append(inlineCandidates, GetPathPatternInlineCandidate(ctx, name, grandChildren, encoder, objectCapturer))
	}
	return inlinedtree.Build(inlineCandidates, inlinedTreeOptions)
}

// PathPatternGetChildren reads the children of a path pattern view.
func PathPatternGetChildren[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_command_pb.PathPattern_ChildView]],
	pathPattern model_core.Message[model_command_pb.PathPatternView, TReference],
) (model_core.Message[list_pb.ListView[model_command_pb.PathPattern_ChildView], TReference], error) {
	switch pathPattern.Message.WhichChildren() {
	case model_command_pb.PathPattern_ChildrenExternal_case:
		return model_parser.Dereference(ctx, reader, model_core.Nested(pathPattern, pathPattern.Message.GetChildrenExternal()))
	case model_command_pb.PathPattern_ChildrenInline_case:
		return model_core.Nested(pathPattern, pathPattern.Message.GetChildrenInline()), nil
	default:
		return model_core.Message[list_pb.ListView[model_command_pb.PathPattern_ChildView], TReference]{}, nil
	}
}
