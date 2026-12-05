package starlark

import (
	"fmt"
	"maps"
	"slices"
	"sort"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
)

// ExecGroup represents a Starlark execution group object. Rules may
// have zero or more execution groups. Each execution group may have
// zero or more actions associated with it. Execution groups are used to
// select execution platforms that satisfy the right constraints and for
// which the necessary toolchains are available.
//
// Starlark execution group objects are opaque. This type only
// implements the necessary logic for converting it to a Protobuf
// message, so that subsequent parts of the analysis can consume it.
type ExecGroup[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	execCompatibleWith []string
	toolchains         []*ToolchainType[TReference, TMetadata]
}

// NewExecGroup creates a new Starlark execution group object, given the
// the attributes that are normally provided to the exec_group()
// function.
func NewExecGroup[TReference any, TMetadata model_core.ReferenceMetadata](execCompatibleWith []pg_label.ResolvedLabel, toolchains []*ToolchainType[TReference, TMetadata]) *ExecGroup[TReference, TMetadata] {
	execCompatibleWithStrings := make([]string, 0, len(execCompatibleWith))
	for _, label := range execCompatibleWith {
		execCompatibleWithStrings = append(execCompatibleWithStrings, label.String())
	}
	sort.Strings(execCompatibleWithStrings)

	// Bazel permits listing the same toolchain multiple types, and
	// with different properties. Deduplicate and merge them.
	toolchainsMap := map[string]*ToolchainType[TReference, TMetadata]{}
	for _, toolchain := range toolchains {
		key := toolchain.toolchainType.String()
		if existingToolchain, ok := toolchainsMap[key]; ok {
			toolchainsMap[key] = existingToolchain.Merge(toolchain)
		} else {
			toolchainsMap[key] = toolchain
		}
	}
	deduplicatedToolchains := make([]*ToolchainType[TReference, TMetadata], 0, len(toolchainsMap))
	for _, key := range slices.Sorted(maps.Keys(toolchainsMap)) {
		deduplicatedToolchains = append(deduplicatedToolchains, toolchainsMap[key])
	}

	return &ExecGroup[TReference, TMetadata]{
		execCompatibleWith: slices.Compact(execCompatibleWithStrings),
		toolchains:         deduplicatedToolchains,
	}
}

// Repr writes the representation of the value.
func (ExecGroup[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<exec_group>")
	return nil
}

// Type returns the type name of a Starlark execution group object in
// string form.
func (ExecGroup[TReference, TMetadata]) Type() string {
	return "exec_group"
}

// Truth returns whether a Starlark execution group object is "truthy"
// or "falsy". Starlark execution group objects are always "truthy".
func (ExecGroup[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

// Encode builds the stored definition of an execution group.
func (eg *ExecGroup[TReference, TMetadata]) Encode() *model_starlark_pb.ExecGroupBuilder {
	toolchains := make([]protorecord.Built[model_starlark_pb.ToolchainTypeView], 0, len(eg.toolchains))
	for _, toolchain := range eg.toolchains {
		toolchains = append(toolchains, toolchain.Encode().Build())
	}
	return (&model_starlark_pb.ExecGroupBuilder{}).
		SetExecCompatibleWith(protorecord.BuildRepeatedString(eg.execCompatibleWith...)).
		SetToolchains(protorecord.BuildRepeatedMessage(toolchains...))
}

// encodeNamedExecGroups converts a set of named execution groups to
// messages under construction, sorted by name.
func encodeNamedExecGroups[TReference any, TMetadata model_core.ReferenceMetadata](execGroups map[string]*ExecGroup[TReference, TMetadata]) []*model_starlark_pb.NamedExecGroupBuilder {
	encodedExecGroups := make([]*model_starlark_pb.NamedExecGroupBuilder, 0, len(execGroups))
	for _, name := range slices.Sorted(maps.Keys(execGroups)) {
		encodedExecGroups = append(
			encodedExecGroups,
			(&model_starlark_pb.NamedExecGroupBuilder{}).
				SetName(name).
				SetExecGroup(execGroups[name].Encode().Build()),
		)
	}
	return encodedExecGroups
}

// EncodeValue returns the definition of a Starlark execution group in
// the form of a Protobuf message of a generic Starlark value.
func (eg *ExecGroup[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	return newSimpleEncodedValue[TMetadata](
		(&model_starlark_pb.ValueBuilder{}).SetExecGroup(eg.Encode().Build()),
	), nil
}

func decodeExecGroup[TReference any, TMetadata model_core.ReferenceMetadata](execGroup model_starlark_pb.ExecGroupView) (*ExecGroup[TReference, TMetadata], error) {
	execCompatibleWithLabels := execGroup.GetExecCompatibleWith()
	execCompatibleWith := make([]pg_label.ResolvedLabel, 0, execCompatibleWithLabels.Len())
	for labelStr := range execCompatibleWithLabels.Values() {
		label, err := pg_label.NewResolvedLabel(labelStr)
		if err != nil {
			return nil, fmt.Errorf("invalid label %#v: %w", labelStr, err)
		}
		execCompatibleWith = append(execCompatibleWith, label)
	}

	toolchainViews := execGroup.GetToolchains()
	toolchains := make([]*ToolchainType[TReference, TMetadata], 0, toolchainViews.Len())
	for i, toolchain := range toolchainViews.All() {
		toolchainType, err := decodeToolchainType[TReference, TMetadata](toolchain)
		if err != nil {
			return nil, fmt.Errorf("toolchain %d: %w", i, err)
		}
		toolchains = append(toolchains, toolchainType)
	}

	return NewExecGroup(execCompatibleWith, toolchains), nil
}
