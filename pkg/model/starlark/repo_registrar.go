package starlark

import (
	"fmt"

	model_core "bonanza.build/pkg/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
)

// RepoRegistrar is used to track invocations of repository rules during
// the evaluation of module extensions.
type RepoRegistrar[TMetadata model_core.ReferenceMetadata] struct {
	repos map[string]model_core.PatchedMessage[*model_starlark_pb.RepoBuilder, TMetadata]
}

// NewRepoRegistrar creates a new RepoRegistrar that adds repos to the
// provided map. The caller is responsible for discarding them.
func NewRepoRegistrar[TMetadata model_core.ReferenceMetadata](repos map[string]model_core.PatchedMessage[*model_starlark_pb.RepoBuilder, TMetadata]) *RepoRegistrar[TMetadata] {
	return &RepoRegistrar[TMetadata]{
		repos: repos,
	}
}

func (rr *RepoRegistrar[TMetadata]) registerRepo(name string, repo model_core.PatchedMessage[*model_starlark_pb.RepoBuilder, TMetadata]) error {
	if _, ok := rr.repos[name]; ok {
		repo.Discard()
		return fmt.Errorf("module extension contains multiple repos with name %#v", name)
	}
	rr.repos[name] = repo
	return nil
}
