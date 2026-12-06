package analysis_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"math/rand"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	model_analysis "bonanza.build/pkg/model/analysis"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	model_fetch_pb "bonanza.build/pkg/proto/model/fetch"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/buildbarn/go-cdc"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
	"github.com/ulikunitz/xz"

	"go.uber.org/mock/gomock"
)

// testArchiveEntry is an entry that is written into an archive that is
// constructed by newTestTarball() or newTestZIPArchive().
type testArchiveEntry struct {
	name     string
	typeflag byte
	mode     int64
	body     string
	linkname string
}

func newTestTarball(t *testing.T, newCompressor func(io.Writer) io.WriteCloser, entries []testArchiveEntry) []byte {
	var b bytes.Buffer
	compressor := newCompressor(&b)
	tarWriter := tar.NewWriter(compressor)
	for _, entry := range entries {
		require.NoError(t, tarWriter.WriteHeader(&tar.Header{
			Name:     entry.name,
			Typeflag: entry.typeflag,
			Mode:     entry.mode,
			Size:     int64(len(entry.body)),
			Linkname: entry.linkname,
		}))
		_, err := tarWriter.Write([]byte(entry.body))
		require.NoError(t, err)
	}
	require.NoError(t, tarWriter.Close())
	require.NoError(t, compressor.Close())
	return b.Bytes()
}

func newGzipCompressor(w io.Writer) io.WriteCloser {
	return gzip.NewWriter(w)
}

type nopWriteCloser struct {
	io.Writer
}

func (nopWriteCloser) Close() error {
	return nil
}

func newNopCompressor(w io.Writer) io.WriteCloser {
	return nopWriteCloser{Writer: w}
}

func newZstdCompressor(w io.Writer) io.WriteCloser {
	return util.Must(zstd.NewWriter(w))
}

func newXZCompressor(w io.Writer) io.WriteCloser {
	return util.Must(xz.NewWriter(w))
}

func newTestZIPArchive(t *testing.T, entries []testArchiveEntry) []byte {
	var b bytes.Buffer
	zipWriter := zip.NewWriter(&b)
	for _, entry := range entries {
		w, err := zipWriter.Create(entry.name)
		require.NoError(t, err)
		_, err = w.Write([]byte(entry.body))
		require.NoError(t, err)
	}
	require.NoError(t, zipWriter.Close())
	return b.Bytes()
}

// testRandomData returns a deterministic sequence of bytes that cannot
// be compressed. This can be used to create archives that are large
// enough to cause progress to be reported.
func testRandomData(sizeBytes int) string {
	data := make([]byte, sizeBytes)
	rand.New(rand.NewSource(1)).Read(data)
	return string(data)
}

func testFetchOptions() *model_analysis_pb.HttpFetchOptionsBuilder {
	return (&model_analysis_pb.HttpFetchOptionsBuilder{}).SetTarget(
		(&model_fetch_pb.TargetBuilder{}).SetUrls(protorecord.BuildRepeatedString("https://example.com/archive")).Build(),
	)
}

// archiveContentsResult contains the outcome of calling
// ComputeArchiveContentsValue().
type archiveContentsResult struct {
	value    model_analysis.PatchedArchiveContentsValue[model_core.CreatedObjectTree]
	err      error
	progress []model_analysis_pb.ArchiveContents_ProgressView
}

// computeArchiveContents calls ComputeArchiveContentsValue() for the
// provided archive.
func (bct *baseComputerTester) computeArchiveContents(ctx context.Context, t *testing.T, ctrl *gomock.Controller, format model_analysis_pb.ArchiveContents_Key_Format, archive []byte, renamedFiles ...protorecord.Built[model_analysis_pb.ArchiveContents_Key_RenamedFileView]) archiveContentsResult {
	capturer := createdObjectTreeCapturer{}
	fileCreationParameters := bct.newFileCreationParameters()
	archiveContents, err := model_filesystem.CreateFileMerkleTree(
		ctx,
		fileCreationParameters,
		cdc.NewBytesPeeker(archive),
		model_filesystem.NewSimpleFileMerkleTreeCapturer[model_core.CreatedObjectTree](capturer),
	)
	require.NoError(t, err)
	archiveContentsMessage := model_core.Unpatch(capturer, archiveContents).Decay()

	e := NewMockArchiveContentsEnvironmentForTesting(ctrl)
	e.EXPECT().GetFileAccessParametersObject(
		eqKey(&model_analysis_pb.FileAccessParameters_KeyBuilder{}),
	).Return(bct.newFileReader(), true)
	e.EXPECT().GetDirectoryCreationParametersObject(
		eqKey(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{}),
	).Return(bct.newDirectoryCreationParameters(), true)
	e.EXPECT().GetFileCreationParametersObject(
		eqKey(&model_analysis_pb.FileCreationParameters_KeyBuilder{}),
	).Return(fileCreationParameters, true)
	e.EXPECT().CaptureCreatedObject(gomock.Any(), gomock.Any()).
		DoAndReturn(capturer.CaptureCreatedObject).AnyTimes()
	e.EXPECT().CaptureExistingObject(gomock.Any()).
		DoAndReturn(capturer.CaptureExistingObject).AnyTimes()
	e.EXPECT().ReferenceObject(gomock.Any()).
		DoAndReturn(capturer.ReferenceObject).AnyTimes()

	var result archiveContentsResult
	e.EXPECT().ReportArchiveContentsProgress(gomock.Any()).
		Do(func(progress *model_analysis_pb.ArchiveContents_ProgressBuilder) {
			data := util.Must(protorecord.Marshal(progress.Build()))
			view, err := protorecord.Parse[model_analysis_pb.ArchiveContents_ProgressView](data, protorecord.UnknownLinkTableSize)
			require.NoError(t, err)
			result.progress = append(result.progress, view)
		}).AnyTimes()

	result.value, result.err = bct.computer.ComputeArchiveContentsValue(
		ctx,
		testMessageBuilderView[model_analysis_pb.ArchiveContents_KeyView](model_core.Nested(archiveContentsMessage, (&model_analysis_pb.ArchiveContents_KeyBuilder{}).
			SetArchive(protorecordtest.EmbedWithSameLinks(archiveContentsMessage.Message)).
			SetFormat(format).
			SetRenameFiles(protorecord.BuildRepeatedMessage(renamedFiles...)))),
		e,
	)
	return result
}

// readArchiveContents flattens the directory hierarchy returned by
// ComputeArchiveContentsValue(), so that it can be compared against
// expected contents. Directories are suffixed with "/". Files map to
// "file:" or "executable:", followed by their contents. Symbolic links
// map to "symlink:", followed by their target.
func (bct *baseComputerTester) readArchiveContents(ctx context.Context, t *testing.T, value model_analysis.PatchedArchiveContentsValue[model_core.CreatedObjectTree]) map[string]string {
	m := model_core.Unpatch(createdObjectTreeCapturer{}, model_core.BuildPatched(value)).Decay()

	directoryReader := model_parser.LookupParsedObjectReader(
		bct.parsedObjectPoolIngester,
		model_parser.NewProtoObjectParser[model_core.CreatedObjectTree, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]](),
	)
	fileReader := bct.newFileReader()
	contents := map[string]string{}

	var walk func(prefix string, directory model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], model_core.CreatedObjectTree])
	walk = func(prefix string, directory model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], model_core.CreatedObjectTree]) {
		var errIter error
		for node := range model_filesystem.DirectoryAllNodes(ctx, directoryReader, directory, &errIter) {
			name := prefix + node.Message.GetName()
			switch node.Message.WhichKind() {
			case model_filesystem_pb.DirectoryLeaf_Node_Directory_case:
				contents[name+"/"] = "directory"
			case model_filesystem_pb.DirectoryLeaf_Node_File_case:
				file := node.Message.GetFile()
				entry, err := model_filesystem.NewFileContentsEntry(model_core.Nested(node, file.GetContents()))
				require.NoError(t, err)
				data, err := fileReader.FileReadAll(ctx, entry, 1<<30)
				require.NoError(t, err)
				if file.GetIsExecutable() {
					contents[name] = "executable:" + string(data)
				} else {
					contents[name] = "file:" + string(data)
				}
			case model_filesystem_pb.DirectoryLeaf_Node_Symlink_case:
				contents[name] = "symlink:" + node.Message.GetSymlink().GetTarget()
			default:
				t.Fatalf("Unknown kind of node %#v", name)
			}
		}
		require.NoError(t, errIter)

		for node, childDirectory := range model_filesystem.DirectoryAllChildren(ctx, directoryReader, directory, &errIter) {
			walk(prefix+node.Message.GetName()+"/", childDirectory)
		}
		require.NoError(t, errIter)
	}

	rootDirectory, err := model_filesystem.DirectoryDereference(ctx, directoryReader, model_core.Nested(m, m.Message.GetContents()))
	require.NoError(t, err)
	walk("", rootDirectory)
	return contents
}

func TestHTTPArchiveContents(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	t.Run("MissingDependencies", func(t *testing.T) {
		// If the archive has not been downloaded yet, the
		// evaluation function should request it.
		e := NewMockHTTPArchiveContentsEnvironmentForTesting(ctrl)
		e.EXPECT().GetHTTPFileContentsValue(
			eqKey((&model_analysis_pb.HttpFileContents_KeyBuilder{}).SetFetchOptions(testFetchOptions().Build())),
		).Return(model_core.Message[model_analysis_pb.HttpFileContents_ValueView, model_core.CreatedObjectTree]{})

		_, err := bct.computer.ComputeHTTPArchiveContentsValue(
			ctx,
			testBuilderView[model_analysis_pb.HttpArchiveContents_KeyView]((&model_analysis_pb.HttpArchiveContents_KeyBuilder{}).SetFetchOptions(testFetchOptions().Build()).SetFormat(model_analysis_pb.ArchiveContents_Key_TAR_GZ)),
			e,
		)
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})

	t.Run("FileDoesNotExist", func(t *testing.T) {
		// If the server returned a non-200 status code, there is
		// no archive to extract.
		e := NewMockHTTPArchiveContentsEnvironmentForTesting(ctrl)
		e.EXPECT().GetHTTPFileContentsValue(gomock.Any()).
			Return(testMessageBuilderView[model_analysis_pb.HttpFileContents_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](&model_analysis_pb.HttpFileContents_ValueBuilder{})))

		_, err := bct.computer.ComputeHTTPArchiveContentsValue(
			ctx,
			testBuilderView[model_analysis_pb.HttpArchiveContents_KeyView]((&model_analysis_pb.HttpArchiveContents_KeyBuilder{}).SetFetchOptions(testFetchOptions().Build()).SetFormat(model_analysis_pb.ArchiveContents_Key_TAR_GZ)),
			e,
		)
		require.EqualError(t, err, "file does not exist")
	})

	// computeHTTPArchiveContents calls
	// ComputeHTTPArchiveContentsValue(), letting HttpFileContents
	// return an archive and ArchiveContents return the result of
	// extracting it.
	computeHTTPArchiveContents := func(t *testing.T, archive []byte) (model_analysis.PatchedHTTPArchiveContentsValue[model_core.CreatedObjectTree], error) {
		archiveContents := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_TAR_GZ, archive)
		require.NoError(t, archiveContents.err)
		archiveContentsValue := model_core.Unpatch(createdObjectTreeCapturer{}, model_core.BuildPatched(archiveContents.value)).Decay()

		capturer := createdObjectTreeCapturer{}
		e := NewMockHTTPArchiveContentsEnvironmentForTesting(ctrl)
		e.EXPECT().GetHTTPFileContentsValue(gomock.Any()).
			Return(testMessageBuilderView[model_analysis_pb.HttpFileContents_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](
				(&model_analysis_pb.HttpFileContents_ValueBuilder{}).
					SetExists((&model_fetch_pb.Result_SuccessBuilder{}).
						SetSha256([]byte{1, 2, 3}).Build()),
			)))
		e.EXPECT().GetArchiveContentsValue(gomock.Any()).Return(archiveContentsValue)
		e.EXPECT().CaptureExistingObject(gomock.Any()).
			DoAndReturn(capturer.CaptureExistingObject).AnyTimes()

		return bct.computer.ComputeHTTPArchiveContentsValue(
			ctx,
			testBuilderView[model_analysis_pb.HttpArchiveContents_KeyView]((&model_analysis_pb.HttpArchiveContents_KeyBuilder{}).SetFetchOptions(testFetchOptions().Build()).SetFormat(model_analysis_pb.ArchiveContents_Key_TAR_GZ)),
			e,
		)
	}

	t.Run("Success", func(t *testing.T) {
		value, err := computeHTTPArchiveContents(t, newTestTarball(t, newGzipCompressor, []testArchiveEntry{
			{name: "file.txt", typeflag: tar.TypeReg, body: "Hello"},
		}))
		require.NoError(t, err)
		m := model_core.Unpatch(createdObjectTreeCapturer{}, model_core.BuildPatched(value)).Decay()
		require.Equal(t, []byte{1, 2, 3}, m.Message.GetExists().GetSha256())
		require.True(t, m.Message.GetExists().GetContents().IsSet())
	})

	t.Run("SymlinkEscapesArchive", func(t *testing.T) {
		// Such archives can be extracted using
		// repository_ctx.extract(), but not by
		// HttpArchiveContents.
		_, err := computeHTTPArchiveContents(t, newTestTarball(t, newGzipCompressor, []testArchiveEntry{
			{name: "link", typeflag: tar.TypeSymlink, linkname: "../outside"},
		}))
		require.EqualError(t, err, "archive contains one or more symbolic links that potentially escape the archive's root directory")
	})
}

func TestArchiveContents(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	t.Run("UnknownFormat", func(t *testing.T) {
		result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_UNKNOWN, []byte("Hello"))
		require.EqualError(t, result.err, "unknown archive format")
	})

	// Entries of a tarball that exercise all supported file types.
	tarballEntries := []testArchiveEntry{
		{name: "dir/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "dir/file.txt", typeflag: tar.TypeReg, mode: 0o644, body: "Hello"},
		{name: "dir/tool.sh", typeflag: tar.TypeReg, mode: 0o755, body: "#!/bin/sh"},
		{name: "dir/empty", typeflag: tar.TypeReg, mode: 0o644},
		{name: "dir/link", typeflag: tar.TypeSymlink, linkname: "file.txt"},
		// Parent directories of files don't need to be
		// present in the archive explicitly.
		{name: "implicit/nested/file.txt", typeflag: tar.TypeReg, mode: 0o644, body: "Nested"},
		// Hard links share the contents and permissions of
		// a file extracted previously.
		{name: "hardlink", typeflag: tar.TypeLink, linkname: "dir/tool.sh"},
	}
	expectedTarballContents := map[string]string{
		"dir/":                     "directory",
		"dir/empty":                "file:",
		"dir/file.txt":             "file:Hello",
		"dir/link":                 "symlink:file.txt",
		"dir/tool.sh":              "executable:#!/bin/sh",
		"hardlink":                 "executable:#!/bin/sh",
		"implicit/":                "directory",
		"implicit/nested/":         "directory",
		"implicit/nested/file.txt": "file:Nested",
	}

	t.Run("TarGz", func(t *testing.T) {
		archive := newTestTarball(t, newGzipCompressor, tarballEntries)
		result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_TAR_GZ, archive)
		require.NoError(t, result.err)
		require.Equal(t, expectedTarballContents, bct.readArchiveContents(ctx, t, result.value))
	})

	t.Run("TarXz", func(t *testing.T) {
		archive := newTestTarball(t, newXZCompressor, tarballEntries)
		result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_TAR_XZ, archive)
		require.NoError(t, result.err)
		require.Equal(t, expectedTarballContents, bct.readArchiveContents(ctx, t, result.value))
	})

	t.Run("Tar", func(t *testing.T) {
		archive := newTestTarball(t, newNopCompressor, tarballEntries)
		result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_TAR, archive)
		require.NoError(t, result.err)
		require.Equal(t, expectedTarballContents, bct.readArchiveContents(ctx, t, result.value))
	})

	t.Run("TarBz2", func(t *testing.T) {
		// The Go standard library cannot create bzip2 compressed
		// data. Use a tarball containing tarballEntries that was
		// generated using Python's tarfile and bz2 modules.
		archive, err := base64.StdEncoding.DecodeString(
			"QlpoOTFBWSZTWbfnPGgAARPfgMvAaAH/gABBBsR/b95gDMgwANjbEKNBoNAAAAAD" +
				"QCFHqeiaEyaaYJ+ojJkNGmRgIpRGKP1ExMI9EYT1NGnpqGNL7iw//onyZXTC0hTZ" +
				"bOoYPFAGuur0PUuWfWRGYA0GvBMVQskkqkCsAV9LTk4vaM8Gq6Y9wkIklgUDhvss" +
				"48SkF0wsVRBEEcJnVPNJEMDM0MkHoJqWHdZGwAcfFilkBLbpBoQGUR7WYoGHhQ+X" +
				"nrFgJ2NKkQe7H4pxN0QLwE64bBCPhlIipooJIASgzHU6rhGOhT2XwL2jOhhKHHen" +
				"K3GG9AO4u5IpwoSFvznjQA==",
		)
		require.NoError(t, err)
		result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_TAR_BZ2, archive)
		require.NoError(t, result.err)
		require.Equal(t, expectedTarballContents, bct.readArchiveContents(ctx, t, result.value))
	})

	t.Run("TarZst", func(t *testing.T) {
		archive := newTestTarball(t, newZstdCompressor, tarballEntries)
		result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_TAR_ZST, archive)
		require.NoError(t, result.err)
		require.Equal(t, expectedTarballContents, bct.readArchiveContents(ctx, t, result.value))
	})

	t.Run("Zip", func(t *testing.T) {
		// ZIP archives don't store permissions in a portable
		// way, meaning that all files are made executable.
		archive := newTestZIPArchive(t, []testArchiveEntry{
			{name: "dir/"},
			{name: "dir/file.txt", body: "Hello"},
			{name: "dir/empty"},
			{name: "implicit/nested/file.txt", body: "Nested"},
		})
		result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_ZIP, archive)
		require.NoError(t, result.err)
		require.Equal(t, map[string]string{
			"dir/":                     "directory",
			"dir/empty":                "executable:",
			"dir/file.txt":             "executable:Hello",
			"implicit/":                "directory",
			"implicit/nested/":         "directory",
			"implicit/nested/file.txt": "executable:Nested",
		}, bct.readArchiveContents(ctx, t, result.value))
	})

	t.Run("RenameFiles", func(t *testing.T) {
		archive := newTestTarball(t, newGzipCompressor, []testArchiveEntry{
			{name: "a/File.txt", typeflag: tar.TypeReg, body: "Upper"},
			{name: "a/file.txt", typeflag: tar.TypeReg, body: "Lower"},
		})
		result := bct.computeArchiveContents(
			ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_TAR_GZ, archive,
			(&model_analysis_pb.ArchiveContents_Key_RenamedFileBuilder{}).SetFrom("a/File.txt").SetTo("b/upper.txt").Build(),
		)
		require.NoError(t, result.err)
		require.Equal(t, map[string]string{
			"a/":          "directory",
			"a/file.txt":  "file:Lower",
			"b/":          "directory",
			"b/upper.txt": "file:Upper",
		}, bct.readArchiveContents(ctx, t, result.value))
	})

	t.Run("InvalidArchives", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			entries []testArchiveEntry
			err     string
		}{
			{
				name: "PathEscapesArchive",
				entries: []testArchiveEntry{
					{name: "../file.txt", typeflag: tar.TypeReg, body: "Hello"},
				},
				err: "invalid path \"../file.txt\": path resolves to a location outside the build directory",
			},
			{
				name: "DuplicateFile",
				entries: []testArchiveEntry{
					{name: "file.txt", typeflag: tar.TypeReg, body: "Hello"},
					{name: "file.txt", typeflag: tar.TypeReg, body: "Hello"},
				},
				err: "invalid path \"file.txt\": path resolves to an already existing file",
			},
			{
				name: "HardLinkToNonExistentFile",
				entries: []testArchiveEntry{
					{name: "hardlink", typeflag: tar.TypeLink, linkname: "file.txt"},
				},
				err: "invalid hard link target \"file.txt\": path does not resolve to a previously extracted regular file",
			},
			{
				name: "HardLinkToDirectory",
				entries: []testArchiveEntry{
					{name: "dir/", typeflag: tar.TypeDir},
					{name: "hardlink", typeflag: tar.TypeLink, linkname: "dir"},
				},
				err: "invalid hard link target \"dir\": path does not resolve to a previously extracted regular file",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				archive := newTestTarball(t, newGzipCompressor, tc.entries)
				result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_TAR_GZ, archive)
				require.EqualError(t, result.err, tc.err)
			})
		}
	})

	t.Run("Progress", func(t *testing.T) {
		// requireProgress checks that progress messages report
		// an increasing number of bytes, starting at zero.
		requireProgress := func(t *testing.T, progress []model_analysis_pb.ArchiveContents_ProgressView, totalBytes uint64) []uint64 {
			var current []uint64
			for i, p := range progress {
				require.Equal(t, totalBytes, p.GetExtracted().GetTotal())
				require.Equal(t, model_evaluation_pb.ProgressCounter_BYTES, p.GetExtracted().GetUnit())
				require.LessOrEqual(t, p.GetExtracted().GetCurrent(), totalBytes)
				if i > 0 {
					require.Greater(t, p.GetExtracted().GetCurrent(), current[i-1])
				}
				current = append(current, p.GetExtracted().GetCurrent())
			}
			return current
		}

		t.Run("Tarball", func(t *testing.T) {
			// Progress of tarballs is based on the number
			// of compressed bytes read. As random data
			// can't be compressed, progress should be
			// reported for every mebibyte.
			archive := newTestTarball(t, newGzipCompressor, []testArchiveEntry{
				{name: "random", typeflag: tar.TypeReg, body: testRandomData(3 << 20)},
			})
			result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_TAR_GZ, archive)
			require.NoError(t, result.err)

			current := requireProgress(t, result.progress, uint64(len(archive)))
			require.Len(t, current, 4)
			require.Equal(t, uint64(0), current[0])
		})

		t.Run("Zip", func(t *testing.T) {
			// Progress of ZIP archives is based on the
			// compressed size of the files extracted.
			archive := newTestZIPArchive(t, []testArchiveEntry{
				{name: "small", body: "Hello"},
				{name: "random", body: testRandomData(2 << 20)},
			})
			result := bct.computeArchiveContents(ctx, t, ctrl, model_analysis_pb.ArchiveContents_Key_ZIP, archive)
			require.NoError(t, result.err)

			zipReader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
			require.NoError(t, err)
			var compressedSizeBytes uint64
			for _, file := range zipReader.File {
				compressedSizeBytes += file.CompressedSize64
			}
			require.Equal(t, []uint64{0, compressedSizeBytes}, requireProgress(t, result.progress, compressedSizeBytes))
		})
	})
}
