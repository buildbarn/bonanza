package command

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_command_pb "bonanza.build/pkg/proto/model/command"
)

// NewPlainStringTemplate creates a StringTemplate message that does not
// contain any directives, meaning that it expands to the provided
// string.
func NewPlainStringTemplate(value string) protorecord.Built[model_command_pb.StringTemplateView] {
	return (&model_command_pb.StringTemplateBuilder{}).SetPrefix(value).Build()
}
