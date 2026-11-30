// prc compiles a .pr file, generating views and builders for the
// messages declared in it. It is the counterpart of protoc, combined
// with protoc-gen-go-view and protoc-gen-go-builder, for files written
// in the .pr schema language (see docs/pr_schema_language.md).
//
// Files imported by the .pr file may be written in either language.
// .proto files are provided in the form of descriptor sets, as produced
// by protoc. .pr files are provided as source files, which are parsed
// as well.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/codegen/builder"
	"bonanza.build/pkg/encoding/protorecord/codegen/view"
	"bonanza.build/pkg/encoding/protorecord/pr"
	"bonanza.build/pkg/encoding/protorecord/schema"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

// stringList is a flag.Value that may be provided multiple times,
// collecting all values.
type stringList []string

func (l *stringList) String() string {
	return strings.Join(*l, ",")
}

func (l *stringList) Set(value string) error {
	*l = append(*l, value)
	return nil
}

type compiler struct {
	frontend *codegen.PrFrontend
	// Sources of .pr files that may be imported, keyed by the
	// pathname used to import them.
	prSources map[string]string
	// Files that have been converted to the intermediate
	// representation, keyed by the pathname used to import them.
	files map[string]*schema.File
	// Go import paths of the packages generated for .pr files, keyed
	// by the pathname used to import them.
	goImportPaths map[string]protogen.GoImportPath
	compiling     map[string]bool
}

// compile parses and converts a .pr file, and all .pr files it
// imports.
func (c *compiler) compile(importPath string) (*schema.File, error) {
	if file, ok := c.files[importPath]; ok {
		return file, nil
	}
	if c.compiling[importPath] {
		return nil, fmt.Errorf("file %s is part of an import cycle", importPath)
	}
	c.compiling[importPath] = true
	source, ok := c.prSources[importPath]
	if !ok {
		return nil, fmt.Errorf("file %s is unknown", importPath)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return nil, err
	}
	syntax, err := pr.Parse(importPath, data)
	if err != nil {
		return nil, err
	}
	for _, imp := range syntax.Imports {
		if _, ok := c.files[imp.Path]; !ok {
			if _, err := c.compile(imp.Path); err != nil {
				return nil, err
			}
		}
	}
	goImportPath, ok := c.goImportPaths[importPath]
	if !ok {
		return nil, fmt.Errorf("Go import path of file %s is unknown", importPath)
	}
	file, err := c.frontend.ConvertFile(syntax, importPath, goImportPath, c.files)
	if err != nil {
		return nil, err
	}
	c.files[importPath] = file
	return file, nil
}

func main() {
	var descriptorSets, prFiles, generatedPackages stringList
	flag.Var(&descriptorSets, "descriptor_set", "Descriptor set containing .proto files that may be imported, including their transitive dependencies. May be provided multiple times.")
	flag.Var(&prFiles, "pr_file", "A .pr file that may be imported, in the form IMPORT_PATH=GO_IMPORT_PATH=SOURCE. The first one is the file that is compiled. May be provided multiple times.")
	flag.Var(&generatedPackages, "package", "Go package for which code is generated in the same package as the messages, as for protoc-gen-go-view. May be provided multiple times.")
	outputDirectory := flag.String("output_directory", ".", "Directory in which generated files are stored")
	flag.Parse()

	// Load the .proto files that may be imported.
	var descriptors []*descriptorpb.FileDescriptorProto
	for _, path := range descriptorSets {
		data, err := os.ReadFile(path)
		if err != nil {
			log.Fatal(err)
		}
		var set descriptorpb.FileDescriptorSet
		if err := proto.Unmarshal(data, &set); err != nil {
			log.Fatalf("Failed to unmarshal descriptor set %s: %s", path, err)
		}
		descriptors = append(descriptors, set.File...)
	}
	protoFiles, options, err := codegen.NewSchemaFilesFromDescriptors(descriptors)
	if err != nil {
		log.Fatal(err)
	}

	c := compiler{
		frontend:      codegen.NewPrFrontend(options),
		prSources:     map[string]string{},
		files:         protoFiles,
		goImportPaths: map[string]protogen.GoImportPath{},
		compiling:     map[string]bool{},
	}
	if len(prFiles) == 0 {
		log.Fatal("No .pr files provided")
	}
	var mainImportPath string
	for i, prFile := range prFiles {
		parts := strings.SplitN(prFile, "=", 3)
		if len(parts) != 3 {
			log.Fatalf("Invalid .pr file %#v", prFile)
		}
		c.prSources[parts[0]] = parts[2]
		c.goImportPaths[parts[0]] = protogen.GoImportPath(parts[1])
		if i == 0 {
			mainImportPath = parts[0]
		}
	}
	file, err := c.compile(mainImportPath)
	if err != nil {
		log.Fatal(err)
	}

	// Generate views and builders. protogen is only used to emit
	// the generated Go source files.
	plugin, err := protogen.Options{}.New(&pluginpb.CodeGeneratorRequest{})
	if err != nil {
		log.Fatal(err)
	}
	packages := codegen.NewPackages(generatedPackages, true, false)
	if err := view.GenerateFile(plugin, file, packages); err != nil {
		log.Fatal(err)
	}
	if err := builder.GenerateFile(plugin, file, packages); err != nil {
		log.Fatal(err)
	}
	response := plugin.Response()
	if response.Error != nil {
		log.Fatal(response.GetError())
	}
	for _, generated := range response.File {
		path := filepath.Join(*outputDirectory, filepath.Base(generated.GetName()))
		if err := os.WriteFile(path, []byte(generated.GetContent()), 0o644); err != nil {
			log.Fatal(err)
		}
	}
}
