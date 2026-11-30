// Package pr implements a Gazelle extension for .pr files, the schema
// language described in docs/pr_schema_language.md. For every directory
// containing a .pr file, it generates a pr_library and a go_pr_library,
// which are declared in //tools/pr:defs.bzl.
package pr

import (
	"flag"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	pr_parser "bonanza.build/pkg/encoding/protorecord/pr"

	"github.com/bazelbuild/bazel-gazelle/config"
	"github.com/bazelbuild/bazel-gazelle/label"
	"github.com/bazelbuild/bazel-gazelle/language"
	golang "github.com/bazelbuild/bazel-gazelle/language/go"
	"github.com/bazelbuild/bazel-gazelle/language/proto"
	"github.com/bazelbuild/bazel-gazelle/repo"
	"github.com/bazelbuild/bazel-gazelle/resolve"
	"github.com/bazelbuild/bazel-gazelle/rule"
)

const (
	languageName = "pr"

	prLibraryKind   = "pr_library"
	goPrLibraryKind = "go_pr_library"
)

type prLanguage struct{}

// NewLanguage creates a Gazelle extension for .pr files.
func NewLanguage() language.Language {
	return prLanguage{}
}

func (prLanguage) Name() string {
	return languageName
}

func (prLanguage) RegisterFlags(fs *flag.FlagSet, cmd string, c *config.Config) {}

func (prLanguage) CheckFlags(fs *flag.FlagSet, c *config.Config) error {
	return nil
}

func (prLanguage) KnownDirectives() []string {
	return nil
}

func (prLanguage) Configure(c *config.Config, rel string, f *rule.File) {}

func (prLanguage) Kinds() map[string]rule.KindInfo {
	return map[string]rule.KindInfo{
		prLibraryKind: {
			NonEmptyAttrs:  map[string]bool{"src": true},
			MergeableAttrs: map[string]bool{"src": true, "import_prefix": true, "importpath": true},
			ResolveAttrs:   map[string]bool{"deps": true},
		},
		goPrLibraryKind: {
			NonEmptyAttrs:  map[string]bool{"pr": true},
			MergeableAttrs: map[string]bool{"pr": true, "importpath": true},
			ResolveAttrs:   map[string]bool{"deps": true},
		},
	}
}

func (prLanguage) Loads() []rule.LoadInfo {
	return []rule.LoadInfo{{
		Name:    "//tools/pr:defs.bzl",
		Symbols: []string{goPrLibraryKind, prLibraryKind},
	}}
}

func (prLanguage) Fix(c *config.Config, f *rule.File) {}

// importPath returns the pathname used to import a .pr file contained in
// a directory, which is prefixed with the import prefix that is also
// used for .proto files.
func importPath(c *config.Config, rel, filename string) string {
	return path.Join(proto.GetProtoConfig(c).ImportPrefix, rel, filename)
}

func (prLanguage) GenerateRules(args language.GenerateArgs) language.GenerateResult {
	var filenames []string
	for _, filename := range args.RegularFiles {
		if strings.HasSuffix(filename, ".pr") {
			filenames = append(filenames, filename)
		}
	}
	var result language.GenerateResult
	switch len(filenames) {
	case 0:
		// Remove rules for .pr files that no longer exist.
		result.Empty = []*rule.Rule{
			rule.NewRule(prLibraryKind, path.Base(args.Rel)+"_pr"),
			rule.NewRule(goPrLibraryKind, path.Base(args.Rel)),
		}
		return result
	case 1:
	default:
		log.Printf("%s: directory contains multiple .pr files, while at most one is permitted", args.Dir)
		return result
	}

	filename := filenames[0]
	data, err := os.ReadFile(filepath.Join(args.Dir, filename))
	if err != nil {
		log.Print(err)
		return result
	}
	file, err := pr_parser.Parse(filepath.Join(args.Rel, filename), data)
	if err != nil {
		log.Print(err)
		return result
	}
	var imports []string
	for _, imp := range file.Imports {
		imports = append(imports, imp.Path)
	}

	name := path.Base(args.Rel)
	if args.Rel == "" {
		name = strings.TrimSuffix(filename, ".pr")
	}
	goImportPath := golang.InferImportPath(args.Config, args.Rel)

	prLibrary := rule.NewRule(prLibraryKind, name+"_pr")
	prLibrary.SetAttr("src", filename)
	if prefix := proto.GetProtoConfig(args.Config).ImportPrefix; prefix != "" {
		prLibrary.SetAttr("import_prefix", prefix)
	}
	prLibrary.SetAttr("importpath", goImportPath)
	prLibrary.SetAttr("visibility", []string{"//visibility:public"})

	goPrLibrary := rule.NewRule(goPrLibraryKind, name)
	goPrLibrary.SetAttr("pr", ":"+name+"_pr")
	goPrLibrary.SetAttr("importpath", goImportPath)
	goPrLibrary.SetAttr("visibility", []string{"//visibility:public"})

	result.Gen = []*rule.Rule{prLibrary, goPrLibrary}
	result.Imports = []interface{}{imports, imports}
	return result
}

func (prLanguage) Imports(c *config.Config, r *rule.Rule, f *rule.File) []resolve.ImportSpec {
	switch r.Kind() {
	case prLibraryKind:
		return []resolve.ImportSpec{{
			Lang: languageName,
			Imp:  importPath(c, f.Pkg, r.AttrString("src")),
		}}
	case goPrLibraryKind:
		return []resolve.ImportSpec{{
			Lang: "go",
			Imp:  r.AttrString("importpath"),
		}}
	default:
		return nil
	}
}

func (prLanguage) Embeds(r *rule.Rule, from label.Label) []label.Label {
	return nil
}

// resolveFirst returns the first rule that provides an import, other
// than the rule from which the import is performed.
func resolveFirst(c *config.Config, ix *resolve.RuleIndex, imp resolve.ImportSpec, lang string, from label.Label) (label.Label, bool) {
	if l, ok := resolve.FindRuleWithOverride(c, imp, lang); ok {
		return l, true
	}
	for _, result := range ix.FindRulesByImportWithConfig(c, imp, lang) {
		if !result.Label.Equal(from) {
			return result.Label, true
		}
	}
	return label.NoLabel, false
}

// resolvePrDependency resolves an import of a .pr or .proto file to the
// pr_library or proto_library that provides it.
func resolvePrDependency(c *config.Config, ix *resolve.RuleIndex, imp string, from label.Label) (label.Label, bool) {
	if strings.HasSuffix(imp, ".pr") {
		return resolveFirst(c, ix, resolve.ImportSpec{Lang: languageName, Imp: imp}, languageName, from)
	}
	if l, ok := resolveFirst(c, ix, resolve.ImportSpec{Lang: "proto", Imp: imp}, "proto", from); ok {
		return l, true
	}
	// Well-known types, using the same labels as the proto
	// extension of Gazelle.
	if name, ok := strings.CutPrefix(imp, "google/protobuf/"); ok && !strings.Contains(name, "/") {
		repository := c.ModuleToApparentName("protobuf")
		if repository == "" {
			repository = "protobuf"
		}
		return label.New(repository, "", strings.TrimSuffix(name, ".proto")+"_proto"), true
	}
	return label.NoLabel, false
}

// resolveGoDependency resolves an import of a .pr or .proto file to the
// Go library containing the views and builders of the messages declared
// in it. Files outside the Go module (e.g., well-known types) don't need
// to be resolved, as their views and builders are provided by package
// protorecord/wellknown, which go_pr_library depends on implicitly.
func resolveGoDependency(c *config.Config, ix *resolve.RuleIndex, imp string, from label.Label) (label.Label, bool) {
	prefix := proto.GetProtoConfig(c).ImportPrefix
	if prefix == "" || !strings.HasPrefix(imp, prefix+"/") {
		return label.NoLabel, false
	}
	goImportPath := path.Dir(imp)
	if l, ok := resolveFirst(c, ix, resolve.ImportSpec{Lang: "go", Imp: goImportPath}, "go", from); ok {
		return l, true
	}
	// Fall back to the naming convention used for Go libraries.
	rel := strings.TrimPrefix(goImportPath, prefix+"/")
	return label.New("", rel, path.Base(rel)), true
}

func (prLanguage) Resolve(c *config.Config, ix *resolve.RuleIndex, rc *repo.RemoteCache, r *rule.Rule, importsRaw interface{}, from label.Label) {
	imports, _ := importsRaw.([]string)
	resolver := resolvePrDependency
	if r.Kind() == goPrLibraryKind {
		resolver = resolveGoDependency
	}
	deps := map[string]struct{}{}
	for _, imp := range imports {
		if l, ok := resolver(c, ix, imp, from); ok {
			deps[l.Rel(from.Repo, from.Pkg).String()] = struct{}{}
		} else if r.Kind() == prLibraryKind {
			log.Printf("%s: cannot resolve import %#v", from, imp)
		}
	}
	if len(deps) == 0 {
		r.DelAttr("deps")
		return
	}
	sorted := make([]string, 0, len(deps))
	for dep := range deps {
		sorted = append(sorted, dep)
	}
	sort.Strings(sorted)
	r.SetAttr("deps", sorted)
}
