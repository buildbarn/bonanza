package filesystem

import (
	"io"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/encoding/utf8stat"
	"bonanza.build/pkg/encoding/varint"
	model_core "bonanza.build/pkg/model/core"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/storage/dag"
	"bonanza.build/pkg/storage/object"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// FileContentsEntry contains the properties of a part of a concatenated
// file. This type is equivalent to the FileContents message, except
// that counters like size and sparseness are cumulative with respect to
// the list in which the entries are stored. This allows for efficient
// lookups. The UTF-8 stat is not cumulative, as it always describes the
// current entry.
type FileContentsEntry[TReference object.BasicReference] struct {
	// Cumulative size of the file, up to and including the current entry.
	endBytes uint64

	// When smaller than zero, the current entry is empty or
	// corresponds to a hole in the file.
	//
	// When zero, the current entry refers to a list that contains
	// one or more holes (directly or indirectly).
	//
	// When greater than zero, the next hole may be found by
	// traversing the entry stored contiguousCount places after the
	// current entry. If no holes exist in the list, contiguousCount
	// will refer to the end of the list.
	contiguousCount int

	// When contiguousCount is zero or greater, a reference to a
	// chunk or a nested FileContents list.
	reference model_core.Decodable[TReference]

	// Summary of whether the data of the current entry is valid
	// UTF-8 and how many line breaks it contains.
	utf8Stat utf8stat.Stat
}

// NewFileContentsEntry constructs a FileContentsEntry based on
// the contents of a single FileContents message, referring to the file
// as a whole.
func NewFileContentsEntry[TReference object.BasicReference](fileContents model_core.Message[model_filesystem_pb.FileContentsView, TReference]) (FileContentsEntry[TReference], error) {
	if !fileContents.Message.IsSet() {
		// File is empty, meaning that it is not backed by any
		// object. Leave the reference unset.
		return FileContentsEntry[TReference]{
			endBytes:        0,
			contiguousCount: -1,
		}, nil
	}

	stats := GetFileContentsStats(fileContents.Message)
	totalSizeBytes := stats.GetTotalSizeBytes()
	if totalSizeBytes < 1 {
		return FileContentsEntry[TReference]{}, status.Error(codes.InvalidArgument, "File contents does not have any data")
	}
	var reference model_core.Decodable[TReference]
	var contiguousCount int
	switch fileContents.Message.WhichLevel() {
	case model_core_btree_pb.Node_Parent_case:
		parent := fileContents.Message.GetParent()
		var err error
		reference, err = model_core.FlattenDecodableReference(model_core.Nested(fileContents, parent.GetReference()))
		if err != nil {
			return FileContentsEntry[TReference]{}, err
		}
		if reference.Value.GetHeight() == 0 {
			return FileContentsEntry[TReference]{}, status.Error(codes.InvalidArgument, "File contents list reference cannot have height 0")
		}
		if parent.GetSummary().GetSparse() {
			contiguousCount = 0
		} else {
			contiguousCount = 1
		}
	case model_core_btree_pb.Node_Leaf_case:
		switch part := fileContents.Message.GetLeaf(); part.WhichKind() {
		case model_filesystem_pb.FilePart_ChunkReference_case:
			var err error
			reference, err = model_core.FlattenDecodableReference(model_core.Nested(fileContents, part.GetChunkReference()))
			if err != nil {
				return FileContentsEntry[TReference]{}, err
			}
			if reference.Value.GetHeight() != 0 {
				return FileContentsEntry[TReference]{}, status.Error(codes.InvalidArgument, "Chunk reference must have height 0")
			}
			contiguousCount = 1
		case model_filesystem_pb.FilePart_Hole_case:
			contiguousCount = -1
		default:
			return FileContentsEntry[TReference]{}, status.Error(codes.InvalidArgument, "Unknown file contents part kind")
		}
	default:
		return FileContentsEntry[TReference]{}, status.Error(codes.InvalidArgument, "Unknown file contents level")
	}
	return FileContentsEntry[TReference]{
		endBytes:        totalSizeBytes,
		contiguousCount: contiguousCount,
		reference:       reference,
		utf8Stat:        utf8stat.Stat(stats.GetUtf8Stat()),
	}, nil
}

// NewFileContentsEntryFromBinary constructs a FileContentsEntry from a
// binary representation that was previously obtained by calling
// FileContentsEntry.AppendBinary().
func NewFileContentsEntryFromBinary(r io.ByteReader, getDecodingParametersSizeBytes func(isFileContentsList bool) int) (FileContentsEntry[object.LocalReference], error) {
	endBytes, err := varint.ReadForward[uint64](r)
	if err != nil {
		return FileContentsEntry[object.LocalReference]{}, err
	}
	contiguousCount := -1
	var reference model_core.Decodable[object.LocalReference]
	var utf8Stat utf8stat.Stat
	if endBytes > 0 {
		isNotHole, err := r.ReadByte()
		if err != nil {
			return FileContentsEntry[object.LocalReference]{}, err
		}
		if isNotHole != 0 {
			// File contents list or chunk.
			contiguousCount = 1
			referenceFormatValue, err := varint.ReadForward[object_pb.ReferenceFormat_Value](r)
			if err != nil {
				return FileContentsEntry[object.LocalReference]{}, err
			}
			referenceFormat, err := object.NewReferenceFormat(referenceFormatValue)
			if err != nil {
				return FileContentsEntry[object.LocalReference]{}, err
			}
			referenceSizeBytes := referenceFormat.GetReferenceSizeBytes()
			rawReference := make([]byte, 0, referenceSizeBytes)
			for i := 0; i < referenceSizeBytes; i++ {
				b, err := r.ReadByte()
				if err != nil {
					return FileContentsEntry[object.LocalReference]{}, err
				}
				rawReference = append(rawReference, b)
			}
			localReference, err := referenceFormat.NewLocalReference(rawReference)
			if err != nil {
				return FileContentsEntry[object.LocalReference]{}, err
			}
			isFileContentsList := localReference.GetHeight() > 0
			decodingParametersSizeBytes := getDecodingParametersSizeBytes(isFileContentsList)
			decodingParameters := make([]byte, 0, decodingParametersSizeBytes)
			for i := 0; i < int(decodingParametersSizeBytes); i++ {
				b, err := r.ReadByte()
				if err != nil {
					return FileContentsEntry[object.LocalReference]{}, err
				}
				decodingParameters = append(decodingParameters, b)
			}
			reference, err = model_core.NewDecodable(localReference, decodingParameters)
			if err != nil {
				return FileContentsEntry[object.LocalReference]{}, err
			}
			if isFileContentsList {
				sparse, err := r.ReadByte()
				if err != nil {
					return FileContentsEntry[object.LocalReference]{}, err
				}
				if sparse != 0x00 {
					contiguousCount = 0
				}
			}
			utf8Stat, err = varint.ReadForward[utf8stat.Stat](r)
			if err != nil {
				return FileContentsEntry[object.LocalReference]{}, err
			}
		}
	}
	return FileContentsEntry[object.LocalReference]{
		endBytes:        endBytes,
		contiguousCount: contiguousCount,
		reference:       reference,
		utf8Stat:        utf8Stat,
	}, nil
}

// GetEndBytes returns the byte offset at which the current entry ends,
// with respect to the file contents list in which the entry is placed.
func (fce *FileContentsEntry[TReference]) GetEndBytes() uint64 {
	return fce.endBytes
}

// GetUTF8Stat returns a summary of whether the data of the current
// entry is valid UTF-8 and how many line breaks it contains. Unlike
// GetEndBytes(), the value is not cumulative with respect to the file
// contents list in which the entry is placed.
func (fce *FileContentsEntry[TReference]) GetUTF8Stat() utf8stat.Stat {
	return fce.utf8Stat
}

// GetReference returns the reference of the chunk or file contents list
// stored in this entry. If the current entry is a hole, this function
// returns nil.
func (fce *FileContentsEntry[TReference]) GetReference() *model_core.Decodable[TReference] {
	if fce.contiguousCount < 0 {
		return nil
	}
	return &fce.reference
}

// AppendBinary converts a FileContentsEntry to a compact binary
// representation. This can, for example, be embedded in the file handle
// of a file exposed via an NFSv4 mount.
func (fce *FileContentsEntry[TReference]) AppendBinary(b []byte) []byte {
	b = varint.AppendForward(b, fce.endBytes)
	if fce.endBytes > 0 {
		if fce.contiguousCount < 0 {
			// Hole.
			b = append(b, 0x00)
		} else {
			// File contents list or chunk.
			b = append(b, 0x01)
			b = varint.AppendForward(b, fce.reference.Value.GetReferenceFormat().ToProto())
			b = append(b, fce.reference.Value.GetRawReference()...)
			b = append(b, fce.reference.GetDecodingParameters()...)
			if fce.reference.Value.GetHeight() > 0 {
				// File contents list. Store whether the
				// list is sparse.
				if fce.contiguousCount == 0 {
					b = append(b, 0x01)
				} else {
					b = append(b, 0x00)
				}
			}
			b = varint.AppendForward(b, fce.utf8Stat)
		}
	}
	return b
}

// FileContentsEntryToBuilder reconstructs file contents for inclusion
// in an output tree. If the file is empty, the file contents are left
// unset.
func FileContentsEntryToBuilder[TReference object.BasicReference](
	entry *FileContentsEntry[TReference],
) model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], dag.ObjectContentsWalker] {
	if entry.endBytes == 0 {
		return model_core.NewSimplePatchedMessage[dag.ObjectContentsWalker](protorecord.Built[model_filesystem_pb.FileContentsView]{})
	}

	if entry.contiguousCount < 0 {
		return model_core.NewSimplePatchedMessage[dag.ObjectContentsWalker](
			(&model_filesystem_pb.FileContentsBuilder{}).
				SetLeaf((&model_filesystem_pb.FilePartBuilder{}).
					SetHole((&wellknown.EmptyBuilder{}).Build()).
					SetStats(newFileContentsStats(entry.endBytes, 0)).
					Build()).
				Build(),
		)
	}

	return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[dag.ObjectContentsWalker]) protorecord.Built[model_filesystem_pb.FileContentsView] {
		reference := (&model_core_pb.DecodableReferenceBuilder{}).
			SetReference(patcher.AddReference(model_core.MetadataEntry[dag.ObjectContentsWalker]{
				LocalReference: entry.reference.Value.GetLocalReference(),
				Metadata:       dag.ExistingObjectContentsWalker,
			}).Build()).
			SetDecodingParameters(entry.reference.GetDecodingParameters()).
			Build()
		stats := newFileContentsStats(entry.endBytes, entry.utf8Stat)
		if entry.reference.Value.GetHeight() > 0 {
			return (&model_filesystem_pb.FileContentsBuilder{}).
				SetParent((&model_filesystem_pb.FileContents_ParentBuilder{}).
					SetReference(reference).
					SetSummary((&model_filesystem_pb.FileSummaryBuilder{}).
						SetStats(stats).
						SetSparse(entry.contiguousCount == 0).
						Build()).
					Build()).
				Build()
		}
		return (&model_filesystem_pb.FileContentsBuilder{}).
			SetLeaf((&model_filesystem_pb.FilePartBuilder{}).
				SetChunkReference(reference).
				SetStats(stats).
				Build()).
			Build()
	})
}
