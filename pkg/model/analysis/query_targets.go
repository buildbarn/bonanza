package analysis

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_parser "bonanza.build/pkg/model/parser"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"
)

// pruneQueryTargetDefinition returns a copy of the definition of a
// target that only contains the fields needed by
// model_starlark.GetTargetKind().
func pruneQueryTargetDefinition(definition model_starlark_pb.Target_DefinitionView) (*model_starlark_pb.Target_DefinitionBuilder, error) {
	builder := &model_starlark_pb.Target_DefinitionBuilder{}
	switch definition.WhichKind() {
	case model_starlark_pb.Target_Definition_Alias_case:
		return builder.SetAlias((&model_starlark_pb.AliasBuilder{}).Build()), nil
	case model_starlark_pb.Target_Definition_LabelSetting_case:
		return builder.SetLabelSetting((&model_starlark_pb.LabelSettingBuilder{}).SetFlag(definition.GetLabelSetting().GetFlag()).Build()), nil
	case model_starlark_pb.Target_Definition_PackageGroup_case:
		return builder.SetPackageGroup((&model_starlark_pb.PackageGroupBuilder{}).Build()), nil
	case model_starlark_pb.Target_Definition_PredeclaredOutputFileTarget_case:
		return builder.SetPredeclaredOutputFileTarget((&model_starlark_pb.PredeclaredOutputFileTargetBuilder{}).Build()), nil
	case model_starlark_pb.Target_Definition_RuleTarget_case:
		return builder.SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).SetRuleIdentifier(definition.GetRuleTarget().GetRuleIdentifier()).Build()), nil
	case model_starlark_pb.Target_Definition_SourceFileTarget_case:
		return builder.SetSourceFileTarget((&model_starlark_pb.SourceFileTargetBuilder{}).Build()), nil
	case model_starlark_pb.Target_Definition_TestSuite_case:
		return builder.SetTestSuite((&model_starlark_pb.TestSuiteBuilder{}).Build()), nil
	default:
		return nil, errors.New("unknown target kind")
	}
}

// newQueryTargetTreeBuilder creates a B-tree builder for storing lists
// of QueryTarget messages, as used by the values of QueryResult and
// QueryTargets.
func (c *baseComputer[TReference, TMetadata]) newQueryTargetTreeBuilder(ctx context.Context, analysisEncoders *Encoders[TReference], capturer model_core.CreatedObjectCapturer[TMetadata]) btree.Builder[*model_analysis_pb.QueryTargetBuilder, TMetadata] {
	return btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			c.chunkingParameters,
			/* isParent = */ func(target *model_analysis_pb.QueryTargetBuilder) bool {
				return target.HasParent()
			},
		),
		btree.NewObjectCreatingNodeMerger(
			analysisEncoders.Encoder,
			c.referenceFormat,
			/* parentNodeComputer = */ btree.Capturing(ctx, capturer, func(createdObject model_core.Decodable[model_core.MetadataEntry[TMetadata]], childNodes model_core.Message[[]*model_analysis_pb.QueryTargetBuilder, object.LocalReference]) model_core.PatchedMessage[*model_analysis_pb.QueryTargetBuilder, TMetadata] {
				patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
				return model_core.NewPatchedMessage(
					(&model_analysis_pb.QueryTargetBuilder{}).SetParent(
						(&model_analysis_pb.QueryTarget_ParentBuilder{}).SetReference(patcher.AddDecodableReference(createdObject).Build()).Build(),
					),
					patcher,
				)
			}),
		),
	)
}

// newQueryTargetNodeFromProto converts an existing node of a B-tree of
// QueryTarget messages to a node that can be added to a B-tree that is
// under construction.
func newQueryTargetNodeFromProto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](capturer model_core.ExistingObjectCapturer[TReference, TMetadata], node model_core.Message[model_analysis_pb.QueryTargetView, TReference]) model_core.PatchedMessage[*model_analysis_pb.QueryTargetBuilder, TMetadata] {
	queryTarget := &model_analysis_pb.QueryTargetBuilder{}
	switch node.Message.WhichLevel() {
	case model_analysis_pb.QueryTarget_Leaf_case:
		leaf := model_core.Patch(capturer, model_core.Nested(node, node.Message.GetLeaf()))
		return model_core.NewPatchedMessage(queryTarget.SetLeaf(leaf.Message), leaf.Patcher)
	case model_analysis_pb.QueryTarget_Parent_case:
		parent := model_core.Patch(capturer, model_core.Nested(node, node.Message.GetParent()))
		return model_core.NewPatchedMessage(queryTarget.SetParent(parent.Message), parent.Patcher)
	default:
		// Invalid node. Store it as an empty message.
		return model_core.NewSimplePatchedMessage[TMetadata](queryTarget)
	}
}

type newQueryTargetLeafEnvironment[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	model_core.ExistingObjectCapturer[TReference, TMetadata]
	CompiledBzlFileGlobalValueGetter[TReference]

	TargetValueGetter[TReference]
}

// newQueryTargetLeaf creates a QueryTarget message for a single target,
// containing its definition with the requested amount of detail.
func newQueryTargetLeaf[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	e newQueryTargetLeafEnvironment[TReference, TMetadata],
	targetLabel string,
	definitionDetail model_analysis_pb.QueryTarget_DefinitionDetail,
) (model_core.PatchedMessage[*model_analysis_pb.QueryTargetBuilder, TMetadata], error) {
	if definitionDetail == model_analysis_pb.QueryTarget_NONE {
		// Only the label is needed, meaning there is no need to
		// load the target.
		return model_core.NewSimplePatchedMessage[TMetadata](
			(&model_analysis_pb.QueryTargetBuilder{}).SetLeaf(
				(&model_analysis_pb.QueryTarget_LeafBuilder{}).SetLabel(targetLabel).Build(),
			),
		), nil
	}

	target := e.GetTargetValue((&model_analysis_pb.Target_KeyBuilder{}).
		SetLabel(targetLabel))
	if !target.IsSet() {
		return model_core.PatchedMessage[*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, evaluation.ErrMissingDependency
	}
	if !target.Message.GetDefinition().IsSet() {
		return model_core.PatchedMessage[*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, fmt.Errorf("target %#v does not exist", targetLabel)
	}
	if definitionDetail == model_analysis_pb.QueryTarget_KIND {
		definition, err := pruneQueryTargetDefinition(target.Message.GetDefinition())
		if err != nil {
			return model_core.PatchedMessage[*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, err
		}
		return model_core.NewSimplePatchedMessage[TMetadata](
			(&model_analysis_pb.QueryTargetBuilder{}).SetLeaf(
				(&model_analysis_pb.QueryTarget_LeafBuilder{}).
					SetLabel(targetLabel).
					SetDefinition(definition.Build()).Build(),
			),
		), nil
	}

	// For rule targets, also provide the names of the public
	// attributes of the rule, so that clients can display the
	// values of the attributes.
	var publicAttrNames []string
	if ruleTarget := target.Message.GetDefinition().GetRuleTarget(); ruleTarget.IsSet() {
		identifier := ruleTarget.GetRuleIdentifier()
		ruleIdentifier, err := label.NewCanonicalStarlarkIdentifier(identifier)
		if err != nil {
			return model_core.PatchedMessage[*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, fmt.Errorf("invalid rule identifier %#v: %w", identifier, err)
		}
		ruleDefinition, err := getQueryRuleDefinition(e, ruleIdentifier)
		if err != nil {
			return model_core.PatchedMessage[*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, err
		}
		for namedAttr := range ruleDefinition.Message.GetAttrs().Values() {
			name := namedAttr.GetName()
			if !strings.HasPrefix(name, "_") {
				publicAttrNames = append(publicAttrNames, name)
			}
		}
	}
	definition := model_core.Patch(e, model_core.Nested(target, target.Message.GetDefinition()))
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.QueryTargetBuilder{}).SetLeaf(
			(&model_analysis_pb.QueryTarget_LeafBuilder{}).
				SetLabel(targetLabel).
				SetDefinition(definition.Message).
				SetPublicAttrNames(publicAttrNames).Build(),
		),
		definition.Patcher,
	), nil
}

type buildQueryTargetsEnvironment[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	model_core.CreatedObjectCapturer[TMetadata]
	newQueryTargetLeafEnvironment[TReference, TMetadata]

	QueryTargetsValueGetter[TReference, TMetadata]
}

// buildQueryTargets creates a B-tree of QueryTarget messages that
// contains the labels and definitions of the targets whose labels are
// contained in a list of TargetLabel messages.
//
// Labels stored in the list itself are processed directly, while
// labels stored in child objects are processed by requesting
// QueryTargets. The top-level nodes of the resulting values are
// inserted into the B-tree as is. Though this means that the resulting
// B-tree is not perfectly balanced, it prevents having to load all
// targets into memory.
func (c *baseComputer[TReference, TMetadata]) buildQueryTargets(
	ctx context.Context,
	e buildQueryTargetsEnvironment[TReference, TMetadata],
	analysisEncoders *Encoders[TReference],
	targetLabels model_core.Message[protorecord.Repeated[model_analysis_pb.TargetLabelView], TReference],
	definitionDetail model_analysis_pb.QueryTarget_DefinitionDetail,
) (model_core.PatchedMessage[[]*model_analysis_pb.QueryTargetBuilder, TMetadata], error) {
	switch definitionDetail {
	case model_analysis_pb.QueryTarget_NONE, model_analysis_pb.QueryTarget_KIND, model_analysis_pb.QueryTarget_FULL:
	default:
		return model_core.PatchedMessage[[]*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, errors.New("unknown target definition detail")
	}

	treeBuilder := c.newQueryTargetTreeBuilder(ctx, analysisEncoders, e)
	defer treeBuilder.Discard()
	missingDependencies := false
	for i, targetLabel := range targetLabels.Message.All() {
		switch targetLabel.WhichLevel() {
		case model_analysis_pb.TargetLabel_Leaf_case:
			leaf := targetLabel.GetLeaf()
			queryTarget, err := newQueryTargetLeaf(e, leaf, definitionDetail)
			if err != nil {
				if errors.Is(err, evaluation.ErrMissingDependency) {
					missingDependencies = true
					continue
				}
				return model_core.PatchedMessage[[]*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, fmt.Errorf("target %#v: %w", leaf, err)
			}
			if missingDependencies {
				// No need to construct a B-tree.
				queryTarget.Discard()
				continue
			}
			if err := treeBuilder.PushChild(queryTarget); err != nil {
				return model_core.PatchedMessage[[]*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, err
			}
		case model_analysis_pb.TargetLabel_Parent_case:
			patchedReference := model_core.Patch(e, model_core.Nested(targetLabels, targetLabel.GetParent().GetReference()))
			queryTargets := e.GetQueryTargetsValue(
				model_core.NewPatchedMessage(
					(&model_analysis_pb.QueryTargets_KeyBuilder{}).
						SetTargetLabelsReference(patchedReference.Message).
						SetDefinitionDetail(definitionDetail),
					patchedReference.Patcher,
				),
			)
			if missingDependencies || !queryTargets.IsSet() {
				missingDependencies = true
				continue
			}
			for queryTarget := range queryTargets.Message.GetTargets().Values() {
				if err := treeBuilder.PushChild(
					newQueryTargetNodeFromProto(e, model_core.Nested(queryTargets, queryTarget)),
				); err != nil {
					return model_core.PatchedMessage[[]*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, err
				}
			}
		default:
			return model_core.PatchedMessage[[]*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, fmt.Errorf("invalid level type for target label at index %d", i)
		}
	}
	if missingDependencies {
		return model_core.PatchedMessage[[]*model_analysis_pb.QueryTargetBuilder, TMetadata]{}, evaluation.ErrMissingDependency
	}
	return treeBuilder.FinalizeList()
}

func (c *baseComputer[TReference, TMetadata]) ComputeQueryTargetsValue(ctx context.Context, key model_core.Message[model_analysis_pb.QueryTargets_KeyView, TReference], e QueryTargetsEnvironment[TReference, TMetadata]) (PatchedQueryTargetsValue[TMetadata], error) {
	analysisEncoders, gotAnalysisEncoders := getAnalysisEncoders(e)

	if !gotAnalysisEncoders {
		return PatchedQueryTargetsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	analysisReaders := &analysisEncoders.Readers
	targetLabelsReference := model_core.Nested(key, key.Message.GetTargetLabelsReference())
	targetLabels, err := model_parser.Dereference(ctx, analysisReaders.TargetLabel, targetLabelsReference)
	if err != nil {
		return PatchedQueryTargetsValue[TMetadata]{}, err
	}
	targets, err := c.buildQueryTargets(ctx, e, analysisEncoders, targetLabels, key.Message.GetDefinitionDetail())
	if err != nil {
		return PatchedQueryTargetsValue[TMetadata]{}, err
	}
	value := &model_analysis_pb.QueryTargets_ValueBuilder{}
	for _, target := range targets.Message {
		value.AddTargets(target.Build())
	}
	return model_core.NewPatchedMessage(value, targets.Patcher), nil
}

// QueryTargetsEnvironmentForTesting is used to generate mocks for
// testing ComputeQueryTargetsValue().
type QueryTargetsEnvironmentForTesting QueryTargetsEnvironment[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
