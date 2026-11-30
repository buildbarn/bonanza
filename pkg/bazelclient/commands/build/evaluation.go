package build

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"

	"bonanza.build/pkg/bazelclient/formatted"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_evaluation "bonanza.build/pkg/model/evaluation"
	model_parser "bonanza.build/pkg/model/parser"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	"bonanza.build/pkg/storage/object"
)

// Evaluation contains the results of the successful evaluation of a
// key, as performed by Evaluate().
type Evaluation struct {
	namespace                object.Namespace
	browser                  *browserLinker
	referenceFormat          object.ReferenceFormat
	parsedObjectPoolIngester *model_parser.ParsedObjectPoolIngester[object.LocalReference]
	evaluationEncoder        model_encoding.DeterministicBinaryEncoder
	analysisEncoder          model_encoding.DeterministicBinaryEncoder
	starlarkValueEncoder     model_encoding.DeterministicBinaryEncoder
	requestedKey             model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference]
	marshaledRequestedKey    []byte
	outcomesReference        *model_core.Decodable[object.LocalReference]
}

// GetOutcomesLink returns a reference to the outcomes of the
// evaluation. If the URL of the Bonanza Browser is known, the
// reference links to the page displaying the value of the requested
// key.
func (e *Evaluation) GetOutcomesLink() (formatted.Node, bool) {
	if e.outcomesReference == nil {
		return nil, false
	}
	outcomesReferenceStr := model_core.DecodableLocalReferenceToString(*e.outcomesReference)
	node := formatted.Text(outcomesReferenceStr)
	if evaluationURL, ok := e.browser.getURL(
		"evaluation",
		e.namespace.InstanceName.AsURLSafeComponent(),
		e.namespace.ReferenceFormat.ToProto().String(),
		outcomesReferenceStr,
		base64.RawURLEncoding.EncodeToString(e.marshaledRequestedKey),
	); ok {
		node = formatted.Link(evaluationURL, node)
	}
	return node, true
}

// GetAnalysisEncoder returns the encoder that was used by analysis
// functions to create objects containing data computed by them, such as
// lists of targets.
func (e *Evaluation) GetAnalysisEncoder() model_encoding.DeterministicBinaryEncoder {
	return e.analysisEncoder
}

// GetStarlarkValueEncoder returns the encoder that was used by analysis
// functions to create objects that are part of Starlark values.
func (e *Evaluation) GetStarlarkValueEncoder() model_encoding.DeterministicBinaryEncoder {
	return e.starlarkValueEncoder
}

// GetParsedObjectPoolIngester returns the ingester of the parsed
// object pool that was used to perform the evaluation. It can be used
// to construct readers for objects referenced by the value of the
// requested key.
func (e *Evaluation) GetParsedObjectPoolIngester() *model_parser.ParsedObjectPoolIngester[object.LocalReference] {
	return e.parsedObjectPoolIngester
}

// GetRequestedValue returns the value of the requested key. As values
// are stored without type information, the caller is responsible for
// unmarshaling it into a message of the right type.
func (e *Evaluation) GetRequestedValue(ctx context.Context) (model_core.Message[model_core_pb.OpaqueView, object.LocalReference], error) {
	if e.outcomesReference == nil {
		return model_core.Message[model_core_pb.OpaqueView, object.LocalReference]{}, errors.New("evaluation did not yield any outcomes")
	}
	keyReference, err := model_core.ComputeTopLevelMessageReference(e.requestedKey, e.referenceFormat)
	if err != nil {
		return model_core.Message[model_core_pb.OpaqueView, object.LocalReference]{}, fmt.Errorf("failed to compute reference of requested key: %w", err)
	}

	evaluationsReader := model_parser.LookupParsedObjectReader(
		e.parsedObjectPoolIngester,
		model_parser.NewChainedObjectParser(
			model_parser.NewEncodedObjectParser[object.LocalReference](e.evaluationEncoder),
			model_parser.NewProtoListObjectParser[object.LocalReference, model_evaluation_pb.EvaluationsView](),
		),
	)
	outcomes, err := evaluationsReader.ReadObject(ctx, *e.outcomesReference)
	if err != nil {
		return model_core.Message[model_core_pb.OpaqueView, object.LocalReference]{}, fmt.Errorf("failed to read outcomes: %w", err)
	}
	evaluations, err := btree.Find(
		ctx,
		evaluationsReader,
		outcomes,
		func(entry model_core.Message[model_evaluation_pb.EvaluationsView, object.LocalReference]) (int, model_core_pb.DecodableReferenceView) {
			switch entry.Message.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				return bytes.Compare(keyReference.GetRawReference(), entry.Message.GetLeaf().GetKeyReference()), model_core_pb.DecodableReferenceView{}
			case model_core_btree_pb.Node_Parent_case:
				parent := entry.Message.GetParent()
				return bytes.Compare(keyReference.GetRawReference(), parent.GetSummary().GetFirstKeyReference()), parent.GetReference()
			default:
				return 0, model_core_pb.DecodableReferenceView{}
			}
		},
	)
	if err != nil {
		return model_core.Message[model_core_pb.OpaqueView, object.LocalReference]{}, fmt.Errorf("failed to look up requested key in outcomes: %w", err)
	}
	if !evaluations.IsSet() {
		return model_core.Message[model_core_pb.OpaqueView, object.LocalReference]{}, errors.New("requested key is not present in outcomes")
	}
	leaf := evaluations.Message.GetLeaf()
	if !leaf.IsSet() {
		return model_core.Message[model_core_pb.OpaqueView, object.LocalReference]{}, errors.New("outcomes entry of requested key is not a valid leaf")
	}

	evaluation, err := model_evaluation.GraphletGetEvaluation(
		ctx,
		model_parser.LookupParsedObjectReader(
			e.parsedObjectPoolIngester,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[object.LocalReference](e.evaluationEncoder),
				model_parser.NewProtoObjectParser[object.LocalReference, model_evaluation_pb.EvaluationView](),
			),
		),
		model_core.Nested(evaluations, leaf.GetGraphlet()),
	)
	if err != nil {
		return model_core.Message[model_core_pb.OpaqueView, object.LocalReference]{}, fmt.Errorf("failed to obtain evaluation of requested key: %w", err)
	}
	if !evaluation.Message.GetValue().IsSet() {
		return model_core.Message[model_core_pb.OpaqueView, object.LocalReference]{}, errors.New("evaluation of requested key has no value")
	}
	return model_core.Nested(evaluation, evaluation.Message.GetValue()), nil
}
