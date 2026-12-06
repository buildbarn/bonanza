"""Rules for compiling schemas written in the .pr schema language.

See docs/pr_schema_language.md for a description of the language.
"""

load("@protobuf//bazel/common:proto_info.bzl", "ProtoInfo")
load("@rules_go//go:def.bzl", "GoInfo", "go_context", "go_rule", "new_go_info")

# Go packages for which views and builders are generated in the same
# package as the messages. This corresponds to the "package" options of
# //cmd/protoc-gen-go-view:go_view and
# //cmd/protoc-gen-go-builder:go_builder.
RECORD_LAYOUT_PACKAGES = [
    "bonanza.build/pkg/proto/encoding/protorecord/list",
    "bonanza.build/pkg/proto/encoding/protorecord/messagetype",
    "bonanza.build/pkg/proto/encoding/protorecord/testmessages",
    "bonanza.build/pkg/proto/encoding/protorecord/testlinks",
    "bonanza.build/pkg/proto/encoding/protorecord/testtemplates",
    "bonanza.build/pkg/proto/model/",
    "bonanza.build/pkg/proto/storage/object",
]

PrInfo = provider(
    doc = "Information about a .pr file and its transitive dependencies.",
    fields = {
        "import_path": "The pathname used to import the file.",
        "src": "The .pr file.",
        "transitive_entries": "depset of strings of the form IMPORT_PATH=GO_IMPORT_PATH=PATH, describing the file and all .pr files it imports transitively.",
        "transitive_srcs": "depset of all .pr files that are imported transitively, including the file itself.",
        "transitive_descriptor_sets": "depset of descriptor sets of all .proto files that are imported transitively.",
    },
)

def _pr_library_impl(ctx):
    src = ctx.file.src

    # Like proto_library, use the path of the file relative to the root
    # of its repo. Unlike File.short_path, this doesn't depend on
    # whether the file is in the main repo.
    import_path = src.owner.name
    if src.owner.package:
        import_path = src.owner.package + "/" + import_path
    if ctx.attr.import_prefix:
        import_path = ctx.attr.import_prefix + "/" + import_path
    entry = "%s=%s=%s" % (import_path, ctx.attr.importpath, src.path)

    pr_deps = [dep[PrInfo] for dep in ctx.attr.deps if PrInfo in dep]
    proto_deps = [dep[ProtoInfo] for dep in ctx.attr.deps if ProtoInfo in dep]
    return [
        PrInfo(
            import_path = import_path,
            src = src,
            transitive_entries = depset(
                [entry],
                transitive = [dep.transitive_entries for dep in pr_deps],
            ),
            transitive_srcs = depset(
                [src],
                transitive = [dep.transitive_srcs for dep in pr_deps],
            ),
            transitive_descriptor_sets = depset(
                transitive = [dep.transitive_descriptor_sets for dep in pr_deps] +
                             [dep.transitive_descriptor_sets for dep in proto_deps],
            ),
        ),
        DefaultInfo(files = depset([src])),
    ]

pr_library = rule(
    implementation = _pr_library_impl,
    doc = "Declares a .pr file and the files it imports, which may be .pr or .proto files.",
    attrs = {
        "src": attr.label(
            allow_single_file = [".pr"],
            mandatory = True,
            doc = "The .pr file.",
        ),
        "deps": attr.label_list(
            providers = [[PrInfo], [ProtoInfo]],
            doc = "pr_library and proto_library targets of the files imported by the .pr file.",
        ),
        "import_prefix": attr.string(
            doc = "Prefix of the pathname used to import the file, as for proto_library.",
        ),
        "importpath": attr.string(
            mandatory = True,
            doc = "Go import path of the package in which code is generated for the file.",
        ),
    },
)

def _go_pr_library_impl(ctx):
    go = go_context(
        ctx,
        importpath = ctx.attr.importpath,
        go_context_data = ctx.attr._go_context_data,
    )
    pr = ctx.attr.pr[PrInfo]

    # Place the generated files in a directory named after the Go
    # import path, as is done for go_proto_library. This allows
    # tooling to copy them into the source tree.
    basename = pr.src.basename[:-len(pr.src.extension) - 1]
    go_srcs = [
        ctx.actions.declare_file("%s_/%s/%s%s" % (ctx.label.name, ctx.attr.importpath, basename, suffix))
        for suffix in ["_builder.pb.go", "_reflection.pb.go", "_view.pb.go"]
    ]

    args = ctx.actions.args()
    args.add_all(pr.transitive_descriptor_sets, before_each = "-descriptor_set")

    # The file to compile needs to be provided first.
    args.add("-pr_file", "%s=%s=%s" % (pr.import_path, ctx.attr.importpath, pr.src.path))
    args.add_all(pr.transitive_entries, before_each = "-pr_file")
    args.add_all(RECORD_LAYOUT_PACKAGES, before_each = "-package")
    args.add("-output_directory", go_srcs[0].dirname)
    ctx.actions.run(
        executable = ctx.executable._prc,
        arguments = [args],
        inputs = depset(transitive = [pr.transitive_srcs, pr.transitive_descriptor_sets]),
        outputs = go_srcs,
        mnemonic = "PrCompile",
        progress_message = "Compiling %{label}",
    )

    go_info = new_go_info(
        go,
        struct(deps = ctx.attr.deps + ctx.attr._runtime_deps),
        generated_srcs = go_srcs,
        coverage_instrumented = False,
    )
    archive = go.archive(go, go_info)
    return [
        go_info,
        archive,
        DefaultInfo(
            files = depset([archive.data.file]),
            runfiles = archive.runfiles,
        ),
        OutputGroupInfo(
            compilation_outputs = [archive.data.file],
            go_generated_srcs = go_srcs,
        ),
    ]

go_pr_library = go_rule(
    implementation = _go_pr_library_impl,
    doc = "Generates views and builders for the messages declared in a .pr file.",
    attrs = {
        "pr": attr.label(
            mandatory = True,
            providers = [PrInfo],
            doc = "The pr_library for which code is generated.",
        ),
        "deps": attr.label_list(
            providers = [GoInfo],
            doc = "Go libraries of the files imported by the .pr file.",
        ),
        "importpath": attr.string(mandatory = True),
        "_go_context_data": attr.label(
            default = "@rules_go//:go_context_data",
        ),
        "_prc": attr.label(
            default = "//cmd/prc",
            executable = True,
            cfg = "exec",
        ),
        "_runtime_deps": attr.label_list(
            default = [
                "//pkg/encoding/protorecord",
                "//pkg/encoding/protorecord/reflection",
                "//pkg/encoding/protorecord/wellknown",
                "//pkg/proto/encoding/protorecord/messagetype",
            ],
            providers = [GoInfo],
        ),
    },
)
