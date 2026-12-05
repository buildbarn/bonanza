package starlark_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/spill"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"

	"github.com/stretchr/testify/require"
)

// toTopLevelView sets the indices of the references contained in a
// message under construction, and returns a view of it, so that tests
// can inspect it. The metadata of the references is discarded.
func toTopLevelView[TView protorecord.ValidatedViewConstructor[TView], TBuilder protorecord.PayloadBuilder, TMetadata model_core.ReferenceMetadata](m model_core.PatchedMessage[TBuilder, TMetadata], err error) (model_core.TopLevelMessage[TView, object.LocalReference], error) {
	if err != nil {
		return model_core.TopLevelMessage[TView, object.LocalReference]{}, err
	}
	topLevel, metadata := model_core.SortAndSetReferences(model_core.NewPatchedMessage(
		protorecord.BuildPayload[TView](m.Message),
		m.Patcher,
	))
	for _, entry := range metadata {
		entry.Discard()
	}
	return topLevel, nil
}

// encodeValueView converts the result of EncodeValue() to a view of a
// Value message, so that tests can inspect it.
func encodeValueView[TMetadata model_core.ReferenceMetadata](value model_starlark.EncodedValue[TMetadata], err error) (model_core.TopLevelMessage[model_starlark_pb.ValueView, object.LocalReference], error) {
	return toTopLevelView[model_starlark_pb.ValueView](value, err)
}

// compiledProgramView converts the result of EncodeCompiledProgram()
// to a view of a CompiledProgram message, so that tests can inspect it.
func compiledProgramView[TMetadata model_core.ReferenceMetadata](m model_core.PatchedMessage[*model_starlark_pb.CompiledProgramBuilder, TMetadata], err error) (model_core.TopLevelMessage[model_starlark_pb.CompiledProgramView, object.LocalReference], error) {
	return toTopLevelView[model_starlark_pb.CompiledProgramView](m, err)
}

// functionView converts the result of EncodeFunction() to a view of a
// Function message, so that tests can inspect it.
func functionView[TMetadata model_core.ReferenceMetadata](m model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata], err error) (model_core.TopLevelMessage[model_starlark_pb.FunctionView, object.LocalReference], error) {
	return toTopLevelView[model_starlark_pb.FunctionView](m, err)
}

// newViewListReader creates a reader for objects containing lists of
// messages, which are returned in the form of views.
func newViewListReader[TView messagetype_pb.TemplateArgument[TView]](store *inMemoryObjectStore, encoder model_encoding.DeterministicBinaryEncoder) model_parser.MessageObjectReader[object.LocalReference, list_pb.ListView[TView]] {
	return model_parser.NewParsedObjectReader(
		store,
		model_parser.NewChainedObjectParser(
			model_parser.NewEncodedObjectParser[object.LocalReference](encoder),
			model_parser.NewProtoObjectParser[object.LocalReference, list_pb.ListView[TView]](),
		),
	)
}

// targetDefinitionView converts the definition of a target obtained
// from a TargetRegistrar to a view.
func targetDefinitionView[TMetadata model_core.ReferenceMetadata](t *testing.T, m model_core.PatchedMessage[*model_starlark_pb.Target_DefinitionBuilder, TMetadata]) model_starlark_pb.Target_DefinitionView {
	definition, err := toTopLevelView[model_starlark_pb.Target_DefinitionView](m, nil)
	require.NoError(t, err)
	return definition.Message
}

// newCompiledProgramReader creates a reader for spill objects of
// compiled programs.
func newCompiledProgramReader(store *inMemoryObjectStore, encoder model_encoding.DeterministicBinaryEncoder) model_parser.MessageObjectReader[object.LocalReference, model_starlark_pb.CompiledProgramView] {
	return model_parser.NewParsedObjectReader(
		store,
		model_parser.NewChainedObjectParser(
			model_parser.NewEncodedObjectParser[object.LocalReference](encoder),
			model_parser.NewProtoObjectParser[object.LocalReference, model_starlark_pb.CompiledProgramView](),
		),
	)
}

// getGlobals returns the globals of a compiled program, loading them
// from the spill object if needed.
func getGlobals(t *testing.T, store *inMemoryObjectStore, encoder model_encoding.DeterministicBinaryEncoder, program model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference]) model_core.Message[model_starlark_pb.Struct_FieldsView, object.LocalReference] {
	globals, err := spill.Get(t.Context(), newCompiledProgramReader(store, encoder), program, model_starlark_pb.CompiledProgramView.GetGlobals)
	require.NoError(t, err)
	return globals
}

// getFunctions returns the root of the B-tree containing the functions
// of a compiled program, loading it from the spill object if needed.
func getFunctions(t *testing.T, store *inMemoryObjectStore, encoder model_encoding.DeterministicBinaryEncoder, program model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference]) model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.CompiledProgram_FunctionNodeView], object.LocalReference] {
	functions, err := spill.GetList(t.Context(), newCompiledProgramReader(store, encoder), program, model_starlark_pb.CompiledProgramView.GetFunctions)
	require.NoError(t, err)
	return functions
}

// getGlobalValue looks up the value of a global in a compiled program
// that is backed by storage.
func getGlobalValue(t *testing.T, store *inMemoryObjectStore, encoder model_encoding.DeterministicBinaryEncoder, program model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference], name string) (model_core.Message[model_starlark_pb.ValueView, object.LocalReference], error) {
	return model_starlark.GetStructFieldValue(
		t.Context(),
		newViewListReader[model_starlark_pb.ValueListView](store, encoder),
		getGlobals(t, store, encoder, program),
		name,
	)
}
