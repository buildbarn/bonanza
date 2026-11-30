// protoc-gen-go-builder is a protoc plugin that generates builders for
// Protobuf messages. Builders are used to construct messages and
// marshal them. See package
// bonanza.build/pkg/encoding/protorecord/codegen/builder for details.
package main

import (
	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/codegen/builder"
)

func main() {
	codegen.Run(builder.GenerateFile)
}
