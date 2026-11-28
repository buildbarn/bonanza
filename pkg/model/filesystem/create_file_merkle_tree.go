package filesystem

import (
	"context"
	"io"
	"math"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/encoding/utf8stat"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/dag"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/buildbarn/go-cdc"
)

// isAllNullBytes returns true if a byte slice only contains null bytes.
// If a file chunk only contains null bytes, it may not be stored as a
// regular file chunk. Instead, such adjoining chunks should be encoded
// as a hole.
func isAllNullBytes(chunk []byte) bool {
	for _, b := range chunk {
		if b != 0 {
			return false
		}
	}
	return true
}

// fileContentsNode retains the sparse flag for parent aggregation while
// the serialized node is constructed using a builder.
type fileContentsNode struct {
	*model_filesystem_pb.FileContentsBuilder
	sparse bool
}

// maybeWriteHole writes hole entries if one or more previous chunks
// only consisted of null bytes.
func maybeWriteHole[T model_core.ReferenceMetadata](treeBuilder btree.Builder[fileContentsNode, T], holeSizeBytes uint64) error {
	if holeSizeBytes > 0 {
		if err := treeBuilder.PushChild(
			model_core.NewSimplePatchedMessage[T](fileContentsNode{
				FileContentsBuilder: (&model_filesystem_pb.FileContentsBuilder{}).
					SetHole((&wellknown.EmptyBuilder{}).Build()).
					SetTotalSizeBytes(holeSizeBytes),
				sparse: true,
			}),
		); err != nil {
			return err
		}
	}
	return nil
}

// CreateFileMerkleTree constructs file contents with their outgoing references.
func CreateFileMerkleTree[T model_core.ReferenceMetadata](ctx context.Context, parameters *FileCreationParameters, f cdc.Peeker, capturer FileMerkleTreeCapturer[T]) (model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, T], error) {
	chunkReader := parameters.contentDefinedChunker.NewChunkReader(f)
	treeBuilder := btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[T](
			parameters.fileContentsListParameters,
			/* isParent = */ func(contents fileContentsNode) bool {
				return contents.HasList()
			},
		),
		btree.NewObjectCreatingNodeMerger[fileContentsNode, T](
			parameters.fileContentsListEncoder,
			parameters.referenceFormat,
			/* parentNodeComputer = */ btree.Capturing(
				ctx,
				model_core.CreatedObjectCapturerFunc[T](capturer.CaptureFileContentsList),
				func(createdObject model_core.Decodable[model_core.MetadataEntry[T]], childNodes model_core.Message[[]fileContentsNode, object.LocalReference]) model_core.PatchedMessage[fileContentsNode, T] {
					// Compute the total file size to store
					// in the parent FileContents node.
					var totalSizeBytes uint64
					sparse := false
					utf8Stat := utf8stat.Stat(childNodes.Message[0].GetUtf8Stat())
					for i, childNode := range childNodes.Message {
						totalSizeBytes += childNode.GetTotalSizeBytes()
						if i > 0 {
							utf8Stat = utf8stat.Combine(utf8Stat, utf8stat.Stat(childNode.GetUtf8Stat()))
						}
						sparse = sparse || childNode.sparse
					}

					return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[T]) fileContentsNode {
						return fileContentsNode{
							FileContentsBuilder: (&model_filesystem_pb.FileContentsBuilder{}).
								SetList((&model_filesystem_pb.FileContents_ListBuilder{}).
									SetReference(patcher.AddDecodableReference(createdObject).Build()).
									SetSparse(sparse).Build()).
								SetTotalSizeBytes(totalSizeBytes).
								SetUtf8Stat(uint64(utf8Stat)),
							sparse: sparse,
						}
					})
				},
			),
		),
	)
	defer treeBuilder.Discard()

	currentHoleSizeBytes := uint64(0)
	for {
		// Permit cancelation.
		if err := util.StatusFromContext(ctx); err != nil {
			return model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, T]{}, err
		}

		// Read the next chunk of data from the file and create
		// a chunk object out of it.
		chunk, err := chunkReader.ReadNextChunk()
		if err != nil {
			if err == io.EOF {
				// Emit the final lists of FileContents
				// messages and return the FileContents
				// message of the file's root.
				if err := maybeWriteHole(treeBuilder, currentHoleSizeBytes); err != nil {
					return model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, T]{}, err
				}
				root, err := treeBuilder.FinalizeSingle()
				return model_core.NewPatchedMessage(root.Message.FileContentsBuilder, root.Patcher), err
			}
			return model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, T]{}, err
		}
		if isAllNullBytes(chunk) {
			currentHoleSizeBytes += uint64(len(chunk))
		} else {
			if err := maybeWriteHole(treeBuilder, currentHoleSizeBytes); err != nil {
				return model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, T]{}, err
			}
			currentHoleSizeBytes = 0

			encodedChunk, err := parameters.EncodeChunk(chunk)
			if err != nil {
				return model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, T]{}, err
			}
			chunkMetadata, err := capturer.CaptureChunk(ctx, encodedChunk.Value)
			if err != nil {
				return model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, T]{}, err
			}

			// Insert a FileContents message for it into the B-tree.
			if err := treeBuilder.PushChild(
				model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[T]) fileContentsNode {
					return fileContentsNode{
						FileContentsBuilder: (&model_filesystem_pb.FileContentsBuilder{}).
							SetChunkReference((&model_core_pb.DecodableReferenceBuilder{}).
								SetReference(patcher.AddReference(model_core.MetadataEntry[T]{
									LocalReference: encodedChunk.Value.GetLocalReference(),
									Metadata:       chunkMetadata,
								}).Build()).
								SetDecodingParameters(encodedChunk.GetDecodingParameters()).Build()).
							SetTotalSizeBytes(uint64(len(chunk))).
							SetUtf8Stat(uint64(utf8stat.Compute(chunk))),
					}
				}),
			); err != nil {
				return model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, T]{}, err
			}
		}
	}
}

// CreateChunkDiscardingFileMerkleTree is a helper function for creating
// a Merkle tree of a file and immediately constructing an
// ObjectContentsWalker for it. This function takes ownership of the
// file that is provided. Its contents may be re-read when the
// ObjectContentsWalker is accessed, and it will be released when no
// more ObjectContentsWalkers for the file exist.
func CreateChunkDiscardingFileMerkleTree(ctx context.Context, parameters *FileCreationParameters, f filesystem.FileReader) (model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, dag.ObjectContentsWalker], error) {
	fileContents, err := CreateFileMerkleTree(
		ctx,
		parameters,
		parameters.NewChunkingReader(io.NewSectionReader(f, 0, math.MaxInt64)),
		ChunkDiscardingFileMerkleTreeCapturer,
	)
	if err != nil {
		f.Close()
		return model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, dag.ObjectContentsWalker]{}, err
	}

	if fileContents.Message == nil {
		// File is empty. Close the file immediately, so that it
		// doesn't leak.
		f.Close()
		return model_core.NewSimplePatchedMessage[dag.ObjectContentsWalker]((*model_filesystem_pb.FileContentsBuilder)(nil)), nil
	}

	var decodingParameters []byte
	contents := fileContentsView(fileContents.Message)
	switch contents.WhichLevel() {
	case model_filesystem_pb.FileContents_List_case:
		decodingParameters = contents.GetList().GetReference().GetDecodingParameters()
	case model_filesystem_pb.FileContents_ChunkReference_case:
		decodingParameters = contents.GetChunkReference().GetDecodingParameters()
	case model_filesystem_pb.FileContents_Hole_case:
		f.Close()
		return model_core.NewSimplePatchedMessage[dag.ObjectContentsWalker](fileContents.Message), nil
	default:
		panic("unknown file contents level")
	}

	return model_core.NewPatchedMessage(
		fileContents.Message,
		model_core.MapReferenceMessagePatcherMetadata(
			fileContents.Patcher,
			func(capturedObject model_core.MetadataEntry[model_core.CreatedObjectTree]) dag.ObjectContentsWalker {
				return NewCapturedFileWalker(
					parameters,
					f,
					capturedObject.LocalReference,
					contents.GetTotalSizeBytes(),
					&capturedObject.Metadata,
					decodingParameters,
				)
			},
		),
	), nil
}

// EmbedFileContentsBuilder prepares file contents for inclusion in a directory entry.
func EmbedFileContentsBuilder[T model_core.ReferenceMetadata](contents model_core.PatchedMessage[*model_filesystem_pb.FileContentsBuilder, T]) model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], T] {
	return model_core.BuildPatched(contents)
}

func fileContentsView(builder *model_filesystem_pb.FileContentsBuilder) model_filesystem_pb.FileContentsView {
	return protorecord.ToView(builder.Build())
}
