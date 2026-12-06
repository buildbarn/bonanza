package starlark_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestRepositoryRuleReference(t *testing.T) {
	// Repository rules that are reloaded from storage by
	// reference (e.g., because they are assigned to multiple
	// globals) should obtain their definition through the global
	// resolver when called.
	thread := newTestThread(t)
	thread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{
		Readers: &model_starlark.ValueReaders[object.LocalReference]{},
	})
	repositoryRule, err := model_starlark.DecodeValue[object.LocalReference, model_core.NoopReferenceMetadata](
		thread,
		model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView]((&model_starlark_pb.ValueBuilder{}).
			SetRepositoryRule((&model_starlark_pb.RepositoryRuleBuilder{}).
				SetReference("@@rules+//:defs.bzl%my_repository_rule").Build()))),
		/* currentIdentifier = */ nil,
	)
	require.NoError(t, err)

	var resolvedIdentifiers []string
	thread.SetLocal(model_starlark.GlobalResolverKey, model_starlark.GlobalResolver[object.LocalReference](func(identifier label.CanonicalStarlarkIdentifier) (model_core.Message[model_starlark_pb.ValueView, object.LocalReference], error) {
		resolvedIdentifiers = append(resolvedIdentifiers, identifier.String())
		return model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView]((&model_starlark_pb.ValueBuilder{}).
			SetRepositoryRule((&model_starlark_pb.RepositoryRuleBuilder{}).
				SetDefinition((&model_starlark_pb.RepositoryRule_DefinitionBuilder{}).
					SetAttrs(protorecord.BuildRepeatedMessage((&model_starlark_pb.NamedAttrBuilder{}).
						SetName("value").
						SetAttr((&model_starlark_pb.AttrBuilder{}).
							SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).Build()).Build()).Build())).Build()).Build()))), nil
	}))
	repos := map[string]model_core.PatchedMessage[*model_starlark_pb.RepoBuilder, model_core.NoopReferenceMetadata]{}
	repoRegistrar := model_starlark.NewRepoRegistrar(repos)
	thread.SetLocal(model_starlark.RepoRegistrarKey, repoRegistrar)
	thread.SetLocal(model_starlark.CanonicalPackageKey, util.Must(label.NewCanonicalPackage("@@rules+")))
	thread.SetLocal(model_starlark.ValueEncodingOptionsKey, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.NoopReferenceMetadata]{
		Context:                  t.Context(),
		ObjectEncoder:            model_encoding.NewChainedDeterministicBinaryEncoder(nil),
		ObjectCapturer:           model_core.NewDiscardingObjectCapturer[object.LocalReference](),
		ObjectChunkingParameters: util.Must(chunking.NewParameters(1024, 8*1024, object.SHA256V1ReferenceFormat)),
	})

	_, err = eval.Call(thread, repositoryRule, eval.Args{
		Named: namedArgs("name", eval.String("repo"), "value", eval.String("hello")),
	})
	require.NoError(t, err)
	require.Equal(t, []string{"@@rules+//:defs.bzl%my_repository_rule"}, resolvedIdentifiers)
	require.Contains(t, repos, "repo")
	repo, err := toTopLevelView[model_starlark_pb.RepoView](repos["repo"], nil)
	require.NoError(t, err)
	require.Equal(t, "@@rules+//:defs.bzl%my_repository_rule", repo.Message.GetDefinition().GetRepositoryRuleIdentifier())
}
