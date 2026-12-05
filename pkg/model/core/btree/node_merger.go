package btree

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

// NodeMerger is invoked whenever a list of tree nodes is gathered that
// should be placed as siblings in a single B-tree object. It is
// responsible for constructing the B-tree object and yielding a message
// that can be placed in the parent object to reference it.
type NodeMerger[TNode builderNode, TMetadata model_core.ReferenceMetadata] func(model_core.PatchedMessage[[]TNode, TMetadata]) (model_core.PatchedMessage[TNode, TMetadata], error)

// NodeMergerForTesting is an instantiation of NodeMerger for generating
// mocks to be used by tests.
type NodeMergerForTesting NodeMerger[NodeForTesting, model_core.ReferenceMetadata]

// newObjectCreatingNodeMerger creates a NodeMerger that stores nodes in
// an object, and computes a parent node referring to it.
func newObjectCreatingNodeMerger[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
	TMetadata model_core.ReferenceMetadata,
](
	encoder model_encoding.DeterministicBinaryEncoder,
	referenceFormat object.ReferenceFormat,
	computeParentNode parentNodeComputer[Node[TLeafView, TSummaryView, TSummary], TMetadata],
) NodeMerger[Node[TLeafView, TSummaryView, TSummary], TMetadata] {
	return func(list model_core.PatchedMessage[[]Node[TLeafView, TSummaryView, TSummary], TMetadata]) (model_core.PatchedMessage[Node[TLeafView, TSummaryView, TSummary], TMetadata], error) {
		// Store the nodes in a List<Node<TLeaf, TSummary>> message.
		createdObject, err := model_core.MarshalAndEncodeDeterministic(
			model_core.NewPatchedMessage[protorecord.PayloadBuilder](
				(&list_pb.ListBuilder[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]{}).
					SetElements(BuildAll(list.Message)),
				list.Patcher,
			),
			referenceFormat,
			encoder,
		)
		if err != nil {
			return model_core.PatchedMessage[Node[TLeafView, TSummaryView, TSummary], TMetadata]{}, util.StatusWrap(err, "Failed to marshal list")
		}

		// Construct a parent node that references the object
		// containing the children.
		return computeParentNode(createdObject, list.Message)
	}
}
