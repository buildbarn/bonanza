package filesystem

import (
	"bonanza.build/pkg/model/chunking"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// DirectoryCreationParameters contains parameters such as encoders, and
// maximum object sizes that need to be considered when creating Merkle
// trees of directories.
type DirectoryCreationParameters struct {
	*DirectoryAccessParameters
	referenceFormat       object.ReferenceFormat
	directoriesParameters chunking.Parameters
}

// NewDirectoryCreationParameters validates the directory creation parameters
// and converts them to their native representation.
func NewDirectoryCreationParameters(m model_filesystem_pb.DirectoryCreationParametersView, referenceFormat object.ReferenceFormat, binaryEncoderFactory model_encoding.BinaryEncoderFactory) (*DirectoryCreationParameters, error) {
	if !m.IsSet() {
		return nil, status.Error(codes.InvalidArgument, "No directory creation parameters provided")
	}

	accessParameters, err := NewDirectoryAccessParameters(m.GetAccess(), referenceFormat, binaryEncoderFactory)
	if err != nil {
		return nil, err
	}

	directoriesParameters, err := chunking.NewParametersFromView(m.GetDirectoriesParameters(), referenceFormat)
	if err != nil {
		return nil, util.StatusWrap(err, "Invalid directories parameters")
	}

	return &DirectoryCreationParameters{
		DirectoryAccessParameters: accessParameters,
		referenceFormat:           referenceFormat,
		directoriesParameters:     directoriesParameters,
	}, nil
}
