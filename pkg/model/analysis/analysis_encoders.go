package analysis

import (
	"context"

	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	"bonanza.build/pkg/model/evaluation"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

func (baseComputer[TReference, TMetadata]) ComputeAnalysisEncodersValue(ctx context.Context, key model_analysis_pb.AnalysisEncoders_KeyView, e AnalysisEncodersEnvironment[TReference, TMetadata]) (PatchedAnalysisEncodersValue[TMetadata], error) {
	buildSpecification := e.GetBuildSpecificationValue(&model_analysis_pb.BuildSpecification_KeyBuilder{})
	if !buildSpecification.IsSet() {
		return PatchedAnalysisEncodersValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	patcher := model_core.NewReferencePatcher[TMetadata]()
	value := &model_analysis_pb.AnalysisEncoders_ValueBuilder{}
	value.SetAnalysisEncoders(model_core.Patch(e, model_core.Nested(buildSpecification, buildSpecification.Message.GetAnalysisEncoders())).Merge(patcher))
	return model_core.NewPatchedMessage(value, patcher), nil
}

// Readers contains ObjectReaders that can be used to follow
// references to objects that are created by analysis functions.
type Readers[TReference any] struct {
	Args                                   model_parser.MessageObjectReader[TReference, list_pb.ListView[model_analysis_pb.TargetActionDefinition_ArgsNodeView]]
	ArgsAdd                                model_parser.MessageObjectReader[TReference, list_pb.ListView[model_analysis_pb.Args_AddNodeView]]
	AspectParameters                       model_parser.MessageObjectReader[TReference, model_starlark_pb.Struct_FieldsView]
	BuildSettingOverride                   model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.BuildSettingOverrideListView]]
	ConfiguredTargetAction                 model_parser.MessageObjectReader[TReference, list_pb.ListView[model_analysis_pb.ConfiguredTarget_Value_ActionNodeView]]
	ConfiguredTargetOutput                 model_parser.MessageObjectReader[TReference, list_pb.ListView[model_analysis_pb.ConfiguredTarget_Value_OutputNodeView]]
	FilesToRunProvider                     model_parser.MessageObjectReader[TReference, model_analysis_pb.FilesToRunProviderView]
	FilesToRunProviderList                 model_parser.MessageObjectReader[TReference, list_pb.ListView[model_analysis_pb.TargetActionDefinition_FilesToRunProviderNodeView]]
	MacroExpansionContextEntry             model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.MacroExpansionContextListView]]
	MacroInstanceEntry                     model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeView]]
	ModuleExtensionRepoMappingValueMapping model_parser.MessageObjectReader[TReference, list_pb.ListView[model_analysis_pb.ModuleExtensionRepoMapping_Value_RepoMappingNodeView]]
	ModuleExtensionReposValueRepo          model_parser.MessageObjectReader[TReference, list_pb.ListView[model_analysis_pb.ModuleExtensionRepos_Value_RepoNodeView]]
	PackageValueTarget                     model_parser.MessageObjectReader[TReference, list_pb.ListView[model_analysis_pb.TargetListView]]
	RegisteredRepoPlatformValue            model_parser.MessageObjectReader[TReference, model_analysis_pb.RegisteredRepoPlatform_ValueView]
	TargetActionDefinition                 model_parser.MessageObjectReader[TReference, model_analysis_pb.TargetActionDefinitionView]
	TargetLabel                            model_parser.MessageObjectReader[TReference, list_pb.ListView[model_analysis_pb.TargetLabelListView]]
	TestSuiteTest                          model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.TestSuite_TestNodeView]]
}

// Encoders contains the encoder that needs to be used to create
// objects that are created by analysis functions, and readers for
// accessing such objects.
type Encoders[TReference any] struct {
	Encoder model_encoding.DeterministicBinaryEncoder
	Readers Readers[TReference]
}

func (c *baseComputer[TReference, TMetadata]) ComputeAnalysisEncodersObject(value model_core.Message[model_analysis_pb.AnalysisEncoders_ValueView, TReference]) (*Encoders[TReference], error) {
	encoder, err := c.binaryEncoderFactory.NewDeterministicBinaryEncoder(
		value.Message.GetAnalysisEncoders(),
		uint32(c.referenceFormat.GetMaximumObjectSizeBytes()),
	)
	if err != nil {
		return nil, err
	}
	encodedObjectParser := model_parser.NewEncodedObjectParser[TReference](encoder)
	return &Encoders[TReference]{
		Encoder: encoder,
		Readers: Readers[TReference]{
			Args: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_analysis_pb.TargetActionDefinition_ArgsNodeView]](),
				),
			),
			ArgsAdd: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_analysis_pb.Args_AddNodeView]](),
				),
			),
			AspectParameters: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, model_starlark_pb.Struct_FieldsView](),
				),
			),
			BuildSettingOverride: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_starlark_pb.BuildSettingOverrideListView]](),
				),
			),
			ConfiguredTargetAction: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_analysis_pb.ConfiguredTarget_Value_ActionNodeView]](),
				),
			),
			ConfiguredTargetOutput: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_analysis_pb.ConfiguredTarget_Value_OutputNodeView]](),
				),
			),
			FilesToRunProvider: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, model_analysis_pb.FilesToRunProviderView](),
				),
			),
			FilesToRunProviderList: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_analysis_pb.TargetActionDefinition_FilesToRunProviderNodeView]](),
				),
			),
			MacroExpansionContextEntry: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_starlark_pb.MacroExpansionContextListView]](),
				),
			),
			MacroInstanceEntry: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeView]](),
				),
			),
			ModuleExtensionRepoMappingValueMapping: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_analysis_pb.ModuleExtensionRepoMapping_Value_RepoMappingNodeView]](),
				),
			),
			ModuleExtensionReposValueRepo: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_analysis_pb.ModuleExtensionRepos_Value_RepoNodeView]](),
				),
			),
			PackageValueTarget: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_analysis_pb.TargetListView]](),
				),
			),
			RegisteredRepoPlatformValue: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, model_analysis_pb.RegisteredRepoPlatform_ValueView](),
				),
			),
			TargetActionDefinition: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, model_analysis_pb.TargetActionDefinitionView](),
				),
			),
			TargetLabel: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_analysis_pb.TargetLabelListView]](),
				),
			),
			TestSuiteTest: model_parser.LookupParsedObjectReader(
				c.parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					encodedObjectParser,
					model_parser.NewProtoObjectParser[TReference, list_pb.ListView[model_starlark_pb.TestSuite_TestNodeView]](),
				),
			),
		},
	}, nil
}

// getAnalysisEncoders returns the encoder that needs to be used to
// create objects that are created by analysis functions, and readers
// for accessing such objects. If they are not available yet, ok is set
// to false.
func getAnalysisEncoders[TReference any](e AnalysisEncodersObjectGetter[TReference]) (*Encoders[TReference], bool) {
	return e.GetAnalysisEncodersObject(&model_analysis_pb.AnalysisEncoders_KeyBuilder{})
}

// getAnalysisReaders returns readers that can be used to follow
// references to objects that are created by analysis functions. If they
// are not available yet, ok is set to false.
func getAnalysisReaders[TReference any](e AnalysisEncodersObjectGetter[TReference]) (*Readers[TReference], bool) {
	encoders, ok := getAnalysisEncoders(e)
	if !ok {
		return nil, false
	}
	return &encoders.Readers, true
}
