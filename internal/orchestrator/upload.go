package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/helper/protocol"
)

// uploadInput frames a request body for the helper. Any problem with the body ends the input without
// the end marker, and the helper then discards what it has.
type uploadInput struct {
	ctx    context.Context
	body   io.ReadCloser
	limit  int64
	frames protocol.FrameWriter
	buffer bytes.Buffer
	chunk  []byte
	total  int64
	err    error // set once the body has ended; io.EOF after the end marker
}

func newUploadInput(ctx context.Context, body io.ReadCloser, limit int64) *uploadInput {
	if body == nil {
		body = io.NopCloser(bytes.NewReader(nil))
	}
	u := &uploadInput{ctx: ctx, body: body, limit: limit, chunk: make([]byte, 32*1024)}
	u.frames.Writer = &u.buffer
	return u
}

func (u *uploadInput) Read(data []byte) (int, error) {
	for u.buffer.Len() == 0 {
		if u.err != nil {
			return 0, u.err
		}
		n, err := u.body.Read(u.chunk)
		u.total += int64(n)
		switch {
		case u.total > u.limit:
			err = ErrFileTooLarge
			n = 0
		case err == io.EOF && u.ctx.Err() != nil:
			err = u.ctx.Err()
		}
		_, _ = u.frames.Write(u.chunk[:n]) // into memory
		if err == io.EOF {
			_ = u.frames.Finish()
		}
		u.err = err
	}
	return u.buffer.Read(data)
}

func (u *uploadInput) Close() error { return u.body.Close() }

// upload runs a receiving helper command. saved is true once the helper has confirmed that it saved
// exactly what was sent, which can be the case even if the request failed afterwards.
func (s *Service) upload(ctx context.Context, p auth.Principal, id string, argv []string, body io.ReadCloser, limit int64) (size int64, saved bool, err error) {
	input := newUploadInput(ctx, body, limit)
	var output bytes.Buffer
	result, err := s.fileExec(ctx, p, id, argv, input, &output, 4096)
	if result.ID == "" {
		return 0, false, err // never started, so nothing read the input
	}
	if result.ExitCode == protocol.HelperUnknown {
		if s.cfg.Runtime.Driver == "firecracker" {
			return 0, false, ErrImageOutdated
		}
		return 0, false, ErrSandboxOutdated
	}
	var received struct {
		SizeBytes *int64 `json:"size_bytes"`
	}
	sent, inputErr := input.total, input.err // the input goroutine has ended
	saved = result.ExitCode == 0 && inputErr == io.EOF && json.Unmarshal(output.Bytes(), &received) == nil && received.SizeBytes != nil && *received.SizeBytes == sent
	switch {
	case errors.Is(inputErr, ErrFileTooLarge):
		return 0, false, ErrFileTooLarge
	case !saved && inputErr != io.EOF && errors.Is(err, context.Canceled) && !errors.Is(err, ErrRuntime):
		err = fmt.Errorf("%w: %w", ErrIncomplete, err) // the client stopped sending, but may still listen
	case err == nil && !saved:
		err = ErrRuntime
	}
	return sent, saved, err
}
