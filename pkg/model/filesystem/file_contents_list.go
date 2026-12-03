package filesystem

import (
	"math"
	"math/bits"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// FileContentsList contains the properties of parts of a concatenated
// file. Parts are stored in the order in which they should be
// concatenated, with any counters contained within being cumulative to
// permit binary searching.
type FileContentsList[TReference object.BasicReference] []FileContentsEntry[TReference]

// NewFileContentsList converts a list of FileContents messages
// that were previously written to storage to its native counterpart.
func NewFileContentsList[TReference object.BasicReference](l model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.FileContentsView], TReference]) (FileContentsList[TReference], error) {
	partsCount := l.Message.Len()
	if partsCount < 2 {
		return nil, status.Error(codes.InvalidArgument, "File contents list contains fewer than two parts")
	}

	var cumulativeEndBytes uint64
	fileContentsList := make(FileContentsList[TReference], 0, partsCount)
	for i, part := range l.Message.All() {
		entry, err := NewFileContentsEntry(model_core.Nested(l, part))
		if err != nil {
			return nil, util.StatusWrapf(err, "Part at index %d", i)
		}

		// Convert 'total_size_bytes' to a cumulative value, to
		// allow FileContentsIterator to perform binary searching.
		var carryOut uint64
		cumulativeEndBytes, carryOut = bits.Add64(cumulativeEndBytes, entry.endBytes, 0)
		if carryOut > 0 {
			return nil, status.Errorf(codes.InvalidArgument, "Combined size of all parts exceeds maximum file size of %d bytes", uint64(math.MaxUint64))
		}
		entry.endBytes = cumulativeEndBytes

		fileContentsList = append(fileContentsList, entry)
	}

	// The previous pass yielded entries where contiguousCount is
	// either set to -1 (holes), 0 (sparse lists), or 1 (non-sparse
	// lists or chunks). Fix up the positive entries, so that they
	// actually refer to the next sparse entry.
	contiguousCount := 0
	for i := len(fileContentsList) - 1; i >= 0; i-- {
		if fileContentsList[i].contiguousCount > 0 {
			contiguousCount++
			fileContentsList[i].contiguousCount = contiguousCount
		} else {
			contiguousCount = 0
		}
	}
	return fileContentsList, nil
}
