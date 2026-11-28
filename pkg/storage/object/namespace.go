package object

import (
	"bonanza.build/pkg/proto/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Namespace in which an object is stored.
//
// A storage server may partition objects by project or tenant. Each of
// these partitions are called namespaces. It is not possible for
// objects to directly refer to objects in another namespace.
type Namespace struct {
	InstanceName
	ReferenceFormat
}

// NewNamespace creates a Namespace from a Protobuf message that was
// contained in a gRPC request.
func NewNamespace(namespaceMessage *object.Namespace) (Namespace, error) {
	if namespaceMessage == nil {
		return Namespace{}, status.Error(codes.InvalidArgument, "No message provided")
	}
	instanceName, err := NewInstanceName(namespaceMessage.GetInstanceName())
	if err != nil {
		return Namespace{}, util.StatusWrapf(err, "Invalid instance name %#v", namespaceMessage.GetInstanceName())
	}
	referenceFormat, err := NewReferenceFormat(namespaceMessage.GetReferenceFormat())
	if err != nil {
		return Namespace{}, util.StatusWrap(err, "Invalid reference format")
	}
	return Namespace{
		InstanceName:    instanceName,
		ReferenceFormat: referenceFormat,
	}, nil
}

// NewNamespaceFromView is identical to NewNamespace(), except that the
// namespace is provided in the form of a view. This is used by
// messages that are stored in the record layout.
func NewNamespaceFromView(namespaceMessage object.NamespaceView) (Namespace, error) {
	if !namespaceMessage.IsSet() {
		return Namespace{}, status.Error(codes.InvalidArgument, "No message provided")
	}
	instanceName, err := NewInstanceName(namespaceMessage.GetInstanceName())
	if err != nil {
		return Namespace{}, util.StatusWrapf(err, "Invalid instance name %#v", namespaceMessage.GetInstanceName())
	}
	referenceFormat, err := NewReferenceFormat(namespaceMessage.GetReferenceFormat())
	if err != nil {
		return Namespace{}, util.StatusWrap(err, "Invalid reference format")
	}
	return Namespace{
		InstanceName:    instanceName,
		ReferenceFormat: referenceFormat,
	}, nil
}

// ToBuilder converts the namespace to a message under construction, so
// that it can be stored in the record layout.
func (ns Namespace) ToBuilder() *object.NamespaceBuilder {
	return (&object.NamespaceBuilder{}).
		SetInstanceName(ns.InstanceName.value).
		SetReferenceFormat(ns.ReferenceFormat.ToProto())
}

// NewGlobalReference creates a reference that uniquely refers to an
// object across all namespaces.
func (ns Namespace) NewGlobalReference(rawReference []byte) (GlobalReference, error) {
	localReference, err := ns.ReferenceFormat.NewLocalReference(rawReference)
	if err != nil {
		return GlobalReference{}, err
	}
	return GlobalReference{
		InstanceName:   ns.InstanceName,
		LocalReference: localReference,
	}, nil
}

// ToProto converts a Namespace to a Protobuf message, so that it may be
// sent as part of a gRPC request.
func (ns Namespace) ToProto() *object.Namespace {
	return object.Namespace_builder{
		InstanceName:    ns.InstanceName.value,
		ReferenceFormat: ns.ReferenceFormat.ToProto(),
	}.Build()
}
