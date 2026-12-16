package fake

import (
	"context"
	"fmt"
	"io"
	"math"

	"github.com/brendatamaar/arcana/internal/helper/protocol"
	"github.com/brendatamaar/arcana/internal/runtime"
)

// Upload is an exec session that answers like the helper's put and unpack commands under
// supervision: it confirms the size of framed input, and fails without a valid end marker.
type Upload struct {
	ctx    context.Context
	input  *io.PipeWriter
	output *io.PipeReader
	done   chan struct{}
	exit   int // set before done is closed
}

// NewUpload starts a session that lives until its input ends or ctx is cancelled.
func NewUpload(ctx context.Context) *Upload {
	input, stdin := io.Pipe()
	stdout, output := io.Pipe()
	u := &Upload{ctx: ctx, input: stdin, output: stdout, done: make(chan struct{})}
	stop := context.AfterFunc(ctx, func() {
		_ = input.CloseWithError(ctx.Err())
		_ = output.CloseWithError(ctx.Err())
	})
	go func() {
		defer close(u.done)
		defer stop()
		size, err := io.Copy(io.Discard, &protocol.FrameReader{Reader: input, Limit: math.MaxInt64})
		if err != nil {
			u.exit = protocol.TransportExit(protocol.FileIncomplete)
		} else {
			_, _ = fmt.Fprintf(output, `{"size_bytes":%d}`, size)
		}
		_ = input.Close()
		_ = output.Close()
	}()
	return u
}

// Stdin accepts the framed upload.
func (u *Upload) Stdin() io.WriteCloser { return u.input }

// Stdout returns the confirmed size.
func (u *Upload) Stdout() io.Reader { return u.output }

// Stderr is always empty.
func (u *Upload) Stderr() io.Reader { return eof{} }

// Resize does nothing.
func (u *Upload) Resize(uint16, uint16) error { return nil }

// Wait returns once the input has ended.
func (u *Upload) Wait(ctx context.Context) (runtime.ExitInfo, error) {
	select {
	case <-u.done:
		return runtime.ExitInfo{ExitCode: u.exit}, u.ctx.Err()
	case <-ctx.Done():
		return runtime.ExitInfo{}, ctx.Err()
	}
}

type eof struct{}

func (eof) Read([]byte) (int, error) { return 0, io.EOF }
