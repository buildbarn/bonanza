package btree

import (
	"context"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"
)

// traverser is called by allLeaves() to extract references of nested
// parent objects from B-tree entries. If the entry is a parent, it
// returns the reference to the child object. Otherwise, it returns a
// reference view that is not set.
type traverser[TNode, TReference any] func(model_core.Message[TNode, TReference]) (model_core_pb.DecodableReferenceView, error)

// allLeaves can be used to iterate all leaf entries contained in a B-tree.
//
// If an error occurs during iteration, it is stored in errOut. errOut is
// not modified otherwise, not even when iteration is stopped early. This
// allows callers to wrap the resulting iterator, and store errors in
// errOut that are raised while processing leaf entries. Callers should
// therefore initialize errOut to nil prior to iteration.
func allLeaves[TNode protorecord.RepeatedElement[TNode], TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[TNode]],
	root model_core.Message[protorecord.Repeated[TNode], TReference],
	traverser traverser[TNode, TReference],
	errOut *error,
) iter.Seq[model_core.Message[TNode, TReference]] {
	type position struct {
		list  model_core.Message[protorecord.Repeated[TNode], TReference]
		index int
	}
	lists := []position{{list: root}}
	return func(yield func(model_core.Message[TNode, TReference]) bool) {
		for len(lists) > 0 {
			lastList := &lists[len(lists)-1]
			if lastList.index >= lastList.list.Message.Len() {
				lists = lists[:len(lists)-1]
				continue
			}
			entry := model_core.Nested(lastList.list, lastList.list.Message.At(lastList.index))
			lastList.index++
			childReference, err := traverser(entry)
			if err != nil {
				*errOut = err
				return
			}
			if !childReference.IsSet() {
				// traverser wants us to yield a leaf.
				if !yield(entry) {
					return
				}
				continue
			}
			// traverser wants us to enter a child.
			child, err := model_parser.Dereference(ctx, reader, model_core.Nested(entry, childReference))
			if err != nil {
				*errOut = err
				return
			}
			lists = append(lists, position{list: child})
		}
	}
}

// allLeavesSkippingDuplicateParents is identical to allLeaves(), except
// that it only traverses the first occurrence of a parent object. This
// can be used to traverse structures that contain a large amount of
// redundancy, such as depsets.
//
// Note that this function does not perform deduplication of leaves.
// Only parents are deduplicated.
func allLeavesSkippingDuplicateParents[TNode protorecord.RepeatedElement[TNode], TReference object.BasicReference](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.Repeated[TNode]],
	root model_core.Message[protorecord.Repeated[TNode], TReference],
	traverser traverser[TNode, TReference],
	parentsSeen map[model_core.Decodable[object.LocalReference]]struct{},
	errOut *error,
) iter.Seq[model_core.Message[TNode, TReference]] {
	return func(yield func(model_core.Message[TNode, TReference]) bool) {
		var errIter error
		for entry := range allLeaves(
			ctx,
			reader,
			root,
			func(m model_core.Message[TNode, TReference]) (model_core_pb.DecodableReferenceView, error) {
				parentReferenceMessage, err := traverser(m)
				if err != nil || !parentReferenceMessage.IsSet() {
					return parentReferenceMessage, err
				}
				parentReference, err := model_core.FlattenDecodableReference(model_core.Nested(m, parentReferenceMessage))
				if err != nil {
					return model_core_pb.DecodableReferenceView{}, err
				}
				key := model_core.CopyDecodable(parentReference, parentReference.Value.GetLocalReference())
				if _, ok := parentsSeen[key]; ok {
					// Parent was already seen before.
					// Yield it, so that it can be skipped
					// below.
					return model_core_pb.DecodableReferenceView{}, nil
				}

				// Parent was not seen before. Enter it.
				parentsSeen[key] = struct{}{}
				return parentReferenceMessage, nil
			},
			&errIter,
		) {
			if parentReferenceMessage, err := traverser(entry); err == nil && parentReferenceMessage.IsSet() {
				// Parent that was traversed previously,
				// which needs to be skipped.
				continue
			}
			if !yield(entry) {
				return
			}
		}
		if errIter != nil {
			*errOut = errIter
		}
	}
}
