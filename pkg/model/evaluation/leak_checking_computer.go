package evaluation

import (
	"context"
	"fmt"
	"log"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	model_core "bonanza.build/pkg/model/core"
	model_format "bonanza.build/pkg/model/format"
	"bonanza.build/pkg/model/render"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"
)

type leakCheckingComputer[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	Computer[TReference, *model_core.LeakCheckingReferenceMetadata[TMetadata]]
	keyRenderer render.Renderer
}

// NewLeakCheckingComputer creates a decorator for Computer that keeps
// track of all ReferenceMetadata objects that a call to Compute*Value()
// creates. When any computation causes ReferenceMetadata objects to
// leak, an error is reported. The registry and reference format are
// used to display the key being computed.
func NewLeakCheckingComputer[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](base Computer[TReference, *model_core.LeakCheckingReferenceMetadata[TMetadata]], registry *reflection.Registry, referenceFormat object.ReferenceFormat) Computer[TReference, TMetadata] {
	return &leakCheckingComputer[TReference, TMetadata]{
		Computer: base,
		keyRenderer: render.Renderer{
			Pretty:          true,
			ReferenceFormat: &referenceFormat,
			Registry:        registry,
		},
	}
}

func (c *leakCheckingComputer[TReference, TMetadata]) ComputeValue(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, TReference], e Environment[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], TMetadata], error) {
	objectManager := model_core.NewLeakCheckingObjectManager(e)
	value, err := c.Computer.ComputeValue(
		ctx,
		key,
		&leakCheckingEnvironment[TReference, TMetadata]{
			ObjectManager: objectManager,
			environment:   e,
		},
	)
	if err != nil {
		if leaks := objectManager.GetCurrentValidMetadataCount(); leaks != 0 {
			c.reportLeaks(objectManager, key, leaks, err)
			return model_core.PatchedMessage[protorecord.Built[protorecord.Message], TMetadata]{}, fmt.Errorf("leaked %d metadata values after failing with error: %v", leaks, err)
		}
		return model_core.PatchedMessage[protorecord.Built[protorecord.Message], TMetadata]{}, err
	}

	// Unwrap ReferenceMetadata objects created by the base implementation.
	mappedValue := model_core.NewPatchedMessage(
		value.Message,
		model_core.MapReferencePatcherMetadata(
			value.Patcher,
			func(entry model_core.MetadataEntry[*model_core.LeakCheckingReferenceMetadata[TMetadata]]) TMetadata {
				return entry.Metadata.Unwrap()
			},
		),
	)
	if leaks := objectManager.GetCurrentValidMetadataCount(); leaks != 0 {
		c.reportLeaks(objectManager, key, leaks, nil)
		mappedValue.Discard()
		return model_core.PatchedMessage[protorecord.Built[protorecord.Message], TMetadata]{}, fmt.Errorf("leaked %d metadata values", leaks)
	}
	return mappedValue, nil
}

// reportLeaks writes the stack traces at which leaked ReferenceMetadata
// objects were created to the log, together with the key that was
// being computed.
func (c *leakCheckingComputer[TReference, TMetadata]) reportLeaks(objectManager *model_core.LeakCheckingObjectManager[TReference, TMetadata], key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, TReference], count int, err error) {
	var formattedKey string
	if decodedKey, decodeErr := model_core.UnmarshalTopLevelAny(c.keyRenderer.Registry, key); decodeErr == nil {
		// The renderer requires local references, so that it
		// can display them.
		degree := key.OutgoingReferences.GetDegree()
		outgoingReferences := make(object.OutgoingReferencesList[object.LocalReference], 0, degree)
		for i := 0; i < degree; i++ {
			outgoingReferences = append(outgoingReferences, key.OutgoingReferences.GetOutgoingReference(i).GetLocalReference())
		}
		formattedKey = render.PlainText(
			render.Layout(
				c.keyRenderer.TopLevelMessage(model_core.NewTopLevelMessage(decodedKey.Message, object.OutgoingReferences[object.LocalReference](outgoingReferences))),
				render.LayoutOptions{
					Width:       100,
					IndentWidth: 2,
				},
			),
			"  ",
		)
	} else {
		formattedKey = fmt.Sprintf("Failed to decode key: %s", decodeErr)
	}
	log.Printf(
		"---- START OF LEAKS ---\nLeaked %d metadata values while computing %s (error: %v):\n%s\n%s---- END OF LEAKS ---",
		count,
		key.Message.GetFormat().GetProto().String(),
		err,
		formattedKey,
		objectManager.FormatLeaks(),
	)
}

// leakCheckingEnvironment is a decorator for Environment that unwraps
// ReferenceMetadata objects provided to Get*Value(). This is needed,
// because the base implementation of Environment takes ownership of any
// ReferenceMetadata objects provided to these methods.
type leakCheckingEnvironment[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	model_core.ObjectManager[TReference, *model_core.LeakCheckingReferenceMetadata[TMetadata]]
	environment Environment[TReference, TMetadata]
}

func (e *leakCheckingEnvironment[TReference, TMetadata]) GetValue(key model_core.PatchedMessage[protorecord.Built[model_core_pb.TopLevelAnyView], *model_core.LeakCheckingReferenceMetadata[TMetadata]], valueUnmarshaler model_format.Unmarshaler[any]) model_core.TopLevelMessage[any, TReference] {
	return e.environment.GetValue(
		model_core.NewPatchedMessage(
			key.Message,
			model_core.MapReferencePatcherMetadata(
				key.Patcher,
				func(entry model_core.MetadataEntry[*model_core.LeakCheckingReferenceMetadata[TMetadata]]) TMetadata {
					return entry.Metadata.Unwrap()
				},
			),
		),
		valueUnmarshaler,
	)
}

func (e *leakCheckingEnvironment[TReference, TMetadata]) GetObject(key model_core.PatchedMessage[protorecord.Built[model_core_pb.TopLevelAnyView], *model_core.LeakCheckingReferenceMetadata[TMetadata]]) (any, bool) {
	return e.environment.GetObject(
		model_core.NewPatchedMessage(
			key.Message,
			model_core.MapReferencePatcherMetadata(
				key.Patcher,
				func(entry model_core.MetadataEntry[*model_core.LeakCheckingReferenceMetadata[TMetadata]]) TMetadata {
					return entry.Metadata.Unwrap()
				},
			),
		),
	)
}

func (e *leakCheckingEnvironment[TReference, TMetadata]) ReportProgress(progress protorecord.PayloadBuilder) {
	e.environment.ReportProgress(progress)
}
