package environment

import (
	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/model/core/btree"
	model_command_pb "bonanza.build/pkg/proto/model/command"
)

// VariableListSummarizer is the summarizer of B-trees of type
// EnvironmentVariableList, whose parent nodes hold the name of the
// first environment variable contained in them.
var VariableListSummarizer = btree.FirstKeySummarizer[model_command_pb.EnvironmentVariableView, model_command_pb.EnvironmentVariableListSummaryView, string]{
	LeafKey:   model_command_pb.EnvironmentVariableView.GetName,
	ParentKey: model_command_pb.EnvironmentVariableListSummaryView.GetFirstName,
	BuildKey: func(firstName string) protorecord.Built[model_command_pb.EnvironmentVariableListSummaryView] {
		return (&model_command_pb.EnvironmentVariableListSummaryBuilder{}).SetFirstName(firstName).Build()
	},
}
