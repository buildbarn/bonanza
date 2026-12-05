package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"bonanza.build/pkg/starlark/syntax"
)

type nativeBuildOption struct {
	name   string
	isBool bool
}

// validNativeBuildOptionName matches the names of build settings in
// @bazel_tools//command_line_option that can be set from the command
// line. Settings with names that are not valid flag names (e.g.,
// "Android configuration distinguisher") are only set through
// transitions.
var validNativeBuildOptionName = regexp.MustCompile("^[a-z0-9_]+$")

// loadNativeBuildOptions extracts the names and types of all build
// settings declared in @bazel_tools//command_line_option/BUILD. These
// correspond to Bazel's native command line flags that affect the
// build configuration.
func loadNativeBuildOptions(path string) ([]nativeBuildOption, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := syntax.Parse(path, contents, syntax.Options{})
	if err != nil {
		return nil, err
	}

	var options []nativeBuildOption
	for _, stmt := range f.Stmts {
		exprStmt, ok := stmt.(*syntax.ExprStmt)
		if !ok {
			continue
		}
		call, ok := exprStmt.X.(*syntax.CallExpr)
		if !ok {
			continue
		}
		fn, ok := call.Fn.(*syntax.Ident)
		if !ok || !strings.HasSuffix(fn.Name, "_flag") {
			continue
		}
		for _, arg := range call.Args {
			if arg.Kind != syntax.ArgNamed || arg.Name.Name != "name" {
				continue
			}
			literal, ok := arg.Value.(*syntax.Literal)
			if !ok {
				return nil, fmt.Errorf("%s: name of %s() is not a literal", path, fn.Name)
			}
			name, ok := literal.Value.(string)
			if !ok {
				return nil, fmt.Errorf("%s: name of %s() is not a string", path, fn.Name)
			}
			if validNativeBuildOptionName.MatchString(name) {
				options = append(options, nativeBuildOption{
					name:   name,
					isBool: fn.Name == "bool_flag",
				})
			}
		}
	}
	return options, nil
}
