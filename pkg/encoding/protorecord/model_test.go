package protorecord_test

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

// Tests that use messages declared by Bonanza, as opposed to the ones
// in testmessages.proto.

func TestValidation(t *testing.T) {
	record := func(fields map[protorecord.FieldNumber]testField) []byte {
		return appendTestRecord(nil, fields)
	}

	t.Run("Valid", func(t *testing.T) {
		// Field 4 is stored in bit 5 of the presence mask.
		data := record(map[protorecord.FieldNumber]testField{4: {payload: []byte("print")}})
		require.Equal(t, []byte("\x20print"), data)
		v, err := protorecord.Parse[model_starlark_pb.ValueView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.Equal(t, model_starlark_pb.Value_Builtin_case, v.WhichKind())
		require.Equal(t, "print", v.GetBuiltin())
	})

	t.Run("SingularFieldHoldingList", func(t *testing.T) {
		// Singular fields may hold multiple values, as they
		// may have been written by a schema in which the field
		// is repeated. The last value is used.
		data := record(map[protorecord.FieldNumber]testField{
			4: {payload: appendTestList(nil, []byte("len"), []byte("print")), layout: protorecord.FieldLayoutListOfFlaggedElements},
		})
		v, err := protorecord.Parse[model_starlark_pb.ValueView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.Equal(t, "print", v.GetBuiltin())
	})

	t.Run("MultipleOneofMembers", func(t *testing.T) {
		// Value.builtin and Value.label are both members of
		// oneof "kind".
		_, err := protorecord.Parse[model_starlark_pb.ValueView](record(map[protorecord.FieldNumber]testField{
			4:  {payload: []byte("print")},
			12: {payload: []byte("//foo")},
		}), protorecord.UnknownLinkTableSize)
		require.ErrorContains(t, err, "multiple members")
	})

	t.Run("InvalidUTF8", func(t *testing.T) {
		_, err := protorecord.Parse[model_starlark_pb.ValueView](record(map[protorecord.FieldNumber]testField{4: {payload: []byte("\xff")}}), protorecord.UnknownLinkTableSize)
		require.ErrorContains(t, err, "UTF-8")
	})

	t.Run("WrongFieldLayout", func(t *testing.T) {
		// Strings cannot contain links.
		_, err := protorecord.Parse[model_starlark_pb.ValueView](record(map[protorecord.FieldNumber]testField{
			4: {payload: []byte("print"), layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
		}), protorecord.UnknownLinkTableSize)
		require.ErrorIs(t, err, protorecord.ErrLinkFlagMismatch)
	})

	t.Run("Truncated", func(t *testing.T) {
		b := record(map[protorecord.FieldNumber]testField{
			1: {payload: []byte("a")},
			2: {payload: []byte("b")},
		})
		_, err := protorecord.Parse[model_starlark_pb.StructView](b[:1], protorecord.UnknownLinkTableSize)
		require.Error(t, err)
	})
}

// newBenchmarkCompiledProgram creates a compiled .bzl file containing
// a given number of globals with random values.
func newBenchmarkCompiledProgram(globalsCount int) ([]byte, []string) {
	var keys []string
	var values []protorecord.Built[model_starlark_pb.ValueListView]
	for i := 0; i < globalsCount; i++ {
		key := fmt.Sprintf("global_%04d", i)
		keys = append(keys, key)
		values = append(values, (&model_starlark_pb.ValueListBuilder{}).
			SetLeaf((&model_starlark_pb.ValueBuilder{}).SetStr(
				(&model_filesystem_pb.MaybeInlineFileContentsBuilder{}).SetContentsInline([]byte(strings.Repeat("x", i%100))).Build(),
			).Build()).Build())
	}
	globals := (&model_starlark_pb.Struct_FieldsBuilder{}).
		SetKeys(protorecord.BuildRepeatedString(keys...)).
		SetValues(protorecord.BuildRepeatedMessage(values...))
	program := (&model_starlark_pb.CompiledProgramBuilder{}).SetGlobals(
		(&model_core_spill_pb.SpillableBuilder[model_starlark_pb.CompiledProgramView, model_starlark_pb.Struct_FieldsView]{}).
			SetInline(globals.Build()).
			Build(),
	).Build()
	return util.Must(protorecord.Marshal(program)), keys
}

func BenchmarkCompiledProgramGlobalLookup(b *testing.B) {
	data, keys := newBenchmarkCompiledProgram(300)
	b.Logf("compiled program size: %d bytes", len(data))

	lookup := func(b *testing.B, compiledProgram model_starlark_pb.CompiledProgramView, key string) {
		globals := compiledProgram.GetGlobals().GetInline()
		keys := globals.GetKeys()
		index, ok := sort.Find(keys.Len(), func(i int) int { return strings.Compare(key, keys.At(i)) })
		if !ok {
			b.Fatal("global not found")
		}
		_ = globals.GetValues().At(index).GetLeaf().WhichKind()
	}

	b.Run("Parse", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			compiledProgram, err := protorecord.Parse[model_starlark_pb.CompiledProgramView](data, protorecord.UnknownLinkTableSize)
			if err != nil {
				b.Fatal(err)
			}
			lookup(b, compiledProgram, keys[i%len(keys)])
			i++
		}
	})

	b.Run("ValidatedView", func(b *testing.B) {
		compiledProgram, err := protorecord.Parse[model_starlark_pb.CompiledProgramView](data, protorecord.UnknownLinkTableSize)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			lookup(b, compiledProgram, keys[i%len(keys)])
			i++
		}
	})
}
