package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/brendatamaar/arcana/internal/audit"
	"github.com/brendatamaar/arcana/internal/helper/protocol"
	"github.com/brendatamaar/arcana/internal/runtime"
)

// receiver answers like the helper's put and unpack commands: it reads frames until its input ends
// and confirms the size only after a valid end marker.
type receiver struct {
	ctx    context.Context
	driver *helperFake
	gate   <-chan struct{}
	input  bytes.Buffer
	output bytes.Buffer
	ended  chan struct{}
}

func newReceiver(ctx context.Context, driver *helperFake, gate <-chan struct{}) *receiver {
	return &receiver{ctx: ctx, driver: driver, gate: gate, ended: make(chan struct{})}
}

func (r *receiver) Stdin() io.WriteCloser          { return r }
func (r *receiver) Stdout() io.Reader              { return receiverOutput{r} }
func (r *receiver) Stderr() io.Reader              { return bytes.NewReader(nil) }
func (r *receiver) Resize(uint16, uint16) error    { return nil }
func (r *receiver) Write(data []byte) (int, error) { return r.input.Write(data) }
func (r *receiver) Close() error {
	frames := &protocol.FrameReader{Reader: &r.input, Limit: math.MaxInt64}
	content, err := io.ReadAll(frames)
	r.driver.mu.Lock()
	defer r.driver.mu.Unlock()
	r.driver.received = content
	r.driver.code = r.driver.uploadCode
	if r.driver.code != 0 {
		close(r.ended)
		return nil
	}
	if err != nil {
		r.driver.code = protocol.FileIncomplete
	} else {
		_, _ = fmt.Fprintf(&r.output, `{"size_bytes":%d}`, int64(len(content))-r.driver.lost)
	}
	close(r.ended)
	return nil
}

func (r *receiver) Wait(ctx context.Context) (runtime.ExitInfo, error) {
	select {
	case <-r.ended:
	case <-ctx.Done():
		return runtime.ExitInfo{}, ctx.Err()
	}
	if r.gate != nil {
		<-r.gate
	}
	r.driver.mu.Lock()
	defer r.driver.mu.Unlock()
	return runtime.ExitInfo{ExitCode: protocol.TransportExit(r.driver.code)}, nil
}

type receiverOutput struct{ *receiver }

func (r receiverOutput) Read(data []byte) (int, error) {
	select {
	case <-r.ended:
		return r.output.Read(data)
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	}
}

// failingBody delivers some bytes and then breaks off, as net/http does for a lost client.
func failingBody(data string) io.ReadCloser {
	return io.NopCloser(io.MultiReader(strings.NewReader(data), iotest.ErrReader(io.ErrUnexpectedEOF)))
}

func TestUploadInput_MarksOnlyCleanUploadsComplete(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	body := func(data string) io.ReadCloser { return io.NopCloser(strings.NewReader(data)) }
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		body    io.ReadCloser
		content string
		want    error
	}{
		{"complete", context.Background(), body("abc"), "abc", nil},
		{"exactly at the limit", context.Background(), body("abcdefgh"), "abcdefgh", nil},
		{"empty", context.Background(), body(""), "", nil},
		{"no body", context.Background(), nil, "", nil},
		{"one byte over the limit", context.Background(), body("abcdefghi"), "", ErrFileTooLarge},
		{"broken off", context.Background(), failingBody("abc"), "abc", io.ErrUnexpectedEOF},
		{"broken off exactly at the limit", context.Background(), failingBody("abcdefgh"), "abcdefgh", io.ErrUnexpectedEOF},
		{"cancelled at the end", cancelled, body("abc"), "abc", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent, err := io.ReadAll(newUploadInput(tc.ctx, tc.body, 8))
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
			content, frameErr := io.ReadAll(&protocol.FrameReader{Reader: bytes.NewReader(sent), Limit: 8})
			if string(content) != tc.content || (frameErr == nil) != (tc.want == nil) {
				t.Fatalf("helper would see %q, %v", content, frameErr)
			}
		})
	}
}

func TestUpload_SuccessAndAuditNeedTheConfirmedSize(t *testing.T) {
	for _, op := range []string{"file", "archive"} {
		for _, tc := range []struct {
			name   string
			body   io.ReadCloser
			code   int
			lost   int64
			driver string
			want   error
		}{
			{"complete", io.NopCloser(strings.NewReader("new")), 0, 0, "docker", nil},
			{"broken off", failingBody("ne"), 0, 0, "docker", ErrIncomplete},
			{"helper saved another size", io.NopCloser(strings.NewReader("new")), 0, 1, "docker", ErrRuntime},
			{"helper failed", io.NopCloser(strings.NewReader("new")), protocol.FileDenied, 0, "docker", ErrFileDenied},
			{"old helper", io.NopCloser(strings.NewReader("new")), protocol.HelperUnknown, 0, "docker", ErrSandboxOutdated},
			{"old image", io.NopCloser(strings.NewReader("new")), protocol.HelperUnknown, 0, "firecracker", ErrImageOutdated},
		} {
			t.Run(op+" "+tc.name, func(t *testing.T) {
				s, d, p, _, row, _ := execFixture(t)
				s.cfg.Runtime.Driver = tc.driver
				backend := &memAudit{}
				writer, err := audit.New(backend, audit.SystemClock{}, 30, 16, nil)
				if err != nil {
					t.Fatal(err)
				}
				s.audit = writer
				upload, action := s.WriteFile, "file.written"
				if op == "archive" {
					upload, action = s.UploadArchive, "archive.uploaded"
				}
				d.uploadCode, d.lost = tc.code, tc.lost
				if err = upload(context.Background(), p, row.ID, "/workspace/a", tc.body); !errors.Is(err, tc.want) {
					t.Fatalf("got %v want %v", err, tc.want)
				}
				if tc.driver == "docker" && errors.Is(err, ErrImageOutdated) {
					t.Fatal("Docker sandboxes have no image to rebuild")
				}
				if err = writer.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
				saved := 0
				for _, event := range backend.events {
					if event.Action == action {
						saved++
					}
				}
				if (saved == 1) != (tc.want == nil) {
					t.Fatalf("%d %s events", saved, action)
				}
			})
		}
	}
}
