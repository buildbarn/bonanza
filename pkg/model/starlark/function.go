package starlark

import (
	"errors"
	"fmt"
	"math"
	"math/big"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/spill"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/compile"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/storage/object"
)

// encodableFunction is implemented by functions that are backed by
// storage, which can be encoded by returning their original message.
type encodableFunction[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	encodeFunction(options *ValueEncodingOptions[TReference, TMetadata]) model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata]
}

// EncodeFunction encodes a Starlark function to a Function message, so
// that it can be written to storage. The function is referred to by
// name, as its code is stored in the CompiledProgram of the file that
// declares it. This ensures that the resulting message only changes if
// the name or closure of the function changes. Values of default
// parameters and free variables are stored in the message itself.
//
// The resulting message is provided in the form of a
// protorecord.Built[model_starlark_pb.FunctionView], so that it can be stored in messages under
// construction using builders.
func EncodeFunction[TReference any, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, function eval.Function, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata], error) {
	if encodable, ok := function.(encodableFunction[TReference, TMetadata]); ok {
		return encodable.encodeFunction(options), nil
	}

	for _, v := range path {
		if v == eval.Value(function) {
			return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata]{}, errors.New("value is defined recursively")
		}
	}
	path = append(path, function)

	module, err := function.Module(thread)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata]{}, err
	}
	namePath := function.NamePath()
	if len(namePath) == 0 {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata]{}, errors.New("function has no name path")
	}
	encodedNamePath := make([]protorecord.Built[model_starlark_pb.Function_NameView], 0, len(namePath))
	for _, name := range namePath {
		encodedNamePath = append(
			encodedNamePath,
			(&model_starlark_pb.Function_NameBuilder{}).
				SetName(name.Name).
				SetDisambiguationIndex(int32(name.DisambiguationIndex)).Build(),
		)
	}
	encodedFunction := (&model_starlark_pb.FunctionBuilder{}).
		SetFilename(module.Filename()).
		SetNamePath(protorecord.BuildRepeatedMessage(encodedNamePath...))
	defaults, err := function.Defaults(thread)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata]{}, err
	}
	freeVars, err := function.FreeVars(thread)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata]{}, err
	}

	patcher := model_core.NewReferencePatcher[TMetadata]()
	if len(defaults) > 0 || len(freeVars) > 0 {
		// Closures are decoded lazily. This makes it possible
		// to refer to globals of the file being compiled by
		// name, which breaks cycles in values that are defined
		// recursively.
		options := options.withinClosure()
		defaultParameters := make([]protorecord.Built[model_starlark_pb.Function_Closure_DefaultParameterView], 0, len(defaults))
		for index, defaultValue := range defaults {
			defaultParameter := &model_starlark_pb.Function_Closure_DefaultParameterBuilder{}
			if defaultValue != eval.Mandatory {
				encodedDefaultValue, err := EncodeValue(thread, defaultValue, path, nil, options)
				if err != nil {
					patcher.Discard()
					return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata]{}, fmt.Errorf("default parameter %d: %w", index, err)
				}
				defaultParameter.SetValue(encodedDefaultValue.Merge(patcher))
			}
			defaultParameters = append(defaultParameters, defaultParameter.Build())
		}
		freeVariables := make([]protorecord.Built[model_starlark_pb.ValueView], 0, len(freeVars))
		for index, freeVar := range freeVars {
			encodedFreeVar, err := EncodeValue(thread, freeVar.Value(), path, nil, options)
			if err != nil {
				patcher.Discard()
				return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata]{}, fmt.Errorf("free variable %d: %w", index, err)
			}
			freeVariables = append(freeVariables, encodedFreeVar.Merge(patcher))
		}
		encodedFunction.SetClosure(
			(&model_starlark_pb.Function_ClosureBuilder{}).
				SetDefaultParameters(protorecord.BuildRepeatedMessage(defaultParameters...)).
				SetFreeVariables(protorecord.BuildRepeatedMessage(freeVariables...)).
				Build(),
		)
	}
	return model_core.NewPatchedMessage(encodedFunction.Build(), patcher), nil
}

func encodeFunctionValue[TReference any, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, function eval.Function, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	encodedFunction, err := EncodeFunction(thread, function, path, options)
	if err != nil {
		return EncodedValue[TMetadata]{}, err
	}
	return newEncodedValue((&model_starlark_pb.ValueBuilder{}).SetFunction(encodedFunction.Message), encodedFunction.Patcher), nil
}

// encodeFuncode converts the code of a function to a Funcode message.
// The code of nested functions is stored inside the message.
func encodeFuncode(funcode *compile.Funcode) (*model_starlark_pb.FuncodeBuilder, error) {
	b := (&model_starlark_pb.FuncodeBuilder{}).
		SetColumn(uint32(funcode.Pos.Column)).
		SetCode(funcode.Code).
		SetLineTable(funcode.LineTable).
		SetFloatConstants(protorecord.BuildRepeatedFloat[float64](funcode.FloatConstants...)).
		SetNames(protorecord.BuildRepeatedString(funcode.Names...)).
		SetLocals(protorecord.BuildRepeatedString(funcode.Locals...)).
		SetFreeVariables(protorecord.BuildRepeatedString(funcode.FreeVars...)).
		SetNumParams(uint32(funcode.NumParams)).
		SetNumKeywordOnlyParams(uint32(funcode.NumKeywordOnlyParams)).
		SetHasArgs(funcode.HasArgs).
		SetHasKwargs(funcode.HasKwargs).
		SetMaxStack(uint32(funcode.MaxStack))
	stringConstants := make([][]byte, 0, len(funcode.StringConstants))
	for _, constant := range funcode.StringConstants {
		stringConstants = append(stringConstants, []byte(constant))
	}
	intConstants := make([][]byte, 0, len(funcode.IntConstants))
	for _, constant := range funcode.IntConstants {
		intConstants = append(intConstants, EncodeInt(constant))
	}
	imports := make([]string, 0, len(funcode.Imports))
	for _, imp := range funcode.Imports {
		filename, err := pg_label.NewCanonicalLabel(imp.Module)
		if err != nil {
			return nil, fmt.Errorf("module %#v of loaded symbol %#v is not a canonical label: %w", imp.Module, imp.Name, err)
		}
		identifier, err := pg_label.NewStarlarkIdentifier(imp.Name)
		if err != nil {
			return nil, fmt.Errorf("loaded symbol %#v of module %#v is not a valid identifier: %w", imp.Name, imp.Module, err)
		}
		imports = append(imports, filename.AppendStarlarkIdentifier(identifier).String())
	}
	cells := make([]uint32, 0, len(funcode.Cells))
	for _, cell := range funcode.Cells {
		cells = append(cells, uint32(cell))
	}
	b.SetStringConstants(protorecord.BuildRepeatedBytes(stringConstants...)).
		SetIntConstants(protorecord.BuildRepeatedBytes(intConstants...)).
		SetImports(protorecord.BuildRepeatedString(imports...)).
		SetCells(protorecord.BuildRepeatedInt[uint32](cells...))
	nestedFunctions := make([]protorecord.Built[model_starlark_pb.Funcode_NestedFunctionView], 0, len(funcode.Functions))
	for i, nestedFuncode := range funcode.Functions {
		encodedNestedFuncode, err := encodeFuncode(nestedFuncode)
		if err != nil {
			return nil, err
		}
		nestedFunctions = append(
			nestedFunctions,
			(&model_starlark_pb.Funcode_NestedFunctionBuilder{}).
				SetName(funcode.GetNestedFunctionName(i).Name).
				SetFuncode(encodedNestedFuncode.Build()).
				SetRelativeLine(uint32(nestedFuncode.Pos.Line-funcode.Pos.Line)).Build(),
		)
	}
	b.SetFunctions(protorecord.BuildRepeatedMessage(nestedFunctions...))
	return b, nil
}

func encodeFunctionName(name compile.FunctionName) *model_starlark_pb.Function_NameBuilder {
	return (&model_starlark_pb.Function_NameBuilder{}).
		SetName(name.Name).
		SetDisambiguationIndex(int32(name.DisambiguationIndex))
}

func decodeFunctionName(name model_starlark_pb.Function_NameView) compile.FunctionName {
	return compile.FunctionName{
		Name:                name.GetName(),
		DisambiguationIndex: int(name.GetDisambiguationIndex()),
	}
}

// CompiledProgramResolver is called to obtain the CompiledProgram of a
// .bzl file, which contains the code of the functions declared in it.
// In the context of an evaluation, this is typically implemented by
// requesting the CompiledBzlFile key.
type CompiledProgramResolver[TReference any] = func(filename pg_label.CanonicalLabel) (model_core.Message[model_starlark_pb.CompiledProgramView, TReference], error)

// CompiledProgramResolverKey is the key under which an instance of
// CompiledProgramResolver is stored in the thread local variables of a
// Starlark thread.
const CompiledProgramResolverKey = "compiled_program_resolver"

// topLevelFuncodeCacheKey is the key of a thread local variable that
// holds the code of top-level functions that have been decoded.
type topLevelFuncodeCacheKey struct{}

type topLevelFuncodeCacheEntryKey struct {
	filename pg_label.CanonicalLabel
	name     compile.FunctionName
}

// getTopLevelFuncode returns the code of a function that is declared at
// the top level of a file, including the code of functions nested
// inside it.
func getTopLevelFuncode[TReference object.BasicReference](thread *eval.Thread, filename pg_label.CanonicalLabel, name compile.FunctionName) (*compile.Funcode, error) {
	cache, _ := thread.Local(topLevelFuncodeCacheKey{}).(map[topLevelFuncodeCacheEntryKey]*compile.Funcode)
	if cache == nil {
		cache = map[topLevelFuncodeCacheEntryKey]*compile.Funcode{}
		thread.SetLocal(topLevelFuncodeCacheKey{}, cache)
	}
	cacheKey := topLevelFuncodeCacheEntryKey{filename: filename, name: name}
	if funcode, ok := cache[cacheKey]; ok {
		return funcode, nil
	}

	options, err := getValueDecodingOptions[TReference](thread)
	if err != nil {
		return nil, err
	}
	resolver, ok := thread.Local(CompiledProgramResolverKey).(CompiledProgramResolver[TReference])
	if !ok {
		return nil, errors.New("code of functions cannot be resolved from within this context")
	}
	compiledProgram, err := resolver(filename)
	if err != nil {
		return nil, err
	}

	functions, err := spill.GetList(thread.Context(), options.Readers.CompiledProgram, compiledProgram, model_starlark_pb.CompiledProgramView.GetFunctions)
	if err != nil {
		return nil, err
	}
	index := uint64(0)
	entry, err := btree.FindWithPredecessors(
		thread.Context(),
		options.Readers.CompiledProgramFunctions,
		functions,
		compiledFunctionSummarizer{},
		func(entry model_starlark_pb.CompiledProgram_FunctionEntryView) int {
			return name.Compare(decodeFunctionName(entry.GetName()))
		},
		func(summary compiledFunctionSummary) int {
			return name.Compare(decodeFunctionName(protorecord.ToView(summary.firstName)))
		},
		func(summary compiledFunctionSummary) {
			index += uint64(summary.count)
		},
	)
	if err != nil {
		return nil, err
	}
	code := entry.Message.GetCode()
	if !code.IsSet() {
		return nil, fmt.Errorf("code of function does not exist in file %#v", filename.String())
	}
	lines := compiledProgram.Message.GetTopLevelFunctionLines()
	if index >= uint64(lines.Len()) {
		return nil, fmt.Errorf("line of function does not exist in file %#v", filename.String())
	}
	funcode, err := DecodeFuncode(code, name.Name, int32(lines.At(int(index))))
	if err != nil {
		return nil, err
	}
	cache[cacheKey] = funcode
	return funcode, nil
}

// DecodeFuncode converts a Funcode message to a compile.Funcode. As the
// message does not contain the name of the function and the line at
// which it is declared, these need to be provided by the caller. The
// name is empty for lambdas.
func DecodeFuncode(m model_starlark_pb.FuncodeView, name string, line int32) (*compile.Funcode, error) {
	if name == "" {
		name = compile.LambdaName
	}
	stringConstants := m.GetStringConstants()
	intConstants := m.GetIntConstants()
	imports := m.GetImports()
	functions := m.GetFunctions()
	cells := m.GetCells()
	locals := m.GetLocals()
	funcode := &compile.Funcode{
		Name:                 name,
		Pos:                  syntax.Position{Line: line, Column: int32(m.GetColumn())},
		Code:                 m.GetCode(),
		LineTable:            m.GetLineTable(),
		StringConstants:      make([]string, 0, stringConstants.Len()),
		IntConstants:         make([]*big.Int, 0, intConstants.Len()),
		FloatConstants:       m.GetFloatConstants().ToSlice(),
		Names:                m.GetNames().ToSlice(),
		Imports:              make([]compile.Import, 0, imports.Len()),
		Functions:            make([]*compile.Funcode, 0, functions.Len()),
		Locals:               locals.ToSlice(),
		Cells:                make([]int, 0, cells.Len()),
		FreeVars:             m.GetFreeVariables().ToSlice(),
		NumParams:            int(m.GetNumParams()),
		NumKeywordOnlyParams: int(m.GetNumKeywordOnlyParams()),
		HasArgs:              m.GetHasArgs(),
		HasKwargs:            m.GetHasKwargs(),
		MaxStack:             int(m.GetMaxStack()),
	}
	for constant := range stringConstants.Values() {
		funcode.StringConstants = append(funcode.StringConstants, string(constant))
	}
	for constant := range intConstants.Values() {
		funcode.IntConstants = append(funcode.IntConstants, DecodeInt(constant))
	}
	for imp := range imports.Values() {
		identifier, err := pg_label.NewCanonicalStarlarkIdentifier(imp)
		if err != nil {
			return nil, fmt.Errorf("invalid import %#v: %w", imp, err)
		}
		funcode.Imports = append(funcode.Imports, compile.Import{
			Module: identifier.GetCanonicalLabel().String(),
			Name:   identifier.GetStarlarkIdentifier().String(),
		})
	}
	for cell := range cells.Values() {
		if cell >= uint32(locals.Len()) {
			return nil, fmt.Errorf("cell %d refers to a local variable that does not exist", cell)
		}
		funcode.Cells = append(funcode.Cells, int(cell))
	}
	if m.GetNumParams() > uint32(locals.Len()) || m.GetMaxStack() > math.MaxInt32 {
		return nil, errors.New("function has invalid properties")
	}
	for i, nestedFunction := range functions.All() {
		nestedFunctionFuncode := nestedFunction.GetFuncode()
		if !nestedFunctionFuncode.IsSet() {
			return nil, fmt.Errorf("nested function %d has no code", i)
		}
		nestedFuncode, err := DecodeFuncode(nestedFunction.GetFuncode(), nestedFunction.GetName(), line+int32(nestedFunction.GetRelativeLine()))
		if err != nil {
			return nil, fmt.Errorf("nested function %d: %w", i, err)
		}
		funcode.Functions = append(funcode.Functions, nestedFuncode)
	}
	return funcode, nil
}

// storedFunction is a Starlark function that is backed by storage. Its
// code, and the values of its default parameters and free variables
// are loaded when the function is called.
type storedFunction[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	message model_core.Message[model_starlark_pb.FunctionView, TReference]

	funcode  *compile.Funcode
	defaults []eval.Value
	freeVars []*eval.Cell
}

var _ eval.Function = (*storedFunction[object.LocalReference, model_core.NoopReferenceMetadata])(nil)

// DecodeFunction decodes a Function message to a Starlark function.
// The function's code is only loaded from storage when it is called.
func DecodeFunction[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](message model_core.Message[model_starlark_pb.FunctionView, TReference]) eval.Function {
	return &storedFunction[TReference, TMetadata]{
		message: message,
	}
}

func (*storedFunction[TReference, TMetadata]) Type() string { return "function" }

func (*storedFunction[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) { return true, nil }

// GetFunctionDisplayName returns the name of a function that should be
// displayed to users.
func GetFunctionDisplayName(function model_starlark_pb.FunctionView) string {
	if namePath := function.GetNamePath(); !namePath.IsEmpty() {
		if name := namePath.At(namePath.Len() - 1).GetName(); name != "" {
			return name
		}
	}
	return compile.LambdaName
}

func (f *storedFunction[TReference, TMetadata]) Name() string {
	return GetFunctionDisplayName(f.message.Message)
}

// NamePath returns the path of the function within its file.
func (f *storedFunction[TReference, TMetadata]) NamePath() []compile.FunctionName {
	encodedNamePath := f.message.Message.GetNamePath()
	namePath := make([]compile.FunctionName, 0, encodedNamePath.Len())
	for name := range encodedNamePath.Values() {
		namePath = append(namePath, compile.FunctionName{
			Name:                name.GetName(),
			DisambiguationIndex: int(name.GetDisambiguationIndex()),
		})
	}
	return namePath
}

func (f *storedFunction[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<function " + f.Name() + ">")
	return nil
}

func (f *storedFunction[TReference, TMetadata]) CallInternal(thread *eval.Thread, args eval.Args) (eval.Value, error) {
	return eval.Call(thread, f, args)
}

func (f *storedFunction[TReference, TMetadata]) Funcode(thread *eval.Thread) (*compile.Funcode, error) {
	if f.funcode == nil {
		namePath := f.NamePath()
		if len(namePath) == 0 {
			return nil, errors.New("function has no name path")
		}
		filename, err := pg_label.NewCanonicalLabel(f.message.Message.GetFilename())
		if err != nil {
			return nil, fmt.Errorf("invalid filename %#v: %w", f.message.Message.GetFilename(), err)
		}
		funcode, err := getTopLevelFuncode[TReference](thread, filename, namePath[0])
		if err != nil {
			return nil, fmt.Errorf("function %#v: %w", f.Name(), err)
		}
		for _, name := range namePath[1:] {
			if funcode = funcode.FindNestedFunction(name); funcode == nil {
				return nil, fmt.Errorf("function %#v does not exist in file %#v", f.Name(), filename.String())
			}
		}
		f.funcode = funcode
	}
	return f.funcode, nil
}

func (f *storedFunction[TReference, TMetadata]) Module(*eval.Thread) (eval.Module, error) {
	filename, err := pg_label.NewCanonicalLabel(f.message.Message.GetFilename())
	if err != nil {
		return nil, fmt.Errorf("invalid filename %#v: %w", f.message.Message.GetFilename(), err)
	}
	return storedModule[TReference, TMetadata]{filename: filename}, nil
}

func (f *storedFunction[TReference, TMetadata]) Defaults(thread *eval.Thread) ([]eval.Value, error) {
	if f.defaults == nil {
		encodedDefaults := f.message.Message.GetClosure().GetDefaultParameters()
		defaults := make([]eval.Value, 0, encodedDefaults.Len())
		for index, defaultParameter := range encodedDefaults.All() {
			if defaultValue := defaultParameter.GetValue(); !defaultValue.IsSet() {
				defaults = append(defaults, eval.Mandatory)
			} else {
				value, err := DecodeValue[TReference, TMetadata](thread, model_core.Nested(f.message, defaultValue), nil)
				if err != nil {
					return nil, fmt.Errorf("default parameter %d: %w", index, err)
				}
				defaults = append(defaults, value)
			}
		}
		f.defaults = defaults
	}
	return f.defaults, nil
}

func (f *storedFunction[TReference, TMetadata]) FreeVars(thread *eval.Thread) ([]*eval.Cell, error) {
	if f.freeVars == nil {
		encodedFreeVars := f.message.Message.GetClosure().GetFreeVariables()
		freeVars := make([]*eval.Cell, 0, encodedFreeVars.Len())
		for index, freeVar := range encodedFreeVars.All() {
			value, err := DecodeValue[TReference, TMetadata](thread, model_core.Nested(f.message, freeVar), nil)
			if err != nil {
				return nil, fmt.Errorf("free variable %d: %w", index, err)
			}
			freeVars = append(freeVars, eval.NewCell(value))
		}
		f.freeVars = freeVars
	}
	return f.freeVars, nil
}

func (f *storedFunction[TReference, TMetadata]) encodeFunction(options *ValueEncodingOptions[TReference, TMetadata]) model_core.PatchedMessage[protorecord.Built[model_starlark_pb.FunctionView], TMetadata] {
	patcher := model_core.NewReferencePatcher[TMetadata]()
	return model_core.NewPatchedMessage(
		model_core.EmbedView(patcher, f.message, model_core.NewExistingObjectMetadataCreator(f.message.OutgoingReferences, options.ObjectCapturer)),
		patcher,
	)
}

// GlobalResolver is called to obtain the value of a global variable
// that is declared in a .bzl file. In the context of an evaluation,
// this is typically implemented by requesting the CompiledBzlFileGlobal
// key.
type GlobalResolver[TReference any] = func(identifier pg_label.CanonicalStarlarkIdentifier) (model_core.Message[model_starlark_pb.ValueView, TReference], error)

// GlobalResolverKey is the key under which an instance of
// GlobalResolver is stored in the thread local variables of a Starlark
// thread.
const GlobalResolverKey = "global_resolver"

// globalCacheKey is the key of a thread local variable that holds the
// values of globals that have been obtained through GlobalResolver.
// The values are only cached for the lifetime of the thread, as values
// that are obtained through GlobalResolver may not be shared between
// evaluations.
type globalCacheKey struct{}

// ResolveGlobal returns the value of a global variable that is declared
// in a .bzl file, by calling into the GlobalResolver that is stored in
// the thread. Values are cached on the thread.
func ResolveGlobal[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, identifier pg_label.CanonicalStarlarkIdentifier) (eval.Value, error) {
	cache, _ := thread.Local(globalCacheKey{}).(map[pg_label.CanonicalStarlarkIdentifier]eval.Value)
	if cache == nil {
		cache = map[pg_label.CanonicalStarlarkIdentifier]eval.Value{}
		thread.SetLocal(globalCacheKey{}, cache)
	}
	if value, ok := cache[identifier]; ok {
		return value, nil
	}

	globalResolver, ok := thread.Local(GlobalResolverKey).(GlobalResolver[TReference])
	if !ok {
		return nil, fmt.Errorf("global %#v cannot be resolved from within this context", identifier.String())
	}
	encodedValue, err := globalResolver(identifier)
	if err != nil {
		return nil, err
	}
	value, err := DecodeValue[TReference, TMetadata](thread, encodedValue, &identifier)
	if err != nil {
		return nil, fmt.Errorf("global %#v: %w", identifier.String(), err)
	}
	cache[identifier] = value
	return value, nil
}

// storedModule is the module of a function that is backed by storage.
// Globals and loaded symbols are resolved through the GlobalResolver,
// while predeclared names are obtained from the builtins of .bzl files.
type storedModule[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	filename pg_label.CanonicalLabel
}

func (m storedModule[TReference, TMetadata]) Filename() string {
	return m.filename.String()
}

func (m storedModule[TReference, TMetadata]) Global(thread *eval.Thread, name string) (eval.Value, error) {
	identifier, err := pg_label.NewStarlarkIdentifier(name)
	if err != nil {
		return nil, err
	}
	return ResolveGlobal[TReference, TMetadata](thread, m.filename.AppendStarlarkIdentifier(identifier))
}

func (storedModule[TReference, TMetadata]) Import(thread *eval.Thread, imp compile.Import) (eval.Value, error) {
	filename, err := pg_label.NewCanonicalLabel(imp.Module)
	if err != nil {
		return nil, fmt.Errorf("invalid module %#v: %w", imp.Module, err)
	}
	identifier, err := pg_label.NewStarlarkIdentifier(imp.Name)
	if err != nil {
		return nil, err
	}
	return ResolveGlobal[TReference, TMetadata](thread, filename.AppendStarlarkIdentifier(identifier))
}

func (storedModule[TReference, TMetadata]) Predeclared(thread *eval.Thread, name string) (eval.Value, error) {
	options, err := getValueDecodingOptions[TReference](thread)
	if err != nil {
		return nil, err
	}
	if options.PredeclaredResolver != nil {
		return options.PredeclaredResolver(thread, name)
	}
	if value, ok := options.BzlFileBuiltins[name]; ok {
		return value, nil
	}
	return nil, fmt.Errorf("predeclared name %s is not available", name)
}

// CanonicalizeImports rewrites the modules of all symbols that are
// loaded by a program to canonical labels. This needs to be called
// before a program is executed, so that the code of functions declared
// by the program can be written to storage.
func CanonicalizeImports(program *compile.Program, resolve func(module string) (pg_label.CanonicalLabel, error)) error {
	resolved := map[string]string{}
	var walk func(funcode *compile.Funcode) error
	walk = func(funcode *compile.Funcode) error {
		for i, imp := range funcode.Imports {
			canonicalModule, ok := resolved[imp.Module]
			if !ok {
				label, err := resolve(imp.Module)
				if err != nil {
					return fmt.Errorf("module %#v: %w", imp.Module, err)
				}
				canonicalModule = label.String()
				resolved[imp.Module] = canonicalModule
			}
			funcode.Imports[i].Module = canonicalModule
		}
		for _, nestedFuncode := range funcode.Functions {
			if err := walk(nestedFuncode); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(program.Toplevel)
}
