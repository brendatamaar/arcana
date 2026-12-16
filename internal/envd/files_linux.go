package envd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/brendatamaar/arcana/internal/envd/envdpb"
	"github.com/brendatamaar/arcana/internal/helper/protocol"
	"github.com/brendatamaar/arcana/internal/pathutil"
)

// File operations run in child processes (this binary's file utilities) as the sandbox
// user, so a daemon running as root never opens a sandbox path itself and symlinks can
// only resolve inside the sandbox.

func (s *Server) filePath(value string) (string, error) {
	clean, err := pathutil.Clean(value, s.cfg.Roots)
	if err != nil {
		return "", status.Error(codes.InvalidArgument, "invalid path")
	}
	return clean, nil
}

func (s *Server) fileArgs(op, path string, extra ...string) []string {
	args := []string{op, "--path", path}
	for _, root := range s.cfg.Roots {
		args = append(args, "--root", root)
	}
	return append(args, extra...)
}

func (s *Server) maxBytes(requested uint64) (int64, error) {
	if requested == 0 {
		return s.cfg.MaxFileBytes, nil
	}
	if requested > uint64(s.cfg.MaxFileBytes) { // #nosec G115 -- MaxFileBytes is validated positive
		return 0, status.Error(codes.InvalidArgument, "max_bytes exceeds the daemon limit")
	}
	return int64(requested), nil // #nosec G115 -- requested <= MaxFileBytes, which is an int64
}

func (s *Server) acquireFileOp(ctx context.Context) (func(), error) {
	select {
	case s.fileOps <- struct{}{}:
		return func() { <-s.fileOps }, nil
	case <-ctx.Done():
		return nil, status.Error(codes.ResourceExhausted, "too many concurrent file operations")
	}
}

func fileError(exit int) error {
	if exit == 0 {
		return nil
	}
	return status.Error(FileCode(exit), "file operation failed")
}

// WriteFile receives a header then chunks and writes the file atomically.
func (s *Server) WriteFile(stream envdpb.Envd_WriteFileServer) error {
	first, err := stream.Recv()
	if err != nil || first.GetHeader() == nil {
		return status.Error(codes.InvalidArgument, "the first message must be a header")
	}
	path, err := s.filePath(first.GetHeader().GetPath())
	if err != nil {
		return err
	}
	limit, err := s.maxBytes(first.GetHeader().GetMaxBytes())
	if err != nil {
		return err
	}
	release, err := s.acquireFileOp(stream.Context())
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(stream.Context(), s.cfg.FileTimeout)
	defer cancel()
	// #nosec G204 -- re-running this binary's file utility with validated arguments
	cmd := exec.CommandContext(ctx, s.cfg.Self, s.childArgs(s.fileArgs("put", path, "--max-bytes", strconv.FormatInt(limit, 10)))...)
	cmd.Dir, cmd.Env, cmd.SysProcAttr = "/", []string{}, s.sysProc()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return status.Error(codes.Internal, "could not start the file writer")
	}
	// Ending its input without the end marker makes the writer discard the upload and exit. Only a
	// writer that does not do that within 5 seconds is killed.
	cmd.Cancel = stdin.Close
	cmd.WaitDelay = 5 * time.Second
	if err = cmd.Start(); err != nil {
		return status.Error(codes.Internal, "could not start the file writer")
	}
	total, streamErr := receiveFile(stream, &protocol.FrameWriter{Writer: stdin}, limit)
	if streamErr != nil {
		kill := time.AfterFunc(cmd.WaitDelay, func() { _ = cmd.Process.Kill() })
		defer kill.Stop()
	}
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if streamErr != nil {
		return streamErr
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return fileError(exitErr.ExitCode())
	}
	if waitErr != nil {
		return status.Error(codes.Internal, "file writer failed")
	}
	return stream.SendAndClose(&envdpb.WriteFileResponse{SizeBytes: uint64(total)}) // #nosec G115 -- never negative
}

// receiveFile forwards the chunks of an upload. Only a complete message with the right size, as the
// last message of the stream, makes it write the end marker.
func receiveFile(stream envdpb.Envd_WriteFileServer, frames *protocol.FrameWriter, limit int64) (int64, error) {
	var total int64
	for {
		message, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return 0, status.Error(codes.InvalidArgument, "the upload ended without a complete message")
		}
		if err != nil {
			return 0, err
		}
		if complete := message.GetComplete(); complete != nil {
			if complete.GetSizeBytes() != uint64(total) { // #nosec G115 -- never negative
				return 0, status.Error(codes.InvalidArgument, "the upload does not have the stated size")
			}
			if _, err = stream.Recv(); err != nil && !errors.Is(err, io.EOF) {
				return 0, err
			} else if err == nil {
				return 0, status.Error(codes.InvalidArgument, "the complete message must be the last one")
			}
			if err = frames.Finish(); err != nil {
				return 0, status.Error(codes.Internal, "file writer stopped early")
			}
			return total, nil
		}
		if message.GetHeader() != nil {
			return 0, status.Error(codes.InvalidArgument, "the header must be the first message only")
		}
		chunk := message.GetChunk()
		if len(chunk) > MaxChunkBytes {
			return 0, status.Error(codes.InvalidArgument, "chunk exceeds the maximum size")
		}
		if total += int64(len(chunk)); total > limit {
			return 0, status.Error(codes.ResourceExhausted, "file exceeds the size limit")
		}
		if _, err = frames.Write(chunk); err != nil {
			return 0, status.Error(codes.Internal, "file writer stopped early")
		}
	}
}

// ReadFile sends the size of the opened regular file, then exactly that many bytes.
func (s *Server) ReadFile(request *envdpb.ReadFileRequest, stream envdpb.Envd_ReadFileServer) error {
	path, err := s.filePath(request.GetPath())
	if err != nil {
		return err
	}
	limit, err := s.maxBytes(request.GetMaxBytes())
	if err != nil {
		return err
	}
	release, err := s.acquireFileOp(stream.Context())
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(stream.Context(), s.cfg.FileTimeout)
	defer cancel()
	// #nosec G204 -- re-running this binary's file utility with validated arguments
	cmd := exec.CommandContext(ctx, s.cfg.Self, s.childArgs(s.fileArgs("read", path, "--max-bytes", strconv.FormatInt(limit, 10)))...)
	cmd.Dir, cmd.Env, cmd.SysProcAttr = "/", []string{}, s.sysProc()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return status.Error(codes.Internal, "could not start the file reader")
	}
	if err = cmd.Start(); err != nil {
		return status.Error(codes.Internal, "could not start the file reader")
	}
	streamErr := s.relay(bufio.NewReaderSize(stdout, MaxChunkBytes), stream, limit)
	if streamErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if streamErr != nil && !errors.Is(streamErr, errNoHeader) {
		return streamErr
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return fileError(exitErr.ExitCode())
	}
	if waitErr != nil || streamErr != nil {
		return status.Error(codes.Internal, "file reader failed")
	}
	return nil
}

var errNoHeader = errors.New("reader produced no header")

func (s *Server) relay(reader *bufio.Reader, stream envdpb.Envd_ReadFileServer, limit int64) error {
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return errNoHeader
	}
	var header protocol.FileHeader
	if err = json.Unmarshal(line, &header); err != nil || header.SizeBytes < 0 || header.SizeBytes > limit {
		return status.Error(codes.Internal, "invalid file header")
	}
	if err = stream.Send(&envdpb.ReadFileResponse{Message: &envdpb.ReadFileResponse_SizeBytes{SizeBytes: uint64(header.SizeBytes)}}); err != nil {
		return err
	}
	buffer := make([]byte, MaxChunkBytes)
	for remaining := header.SizeBytes; remaining > 0; {
		n, readErr := reader.Read(buffer[:min(int64(len(buffer)), remaining)])
		if n > 0 {
			remaining -= int64(n)
			if err = stream.Send(&envdpb.ReadFileResponse{Message: &envdpb.ReadFileResponse_Chunk{Chunk: buffer[:n]}}); err != nil {
				return err
			}
		}
		if readErr != nil && remaining > 0 {
			return status.Error(codes.DataLoss, "file ended before its announced size")
		}
	}
	return nil
}

// ListFiles returns a bounded directory listing.
func (s *Server) ListFiles(ctx context.Context, request *envdpb.ListFilesRequest) (*envdpb.ListFilesResponse, error) {
	path, err := s.filePath(request.GetPath())
	if err != nil {
		return nil, err
	}
	depth := int(request.GetDepth())
	if depth == 0 {
		depth = 1
	}
	if depth < 1 || depth > 100 {
		return nil, status.Error(codes.InvalidArgument, "depth must be 1..100")
	}
	out, err := s.runFileOp(ctx, protocol.MaxListBytes, s.fileArgs("ls", path, "--depth", strconv.Itoa(depth)))
	if err != nil {
		return nil, err
	}
	var listing struct {
		Items []protocol.FileEntry `json:"items"`
	}
	if err = json.Unmarshal(out, &listing); err != nil || len(listing.Items) > protocol.MaxListEntries {
		return nil, status.Error(codes.Internal, "invalid directory listing")
	}
	response := &envdpb.ListFilesResponse{Items: make([]*envdpb.FileEntry, 0, len(listing.Items))}
	for _, item := range listing.Items {
		response.Items = append(response.Items, &envdpb.FileEntry{Name: item.Name, Path: item.Path, Type: item.Type, SizeBytes: item.SizeBytes, Mode: item.Mode, ModifiedUnixNanos: item.ModifiedAt.UnixNano()})
	}
	return response, nil
}

// RemoveFile deletes a path and reports the size observed before removal.
func (s *Server) RemoveFile(ctx context.Context, request *envdpb.RemoveFileRequest) (*envdpb.RemoveFileResponse, error) {
	path, err := s.filePath(request.GetPath())
	if err != nil {
		return nil, err
	}
	args := s.fileArgs("remove", path, "--metadata")
	if request.GetRecursive() {
		args = append(args, "--recursive")
	}
	out, err := s.runFileOp(ctx, 1024, args)
	if err != nil {
		return nil, err
	}
	var header protocol.FileHeader
	if err = json.Unmarshal(out, &header); err != nil {
		return nil, status.Error(codes.Internal, "invalid removal result")
	}
	return &envdpb.RemoveFileResponse{RemovedSizeBytes: header.SizeBytes}, nil
}

// MakeDirectory creates a directory and its parents.
func (s *Server) MakeDirectory(ctx context.Context, request *envdpb.MakeDirectoryRequest) (*envdpb.MakeDirectoryResponse, error) {
	path, err := s.filePath(request.GetPath())
	if err != nil {
		return nil, err
	}
	if _, err = s.runFileOp(ctx, 1024, s.fileArgs("mkdir", path)); err != nil {
		return nil, err
	}
	return &envdpb.MakeDirectoryResponse{}, nil
}

// runFileOp runs one bounded file utility and maps its exit code to a gRPC error.
func (s *Server) runFileOp(ctx context.Context, limit int64, args []string) ([]byte, error) {
	release, err := s.acquireFileOp(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, s.cfg.FileTimeout)
	defer cancel()
	out, exit, err := s.capture(ctx, nil, limit, args...)
	if err != nil {
		return nil, status.Error(codes.Internal, "file operation failed")
	}
	return out, fileError(exit)
}
