package inlinedtree_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/inlinedtree"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestBuild(t *testing.T) {
	ctrl := gomock.NewController(t)

	t.Run("NoCandidates", func(t *testing.T) {
		// If no candidates are provided, there is no data,
		// meaning an empty message needs to be emitted.
		output, err := inlinedtree.Build(
			inlinedtree.CandidateList[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata]{},
			inlinedtree.Options{
				ReferenceFormat:  util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
				MaximumSizeBytes: 16 * 1024,
			},
		)
		require.NoError(t, err)

		references, metadata := output.Patcher.SortAndSetReferences()
		protorecordtest.RequireEqual(t, &model_command_pb.PathPatternBuilder{}, output.Message)
		require.Empty(t, references)
		require.Empty(t, metadata)
	})

	t.Run("SingleCandidateInlineTiny", func(t *testing.T) {
		// If the candidate is so small that it takes less space
		// to encode than an actual reference, it must be
		// inlined, even if the maximum output size does not
		// permit it.
		encoder := NewMockDeterministicBinaryEncoder(ctrl)
		encoder.EXPECT().GetDecodingParametersSizeBytes().Return(4)

		leaves := (&list_pb.ListBuilder[model_command_pb.PathPattern_ChildView]{}).
			AddElements((&model_command_pb.PathPattern_ChildBuilder{}).
				SetName("a").
				SetPattern((&model_command_pb.PathPatternBuilder{}).Build()).Build())
		parentAppender := NewMockParentAppenderForTesting(ctrl)
		metadata1 := NewMockReferenceMetadata(ctrl)
		parentAppender.EXPECT().Call(gomock.Any(), nil).
			Do(func(output model_core.PatchedMessage[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata], externalObject *model_core.Decodable[model_core.CreatedObject[model_core.ReferenceMetadata]]) {
				output.Message.SetChildrenInline(leaves.Build())
			}).
			Times(2)
		parentAppender.EXPECT().Call(gomock.Any(), gomock.Not(nil)).
			Do(func(output model_core.PatchedMessage[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata], externalObject *model_core.Decodable[model_core.CreatedObject[model_core.ReferenceMetadata]]) {
				output.Message.SetChildrenExternal((&model_core_pb.DecodableReferenceBuilder{}).
					SetReference(output.Patcher.AddReference(model_core.MetadataEntry[model_core.ReferenceMetadata]{
						LocalReference: externalObject.Value.GetLocalReference(),
						Metadata:       metadata1,
					}).Build()).
					SetDecodingParameters(externalObject.GetDecodingParameters()).Build())
			}).
			Times(1)
		metadata1.EXPECT().Discard()

		output, err := inlinedtree.Build(
			inlinedtree.CandidateList[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata]{{
				ExternalMessage: model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](protorecord.MessageBuilder(leaves)),
				Encoder:         encoder,
				ParentAppender:  parentAppender.Call,
			}},
			inlinedtree.Options{
				ReferenceFormat:  util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
				MaximumSizeBytes: 0,
			},
		)
		require.NoError(t, err)

		references, metadata := output.Patcher.SortAndSetReferences()
		protorecordtest.RequireEqual(t, (&model_command_pb.PathPatternBuilder{}).
			SetChildrenInline(leaves.Build()), output.Message)
		require.Empty(t, references)
		require.Empty(t, metadata)
	})

	t.Run("SingleCandidateExternal", func(t *testing.T) {
		// If there is no space left and storing a reference
		// takes up less space than inlining the data, we should
		// emit a reference.
		encoder := NewMockDeterministicBinaryEncoder(ctrl)
		encoder.EXPECT().GetDecodingParametersSizeBytes().Return(4)
		encoder.EXPECT().GetEncodingCapacityBytes(gomock.Any()).
			DoAndReturn(func(sizeBytes int) int { return sizeBytes })
		encoder.EXPECT().EncodeBinary(gomock.Any(), 0).
			DoAndReturn(func(buf []byte, offset int) ([]byte, []byte, error) {
				return buf, []byte{1, 2, 3, 4}, nil
			})

		leaves := (&list_pb.ListBuilder[model_command_pb.PathPattern_ChildView]{}).
			AddElements((&model_command_pb.PathPattern_ChildBuilder{}).
				SetName("This is a very long path pattern child name").
				SetPattern((&model_command_pb.PathPatternBuilder{}).Build()).Build()).
			AddElements((&model_command_pb.PathPattern_ChildBuilder{}).
				SetName("This is another long path pattern child name").
				SetPattern((&model_command_pb.PathPatternBuilder{}).Build()).Build())
		parentAppender := NewMockParentAppenderForTesting(ctrl)
		parentAppender.EXPECT().Call(gomock.Any(), nil).
			Do(func(output model_core.PatchedMessage[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata], externalObject *model_core.Decodable[model_core.CreatedObject[model_core.ReferenceMetadata]]) {
				output.Message.SetChildrenInline(leaves.Build())
			}).
			Times(1)
		metadata1 := NewMockReferenceMetadata(ctrl)
		parentAppender.EXPECT().Call(gomock.Any(), gomock.Not(nil)).
			Do(func(output model_core.PatchedMessage[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata], externalObject *model_core.Decodable[model_core.CreatedObject[model_core.ReferenceMetadata]]) {
				output.Message.SetChildrenExternal((&model_core_pb.DecodableReferenceBuilder{}).
					SetReference(output.Patcher.AddReference(model_core.MetadataEntry[model_core.ReferenceMetadata]{
						LocalReference: externalObject.Value.GetLocalReference(),
						Metadata:       metadata1,
					}).Build()).
					SetDecodingParameters(externalObject.GetDecodingParameters()).Build())
			}).
			Times(2)
		metadata1.EXPECT().Discard().Times(1)

		output, err := inlinedtree.Build(
			inlinedtree.CandidateList[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata]{{
				ExternalMessage: model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](protorecord.MessageBuilder(leaves)),
				Encoder:         encoder,
				ParentAppender:  parentAppender.Call,
			}},
			inlinedtree.Options{
				ReferenceFormat:  util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
				MaximumSizeBytes: 0,
			},
		)
		require.NoError(t, err)

		references, metadata := output.Patcher.SortAndSetReferences()
		protorecordtest.RequireEqual(t, (&model_command_pb.PathPatternBuilder{}).
			SetChildrenExternal((&model_core_pb.DecodableReferenceBuilder{}).
				SetReference((&model_core_pb.ReferenceBuilder{}).
					SetIndex(0).Build()).
				SetDecodingParameters([]byte{1, 2, 3, 4}).Build()), output.Message)
		require.Equal(t, object.OutgoingReferencesList[object.LocalReference]{
			object.MustNewSHA256V1LocalReference("784ec8afd126271cdfcfacb0efb9f66bfc0d6ac6d27f6db919bbd3c25e8b73c2", 94, 0, 0, 0),
		}, references)
		require.Equal(t, []model_core.ReferenceMetadata{
			metadata1,
		}, metadata)
	})

	t.Run("SingleCandidateInline", func(t *testing.T) {
		// If the maximum message size if sufficiently large to
		// be able to inline the candidate, it should not store
		// the data externally.
		encoder := NewMockDeterministicBinaryEncoder(ctrl)

		leaves := (&list_pb.ListBuilder[model_command_pb.PathPattern_ChildView]{}).
			AddElements((&model_command_pb.PathPattern_ChildBuilder{}).
				SetName("This is a very long path pattern child name").
				SetPattern((&model_command_pb.PathPatternBuilder{}).Build()).Build()).
			AddElements((&model_command_pb.PathPattern_ChildBuilder{}).
				SetName("This is another long path pattern child name").
				SetPattern((&model_command_pb.PathPatternBuilder{}).Build()).Build())
		parentAppender := NewMockParentAppenderForTesting(ctrl)
		parentAppender.EXPECT().Call(gomock.Any(), nil).
			Do(func(output model_core.PatchedMessage[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata], externalObject *model_core.Decodable[model_core.CreatedObject[model_core.ReferenceMetadata]]) {
				output.Message.SetChildrenInline(leaves.Build())
			}).
			Times(2)

		output, err := inlinedtree.Build(
			inlinedtree.CandidateList[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata]{{
				ExternalMessage: model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](protorecord.MessageBuilder(leaves)),
				Encoder:         encoder,
				ParentAppender:  parentAppender.Call,
			}},
			inlinedtree.Options{
				ReferenceFormat:  util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
				MaximumSizeBytes: 200,
			},
		)
		require.NoError(t, err)

		references, metadata := output.Patcher.SortAndSetReferences()
		protorecordtest.RequireEqual(t, (&model_command_pb.PathPatternBuilder{}).
			SetChildrenInline(leaves.Build()), output.Message)
		require.Empty(t, references)
		require.Empty(t, metadata)
	})

	t.Run("SingleCandidateForceInline", func(t *testing.T) {
		// If ExternalMessage.Message is not set, the caller
		// forces inlining to be performed. In this case there
		// should be no need to invoke the ParentAppender to
		// compute the size of the externally stored instance.
		leaves := (&list_pb.ListBuilder[model_command_pb.PathPattern_ChildView]{}).
			AddElements((&model_command_pb.PathPattern_ChildBuilder{}).
				SetName("This is a very long path pattern child name").
				SetPattern((&model_command_pb.PathPatternBuilder{}).Build()).Build()).
			AddElements((&model_command_pb.PathPattern_ChildBuilder{}).
				SetName("This is another long path pattern child name").
				SetPattern((&model_command_pb.PathPatternBuilder{}).Build()).Build())
		parentAppender := NewMockParentAppenderForTesting(ctrl)
		parentAppender.EXPECT().Call(gomock.Any(), nil).
			Do(func(output model_core.PatchedMessage[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata], externalObject *model_core.Decodable[model_core.CreatedObject[model_core.ReferenceMetadata]]) {
				output.Message.SetChildrenInline(leaves.Build())
			}).
			Times(2)

		output, err := inlinedtree.Build(
			inlinedtree.CandidateList[*model_command_pb.PathPatternBuilder, model_core.ReferenceMetadata]{{
				ExternalMessage: model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](protorecord.MessageBuilder(nil)),
				ParentAppender:  parentAppender.Call,
			}},
			inlinedtree.Options{
				ReferenceFormat:  util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
				MaximumSizeBytes: 200,
			},
		)
		require.NoError(t, err)

		references, metadata := output.Patcher.SortAndSetReferences()
		protorecordtest.RequireEqual(t, (&model_command_pb.PathPatternBuilder{}).
			SetChildrenInline(leaves.Build()), output.Message)
		require.Empty(t, references)
		require.Empty(t, metadata)
	})
}
