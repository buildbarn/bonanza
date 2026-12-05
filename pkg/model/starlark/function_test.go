package starlark_test

import (
	"fmt"
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/starlark/compile"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/resolve"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestFunctionStorage(t *testing.T) {
	filename := util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl"))
	otherFilename := util.Must(label.NewCanonicalLabel("@@other+//:other.bzl"))
	source := `
load("@other//:other.bzl", "SUFFIX")

_PREFIX = "hello"

def greet(name, punctuation = "!"):
    return _PREFIX + ", " + name + punctuation + SUFFIX

def make_adder(n):
    def add(x):
        return x + n
    return add

def make_multiplier(n):
    return lambda x: x * n

def constants():
    return ["text", 7, 123456789012345678901234567890, 2.5]

adder = make_adder(3)
`
	// Add functions containing large constants, so that the code
	// of functions spans multiple objects when using a small
	// object size.
	for i := range 3 {
		source += fmt.Sprintf("\ndef padding%d():\n    return %q\n", i, strings.Repeat("x", 1000))
	}

	// Compile and execute the file. Canonicalize the imports, so
	// that the code of functions can be written to storage.
	f, err := syntax.Parse(filename.String(), []byte(source), syntax.Options{})
	require.NoError(t, err)
	bzlFileBuiltins, _ := model_starlark.GetBuiltins[object.LocalReference, model_core.NoopReferenceMetadata]()
	universe := eval.Universe()
	m, err := resolve.File(
		f,
		&resolve.BzlDialect,
		func(name string) bool { _, ok := bzlFileBuiltins[name]; return ok },
		func(name string) bool { _, ok := universe[name]; return ok },
	)
	require.NoError(t, err)
	program := compile.File(f, m)
	require.NoError(t, model_starlark.CanonicalizeImports(program, func(module string) (label.CanonicalLabel, error) {
		require.Equal(t, "@other//:other.bzl", module)
		return otherFilename, nil
	}))
	module := eval.NewInMemoryModule(filename.String(), bzlFileBuiltins, func(t *eval.Thread, imp compile.Import) (eval.Value, error) {
		return eval.String("?"), nil
	})
	require.NoError(t, eval.ExecFile(newTestThread(t), program, module))

	for _, tc := range []struct {
		minimumSizeBytes     int
		spansMultipleObjects bool
	}{
		{minimumSizeBytes: 256 * 1024, spansMultipleObjects: false},
		{minimumSizeBytes: 1024, spansMultipleObjects: true},
	} {
		minimumSizeBytes := tc.minimumSizeBytes
		t.Run(fmt.Sprintf("MinimumSize%d", minimumSizeBytes), func(t *testing.T) {
			// Write the globals of the file to storage. With a
			// small object size, the B-tree containing
			// the code of functions spans multiple objects.
			encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
			store := &inMemoryObjectStore{objects: map[object.LocalReference]*object.Contents{}}
			encodingOptions := &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.NoopReferenceMetadata]{
				CurrentFilename:          &filename,
				Context:                  t.Context(),
				ObjectEncoder:            encoder,
				ObjectCapturer:           store,
				ObjectChunkingParameters: util.Must(chunking.NewParameters(uint32(minimumSizeBytes), uint32(8*minimumSizeBytes), util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
			}
			encodingThread := newTestThread(t)
			encodedProgram, err := compiledProgramView(model_starlark.EncodeCompiledProgram(encodingThread, program, module.Globals(), encodingOptions))
			require.NoError(t, err)
			topLevelProgram := encodedProgram
			globals := topLevelProgram.Decay()

			// Only public globals and private globals that are
			// referenced by functions should be encoded.
			require.Equal(t, []string{"_PREFIX", "adder", "constants", "greet", "make_adder", "make_multiplier", "padding0", "padding1", "padding2"}, getGlobals(t, store, encoder, globals).Message.GetKeys().ToSlice())
			require.Equal(t, tc.spansMultipleObjects, getFunctions(t, store, encoder, globals).Message.At(0).GetParent().IsSet())

			// Load the functions on another thread, resolving
			// globals through the GlobalResolver.
			decodingOptions := &model_starlark.ValueDecodingOptions[object.LocalReference]{
				Readers: &model_starlark.ValueReaders[object.LocalReference]{
					CompiledProgram:          newCompiledProgramReader(store, encoder),
					CompiledProgramFunctions: newViewListReader[model_starlark_pb.CompiledProgram_FunctionNodeView](store, encoder),
					DictView:                 newViewListReader[model_starlark_pb.Dict_EntryNodeView](store, encoder),
					ListView:                 newViewListReader[model_starlark_pb.ValueListView](store, encoder),
				},
				BzlFileBuiltins: bzlFileBuiltins,
			}
			thread := newTestThread(t)
			thread.SetLocal(model_starlark.ValueDecodingOptionsKey, decodingOptions)
			decodedGlobals, err := model_starlark.DecodeGlobals[object.LocalReference, model_core.NoopReferenceMetadata](thread, getGlobals(t, store, encoder, globals), filename)
			require.NoError(t, err)
			thread.SetLocal(model_starlark.CompiledProgramResolverKey, model_starlark.CompiledProgramResolver[object.LocalReference](func(filename label.CanonicalLabel) (model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference], error) {
				return globals, nil
			}))
			var resolvedIdentifiers []string
			thread.SetLocal(model_starlark.GlobalResolverKey, model_starlark.GlobalResolver[object.LocalReference](func(identifier label.CanonicalStarlarkIdentifier) (model_core.Message[model_starlark_pb.ValueView, object.LocalReference], error) {
				resolvedIdentifiers = append(resolvedIdentifiers, identifier.String())
				if identifier.GetCanonicalLabel() == otherFilename {
					return model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView](newStringValue("."))), nil
				}
				return getGlobalValue(t, store, encoder, globals, identifier.GetStarlarkIdentifier().String())
			}))

			call := func(fn eval.Value, args ...eval.Value) eval.Value {
				v, err := eval.Call(thread, fn, eval.Args{Positional: args})
				require.NoError(t, err)
				return v
			}

			// Calling a function should resolve the globals and
			// loaded symbols it references. Default values of
			// parameters should be preserved.
			require.Equal(t, eval.String("hello, world!."), call(decodedGlobals["greet"], eval.String("world")))
			require.Equal(t, eval.String("hello, world?."), call(decodedGlobals["greet"], eval.String("world"), eval.String("?")))
			require.Equal(t, []string{"@@rules+//:defs.bzl%_PREFIX", "@@other+//:other.bzl%SUFFIX"}, resolvedIdentifiers)

			// Nested functions should be callable, both if they
			// were created before the program was written to
			// storage, and if they are created from code that was
			// loaded from storage.
			require.Equal(t, eval.MakeInt(7), call(decodedGlobals["adder"], eval.MakeInt(4)))
			require.Equal(t, eval.MakeInt(11), call(call(decodedGlobals["make_adder"], eval.MakeInt(10)), eval.MakeInt(1)))
			require.Equal(t, eval.MakeInt(12), call(call(decodedGlobals["make_multiplier"], eval.MakeInt(3)), eval.MakeInt(4)))

			// Functions should report the lines at which they
			// are declared, both at the top level and when nested.
			funcodeOf := func(fn eval.Value) *compile.Funcode {
				funcode, err := fn.(eval.Function).Funcode(thread)
				require.NoError(t, err)
				return funcode
			}
			require.Equal(t, syntax.Position{Line: 6, Column: 1}, funcodeOf(decodedGlobals["greet"]).Pos)
			require.Equal(t, syntax.Position{Line: 9, Column: 1}, funcodeOf(decodedGlobals["make_adder"]).Pos)
			require.Equal(t, syntax.Position{Line: 10, Column: 5}, funcodeOf(decodedGlobals["adder"]).Pos)
			require.Equal(t, syntax.Position{Line: 15, Column: 12}, funcodeOf(call(decodedGlobals["make_multiplier"], eval.MakeInt(3))).Pos)

			// Constants of all types should be preserved.
			constants, err := eval.Repr(thread, call(decodedGlobals["constants"]))
			require.NoError(t, err)
			require.Equal(t, `["text", 7, 123456789012345678901234567890, 2.5]`, constants)

			// Functions that are backed by storage should be
			// encoded by returning their original message.
			reencoded, err := encodeValueView(model_starlark.EncodeValue(thread, decodedGlobals["greet"], nil, nil, encodingOptions))
			require.NoError(t, err)
			reencodedTopLevel := reencoded
			originalGreet, err := getGlobalValue(t, store, encoder, globals, "greet")
			require.NoError(t, err)
			originalTopLevel, _ := model_core.SortAndSetReferences(model_core.Patch(store, originalGreet))
			protorecordtest.RequireEqual(t, originalTopLevel.Message, reencodedTopLevel.Message)
			require.Equal(t, originalTopLevel.OutgoingReferences, reencodedTopLevel.OutgoingReferences)

			// All globals should be retrievable by name.
			globalsView := getGlobals(t, store, encoder, globals)
			for key := range getGlobals(t, store, encoder, globals).Message.GetKeys().Values() {
				_, err := model_starlark.GetStructFieldValue(t.Context(), decodingOptions.Readers.ListView, globalsView, key)
				require.NoError(t, err)
			}
			_, err = model_starlark.GetStructFieldValue(t.Context(), decodingOptions.Readers.ListView, globalsView, "nonexistent")
			require.EqualError(t, err, "struct field not found")
		})
	}
}

func TestFunctionStorageLines(t *testing.T) {
	// Declare enough functions for the B-tree to span multiple
	// levels. Names don't sort in the order of declaration.
	const functionCount = 1000
	var source strings.Builder
	expectedLines := map[string]int32{}
	for i := range functionCount {
		name := fmt.Sprintf("f%d", i)
		expectedLines[name] = int32(3*i + 1)
		fmt.Fprintf(&source, "def %s():\n    return %d\n\n", name, i)
	}

	filename := util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl"))
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
	store := &inMemoryObjectStore{objects: map[object.LocalReference]*object.Contents{}}
	encode := func(source string, objectMinimumSizeBytes int) model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference] {
		f, err := syntax.Parse(filename.String(), []byte(source), syntax.Options{})
		require.NoError(t, err)
		m, err := resolve.File(
			f,
			&resolve.BzlDialect,
			func(name string) bool { return false },
			func(name string) bool { return false },
		)
		require.NoError(t, err)
		program := compile.File(f, m)
		module := eval.NewInMemoryModule(filename.String(), nil, nil)
		require.NoError(t, eval.ExecFile(newTestThread(t), program, module))
		encodedProgram, err := compiledProgramView(model_starlark.EncodeCompiledProgram(newTestThread(t), program, module.Globals(), &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.NoopReferenceMetadata]{
			CurrentFilename:          &filename,
			Context:                  t.Context(),
			ObjectEncoder:            encoder,
			ObjectCapturer:           store,
			ObjectChunkingParameters: util.Must(chunking.NewParameters(uint32(objectMinimumSizeBytes), uint32(8*objectMinimumSizeBytes), util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
		}))
		require.NoError(t, err)
		topLevel := encodedProgram
		return topLevel.Decay()
	}
	decode := func(program model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference]) (*eval.Thread, map[string]eval.Value) {
		thread := newTestThread(t)
		thread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{
			Readers: &model_starlark.ValueReaders[object.LocalReference]{
				CompiledProgram:          newCompiledProgramReader(store, encoder),
				CompiledProgramFunctions: newViewListReader[model_starlark_pb.CompiledProgram_FunctionNodeView](store, encoder),
				ListView:                 newViewListReader[model_starlark_pb.ValueListView](store, encoder),
			},
		})
		thread.SetLocal(model_starlark.CompiledProgramResolverKey, model_starlark.CompiledProgramResolver[object.LocalReference](func(label.CanonicalLabel) (model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference], error) {
			return program, nil
		}))
		globals, err := model_starlark.DecodeGlobals[object.LocalReference, model_core.NoopReferenceMetadata](thread, getGlobals(t, store, encoder, program), filename)
		require.NoError(t, err)
		return thread, globals
	}

	check := func(program model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference], offset int32) {
		thread, globals := decode(program)
		require.Len(t, globals, len(expectedLines))
		for name, line := range expectedLines {
			funcode, err := globals[name].(eval.Function).Funcode(thread)
			require.NoError(t, err, name)
			require.Equal(t, line+offset, funcode.Pos.Line, name)
		}
	}

	original := encode(source.String(), 1024)
	require.NotEmpty(t, getFunctions(t, store, encoder, original).Message)
	require.NotNil(t, getFunctions(t, store, encoder, original).Message.At(0).GetParent())
	check(original, 0)

	// Adding lines to the start of the file should only affect the
	// list of lines. The objects holding the code of the functions
	// should remain identical, meaning no new objects get created.
	objectsCount := len(store.objects)
	shifted := encode("\n\n\n"+source.String(), 1024)
	require.Len(t, store.objects, objectsCount)
	check(shifted, 3)

	t.Run("SpilledGlobalsAndFunctions", func(t *testing.T) {
		// The message is too large, meaning the globals and
		// functions should be spilled. Line numbers are always
		// stored inline.
		require.Equal(t, model_core_spill_pb.Spillable_Spilled_case, original.Message.GetGlobals().WhichLocation())
		require.Equal(t, model_core_spill_pb.Spillable_Spilled_case, original.Message.GetFunctions().WhichLocation())

		// All globals should be retrievable by name, even if the
		// values are stored in a B-tree.
		for key := range getGlobals(t, store, encoder, original).Message.GetKeys().Values() {
			_, err := getGlobalValue(t, store, encoder, original, key)
			require.NoError(t, err)
		}
		require.Equal(t, functionCount, getGlobals(t, store, encoder, original).Message.GetKeys().Len())
		require.Equal(t, functionCount, original.Message.GetTopLevelFunctionLines().Len())
	})

	t.Run("InlineGlobalsAndFunctions", func(t *testing.T) {
		// With a sufficiently large object size, everything
		// should fit in a single message.
		inline := encode(source.String(), 512*1024)
		require.Equal(t, model_core_spill_pb.Spillable_Inline_case, inline.Message.GetGlobals().WhichLocation())
		require.Equal(t, model_core_spill_pb.Spillable_Inline_case, inline.Message.GetFunctions().WhichLocation())
		require.Equal(t, functionCount, getFunctions(t, store, encoder, inline).Message.Len())
		require.False(t, getFunctions(t, store, encoder, inline).Message.At(0).GetParent().IsSet())
		require.Equal(t, functionCount, getGlobals(t, store, encoder, inline).Message.GetValues().Len())
		require.False(t, getGlobals(t, store, encoder, inline).Message.GetValues().At(0).GetParent().IsSet())
		check(inline, 0)
	})

	t.Run("MissingLines", func(t *testing.T) {
		// Remove the lines of top-level functions (field 3).
		thread, globals := decode(model_core.Nested(original, util.Must(protorecord.Parse[model_starlark_pb.CompiledProgramView](
			protorecordtest.WithoutFields(t, original.Message.Raw(), 3),
			protorecord.UnknownLinkTableSize,
		))))
		_, err := globals["f0"].(eval.Function).Funcode(thread)
		require.ErrorContains(t, err, "line of function does not exist")
	})
}

func TestFunctionStorageRecursionCheck(t *testing.T) {
	// Both files contain identical functions at identical positions,
	// meaning that the code of these functions is stored in the same
	// objects. This should not cause them to be considered the same
	// function.
	source := `
def call(f, *args):
    return f(*args)

def factorial(n):
    return n * factorial(n - 1) if n else 1
`
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
	store := &inMemoryObjectStore{objects: map[object.LocalReference]*object.Contents{}}
	decodingOptions := &model_starlark.ValueDecodingOptions[object.LocalReference]{
		Readers: &model_starlark.ValueReaders[object.LocalReference]{
			CompiledProgram:          newCompiledProgramReader(store, encoder),
			CompiledProgramFunctions: newViewListReader[model_starlark_pb.CompiledProgram_FunctionNodeView](store, encoder),
			ListView:                 newViewListReader[model_starlark_pb.ValueListView](store, encoder),
		},
	}
	thread := newTestThread(t)
	thread.SetLocal(model_starlark.ValueDecodingOptionsKey, decodingOptions)

	encodedGlobals := map[label.CanonicalLabel]model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference]{}
	decodedGlobals := map[label.CanonicalLabel]map[string]eval.Value{}
	filenameA := util.Must(label.NewCanonicalLabel("@@a+//:defs.bzl"))
	filenameB := util.Must(label.NewCanonicalLabel("@@b+//:defs.bzl"))
	for _, filename := range []label.CanonicalLabel{filenameA, filenameB} {
		f, err := syntax.Parse(filename.String(), []byte(source), syntax.Options{})
		require.NoError(t, err)
		universe := eval.Universe()
		m, err := resolve.File(
			f,
			&resolve.BzlDialect,
			func(name string) bool { return false },
			func(name string) bool { _, ok := universe[name]; return ok },
		)
		require.NoError(t, err)
		program := compile.File(f, m)
		module := eval.NewInMemoryModule(filename.String(), nil, nil)
		require.NoError(t, eval.ExecFile(newTestThread(t), program, module))

		encodedProgram, err := compiledProgramView(model_starlark.EncodeCompiledProgram(newTestThread(t), program, module.Globals(), &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.NoopReferenceMetadata]{
			CurrentFilename:          &filename,
			Context:                  t.Context(),
			ObjectEncoder:            encoder,
			ObjectCapturer:           store,
			ObjectChunkingParameters: util.Must(chunking.NewParameters(1024, 8*1024, util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
		}))
		require.NoError(t, err)
		topLevel := encodedProgram
		encodedGlobals[filename] = topLevel.Decay()
		decodedGlobals[filename], err = model_starlark.DecodeGlobals[object.LocalReference, model_core.NoopReferenceMetadata](thread, getGlobals(t, store, encoder, encodedGlobals[filename]), filename)
		require.NoError(t, err)
	}
	thread.SetLocal(model_starlark.GlobalResolverKey, model_starlark.GlobalResolver[object.LocalReference](func(identifier label.CanonicalStarlarkIdentifier) (model_core.Message[model_starlark_pb.ValueView, object.LocalReference], error) {
		globals := encodedGlobals[identifier.GetCanonicalLabel()]
		return getGlobalValue(t, store, encoder, globals, identifier.GetStarlarkIdentifier().String())
	}))
	thread.SetLocal(model_starlark.CompiledProgramResolverKey, model_starlark.CompiledProgramResolver[object.LocalReference](func(filename label.CanonicalLabel) (model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference], error) {
		return encodedGlobals[filename], nil
	}))
	answer := eval.NewBuiltin("answer", func(*eval.Thread, *eval.Builtin, eval.Args) (eval.Value, error) {
		return eval.MakeInt(42), nil
	})

	t.Run("IdenticalFunctionsInDifferentFiles", func(t *testing.T) {
		v, err := eval.Call(thread, decodedGlobals[filenameA]["call"], eval.Args{
			Positional: []eval.Value{decodedGlobals[filenameB]["call"], answer},
		})
		require.NoError(t, err)
		require.Equal(t, eval.MakeInt(42), v)
	})

	t.Run("SameFunctionPassedAsArgument", func(t *testing.T) {
		_, err := eval.Call(thread, decodedGlobals[filenameA]["call"], eval.Args{
			Positional: []eval.Value{decodedGlobals[filenameA]["call"], answer},
		})
		require.ErrorContains(t, err, "function call called recursively")
	})

	t.Run("RecursionThroughGlobal", func(t *testing.T) {
		// The function obtained through the GlobalResolver is
		// a different object than the one that is called.
		_, err := eval.Call(thread, decodedGlobals[filenameA]["factorial"], eval.Args{
			Positional: []eval.Value{eval.MakeInt(5)},
		})
		require.ErrorContains(t, err, "function factorial called recursively")
	})
}

func TestFunctionNamePaths(t *testing.T) {
	filename := util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl"))
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
	store := &inMemoryObjectStore{objects: map[object.LocalReference]*object.Contents{}}
	encodingOptions := &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.NoopReferenceMetadata]{
		CurrentFilename:          &filename,
		Context:                  t.Context(),
		ObjectEncoder:            encoder,
		ObjectCapturer:           store,
		ObjectChunkingParameters: util.Must(chunking.NewParameters(1024, 8*1024, util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
	}

	// execAndEncode executes the provided source, and encodes the
	// resulting program.
	execAndEncode := func(t *testing.T, source string) (map[string]eval.Value, model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference]) {
		f, err := syntax.Parse(filename.String(), []byte(source), syntax.Options{})
		require.NoError(t, err)
		universe := eval.Universe()
		m, err := resolve.File(
			f,
			&resolve.BzlDialect,
			func(name string) bool { return false },
			func(name string) bool { _, ok := universe[name]; return ok },
		)
		require.NoError(t, err)
		program := compile.File(f, m)
		module := model_starlark.NewBzlModule(filename, nil, nil)
		require.NoError(t, eval.ExecFile(newTestThread(t), program, module))
		encodedProgram, err := compiledProgramView(model_starlark.EncodeCompiledProgram(newTestThread(t), program, module.Globals(), encodingOptions))
		require.NoError(t, err)
		topLevel := encodedProgram
		return module.Globals(), topLevel.Decay()
	}
	namePath := func(t *testing.T, thread *eval.Thread, function eval.Value) protorecord.RepeatedMessage[model_starlark_pb.Function_NameView] {
		encoded, err := functionView(model_starlark.EncodeFunction(thread, function.(eval.Function), nil, encodingOptions))
		require.NoError(t, err)
		return encoded.Message.GetNamePath()
	}
	call := func(t *testing.T, thread *eval.Thread, function eval.Value, args ...eval.Value) eval.Value {
		v, err := eval.Call(thread, function, eval.Args{Positional: args})
		require.NoError(t, err)
		return v
	}

	// Add enough functions, so that the B-tree containing the code
	// of functions consists of multiple levels.
	var source strings.Builder
	source.WriteString(`
def outer(x):
    if x:
        def g():
            return 1
    else:
        def g():
            return 2
    return g

def lambdas():
    return [lambda: 3, lambda: 4]

def deeply_nested():
    return lambda: lambda: 5

FIRST = lambda: "first"
SECOND = lambda: "second"
`)
	for i := range 200 {
		fmt.Fprintf(&source, "def f%d():\n    return %d\n", i, i)
	}
	globals, program := execAndEncode(t, source.String())
	require.NotNil(t, getFunctions(t, store, encoder, program).Message.At(0).GetParent())

	name := func(name string, index int32) *model_starlark_pb.Function_NameBuilder {
		return (&model_starlark_pb.Function_NameBuilder{}).
			SetName(name).
			SetDisambiguationIndex(index)
	}
	requireNamePath := func(t *testing.T, thread *eval.Thread, function eval.Value, expected ...*model_starlark_pb.Function_NameBuilder) {
		actual := namePath(t, thread, function)
		require.Equal(t, len(expected), actual.Len())
		for i := range expected {
			protorecordtest.RequireEqual(t, expected[i], actual.At(i))
		}
	}

	t.Run("InMemory", func(t *testing.T) {
		thread := newTestThread(t)
		requireNamePath(t, thread, globals["outer"], name("outer", 0))
		requireNamePath(t, thread, globals["FIRST"], name("", 0))
		requireNamePath(t, thread, globals["SECOND"], name("", 1))
		requireNamePath(t, thread, call(t, thread, globals["outer"], eval.True), name("outer", 0), name("g", 0))
		requireNamePath(t, thread, call(t, thread, globals["outer"], eval.False), name("outer", 0), name("g", 1))
		requireNamePath(t, thread, call(t, thread, call(t, thread, globals["deeply_nested"])), name("deeply_nested", 0), name("", 0), name("", 0))
	})

	t.Run("Stored", func(t *testing.T) {
		thread := newTestThread(t)
		thread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{
			Readers: &model_starlark.ValueReaders[object.LocalReference]{
				CompiledProgram:          newCompiledProgramReader(store, encoder),
				CompiledProgramFunctions: newViewListReader[model_starlark_pb.CompiledProgram_FunctionNodeView](store, encoder),
				ListView:                 newViewListReader[model_starlark_pb.ValueListView](store, encoder),
			},
		})
		thread.SetLocal(model_starlark.CompiledProgramResolverKey, model_starlark.CompiledProgramResolver[object.LocalReference](func(label.CanonicalLabel) (model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference], error) {
			return program, nil
		}))
		decoded, err := model_starlark.DecodeGlobals[object.LocalReference, model_core.NoopReferenceMetadata](thread, getGlobals(t, store, encoder, program), filename)
		require.NoError(t, err)

		// Functions should resolve to the right code, regardless
		// of where they are stored in the B-tree.
		require.Equal(t, eval.MakeInt(0), call(t, thread, decoded["f0"]))
		require.Equal(t, eval.MakeInt(199), call(t, thread, decoded["f199"]))
		require.Equal(t, eval.String("first"), call(t, thread, decoded["FIRST"]))
		require.Equal(t, eval.String("second"), call(t, thread, decoded["SECOND"]))

		// Functions created from code that was loaded from
		// storage should get correct name paths as well, which
		// should in turn resolve to the right code once decoded.
		roundTrip := func(t *testing.T, function eval.Value) eval.Value {
			encoded, err := functionView(model_starlark.EncodeFunction(thread, function.(eval.Function), nil, encodingOptions))
			require.NoError(t, err)
			topLevel := encoded
			return model_starlark.DecodeFunction[object.LocalReference, model_core.NoopReferenceMetadata](topLevel.Decay())
		}
		for _, test := range []struct {
			argument eval.Value
			expected eval.Value
		}{
			{eval.True, eval.MakeInt(1)},
			{eval.False, eval.MakeInt(2)},
		} {
			g := call(t, thread, decoded["outer"], test.argument)
			require.Equal(t, test.expected, call(t, thread, roundTrip(t, g)))
		}
		lambda := call(t, thread, call(t, thread, decoded["deeply_nested"]))
		requireNamePath(t, thread, lambda, name("deeply_nested", 0), name("", 0), name("", 0))
		require.Equal(t, eval.MakeInt(5), call(t, thread, roundTrip(t, lambda)))
		lambdas := call(t, thread, decoded["lambdas"]).(eval.List)
		for i, expected := range []eval.Value{eval.MakeInt(3), eval.MakeInt(4)} {
			element, err := lambdas.Index(thread, i)
			require.NoError(t, err)
			require.Equal(t, expected, call(t, thread, roundTrip(t, element)))
		}
	})

	t.Run("BodyChangesDoNotAffectFunctionMessage", func(t *testing.T) {
		// Functions refer to their code by name, so values that
		// embed a function should not change if its body does.
		encode := func(t *testing.T, source string) (model_starlark_pb.FunctionView, protorecord.RepeatedMessage[model_starlark_pb.CompiledProgram_FunctionNodeView]) {
			globals, program := execAndEncode(t, source)
			encoded, err := functionView(model_starlark.EncodeFunction(newTestThread(t), globals["f"].(eval.Function), nil, encodingOptions))
			require.NoError(t, err)
			return encoded.Message, getFunctions(t, store, encoder, program).Message
		}
		function1, code1 := encode(t, "def f():\n    return 1\n")
		function2, code2 := encode(t, "def f():\n    return 2\n")
		protorecordtest.RequireEqual(t, function1, function2)
		require.NotEqual(t, code1.At(0).Raw(), code2.At(0).Raw())
	})
}

func TestFunctionStorageRecursiveValues(t *testing.T) {
	// rules_python's enum.bzl creates structs whose methods are
	// lambdas that capture the struct itself. As objects in storage
	// form a tree, the closures of these lambdas need to refer to
	// the struct by name.
	filename := util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl"))
	source := `
def enum(methods = {}, **kwargs):
    self = None

    def get(name, default = None):
        return getattr(self, name, default)

    bound = {"get": lambda *a, **k: get(*a, **k)}
    for name, method in methods.items():
        bound[name] = lambda *a, _method = method, **k: _method(self, *a, **k)
    self = struct(_members = sorted(kwargs.keys()), **dict(kwargs, **bound))
    return self

def _from_string(self, s):
    for member in self._members:
        if getattr(self, member) == s:
            return member
    return None

Color = enum(
    methods = {"from_string": _from_string},
    GREEN = "green",
    RED = "red",
)

# Aliases resolve to the alphabetically first name.
Colour = Color

# Enums only bound to private globals are persisted if they are
# needed to break cycles.
_Shape = enum(CIRCLE = "circle")
SHAPES = struct(shape = _Shape)

# Globals that are captured by closures but are acyclic.
_SUFFIXES = ["!", "?"]

def _make_suffixer():
    suffixes = _SUFFIXES
    return lambda s: [s + suffix for suffix in suffixes]

suffixer = _make_suffixer()

def describe():
    return Color.get("RED") + "/" + Color.from_string("green")
`
	f, err := syntax.Parse(filename.String(), []byte(source), syntax.Options{})
	require.NoError(t, err)
	bzlFileBuiltins, _ := model_starlark.GetBuiltins[object.LocalReference, model_core.NoopReferenceMetadata]()
	universe := eval.Universe()
	m, err := resolve.File(
		f,
		&resolve.BzlDialect,
		func(name string) bool { _, ok := bzlFileBuiltins[name]; return ok },
		func(name string) bool { _, ok := universe[name]; return ok },
	)
	require.NoError(t, err)
	program := compile.File(f, m)
	module := eval.NewInMemoryModule(filename.String(), bzlFileBuiltins, nil)
	require.NoError(t, eval.ExecFile(newTestThread(t), program, module))

	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
	store := &inMemoryObjectStore{objects: map[object.LocalReference]*object.Contents{}}
	encodingOptions := &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.NoopReferenceMetadata]{
		CurrentFilename:          &filename,
		Context:                  t.Context(),
		ObjectEncoder:            encoder,
		ObjectCapturer:           store,
		ObjectChunkingParameters: util.Must(chunking.NewParameters(256*1024, 2*1024*1024, util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
	}

	t.Run("NoFilename", func(t *testing.T) {
		// Without a filename, globals can't be referred to by
		// name. Cycles should be reported, as opposed to
		// causing infinite recursion.
		options := *encodingOptions
		options.CurrentFilename = nil
		_, err := model_starlark.EncodeCompiledProgram(newTestThread(t), program, module.Globals(), &options)
		require.ErrorContains(t, err, "value is defined recursively")
	})

	encodedProgram, err := compiledProgramView(model_starlark.EncodeCompiledProgram(newTestThread(t), program, module.Globals(), encodingOptions))
	require.NoError(t, err)
	globals := encodedProgram.Decay()

	// _Shape is private, but needs to be persisted, as it is
	// referenced by the closures of SHAPES.shape. _SUFFIXES is
	// private and captured, but referenced by name as well.
	require.Equal(t, []string{"Color", "Colour", "SHAPES", "_SUFFIXES", "_Shape", "describe", "enum", "suffixer"}, getGlobals(t, store, encoder, globals).Message.GetKeys().ToSlice())

	decodingOptions := &model_starlark.ValueDecodingOptions[object.LocalReference]{
		Readers: &model_starlark.ValueReaders[object.LocalReference]{
			CompiledProgram:          newCompiledProgramReader(store, encoder),
			CompiledProgramFunctions: newViewListReader[model_starlark_pb.CompiledProgram_FunctionNodeView](store, encoder),
			DictView:                 newViewListReader[model_starlark_pb.Dict_EntryNodeView](store, encoder),
			ListView:                 newViewListReader[model_starlark_pb.ValueListView](store, encoder),
		},
		BzlFileBuiltins: bzlFileBuiltins,
	}
	thread := newTestThread(t)
	thread.SetLocal(model_starlark.ValueDecodingOptionsKey, decodingOptions)
	thread.SetLocal(model_starlark.CompiledProgramResolverKey, model_starlark.CompiledProgramResolver[object.LocalReference](func(label.CanonicalLabel) (model_core.Message[model_starlark_pb.CompiledProgramView, object.LocalReference], error) {
		return globals, nil
	}))
	var resolvedIdentifiers []string
	thread.SetLocal(model_starlark.GlobalResolverKey, model_starlark.GlobalResolver[object.LocalReference](func(identifier label.CanonicalStarlarkIdentifier) (model_core.Message[model_starlark_pb.ValueView, object.LocalReference], error) {
		resolvedIdentifiers = append(resolvedIdentifiers, identifier.String())
		require.Equal(t, filename, identifier.GetCanonicalLabel())
		return getGlobalValue(t, store, encoder, globals, identifier.GetStarlarkIdentifier().String())
	}))
	decodedGlobals, err := model_starlark.DecodeGlobals[object.LocalReference, model_core.NoopReferenceMetadata](thread, getGlobals(t, store, encoder, globals), filename)
	require.NoError(t, err)

	call := func(fn eval.Value, args ...eval.Value) eval.Value {
		v, err := eval.Call(thread, fn, eval.Args{Positional: args})
		require.NoError(t, err)
		return v
	}
	attr := func(v eval.Value, name string) eval.Value {
		a, err := v.(eval.HasAttrs).Attr(thread, name)
		require.NoError(t, err)
		return a
	}

	// Decoding the globals should not have resolved anything, as
	// closures are decoded lazily.
	require.Empty(t, resolvedIdentifiers)

	// Methods of the enums should be callable, resolving the
	// enum that they capture by name.
	require.Equal(t, eval.String("red"), call(attr(decodedGlobals["Colour"], "get"), eval.String("RED")))
	require.Equal(t, eval.String("GREEN"), call(attr(decodedGlobals["Color"], "from_string"), eval.String("green")))
	require.Equal(t, eval.String("circle"), call(attr(attr(decodedGlobals["SHAPES"], "shape"), "get"), eval.String("CIRCLE")))
	require.Equal(t, eval.String("red/GREEN"), call(decodedGlobals["describe"]))
	suffixed, err := eval.Repr(thread, call(decodedGlobals["suffixer"], eval.String("a")))
	require.NoError(t, err)
	require.Equal(t, `["a!", "a?"]`, suffixed)
	require.Equal(t, []string{
		"@@rules+//:defs.bzl%Color",
		"@@rules+//:defs.bzl%_Shape",
		"@@rules+//:defs.bzl%_SUFFIXES",
	}, resolvedIdentifiers)

	// Decoded values should be re-encodable, regardless of
	// whether file globals can be referenced by name.
	for _, name := range []string{"Color", "SHAPES"} {
		_, err := model_starlark.EncodeValue(thread, decodedGlobals[name], nil, nil, encodingOptions)
		require.NoError(t, err, name)
	}
}
