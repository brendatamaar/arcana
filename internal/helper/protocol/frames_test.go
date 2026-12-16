package protocol

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

func frames(t *testing.T, content []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := FrameWriter{Writer: &out}
	if n, err := w.Write(content); err != nil || n != len(content) {
		t.Fatal(n, err)
	}
	if err := w.Finish(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestFrames_RoundTripInAnyReadSize(t *testing.T) {
	for _, size := range []int{0, 1, MaxFrameBytes - 1, MaxFrameBytes, MaxFrameBytes + 1, 3 * MaxFrameBytes} {
		content := bytes.Repeat([]byte{0, 1, 0xff}, size/3+1)[:size]
		data := frames(t, content)
		for name, input := range map[string]io.Reader{"whole": bytes.NewReader(data), "byte by byte": iotest.OneByteReader(bytes.NewReader(data)), "data with EOF": iotest.DataErrReader(bytes.NewReader(data))} {
			r := &FrameReader{Reader: input, Limit: int64(size)} // exactly at the limit
			got, err := io.ReadAll(r)
			if err != nil || !bytes.Equal(got, content) || r.Total() != int64(size) {
				t.Fatalf("size %d, %s: %d bytes, %v", size, name, len(got), err)
			}
		}
	}
}

func TestFrames_EveryCutIsIncomplete(t *testing.T) {
	data := frames(t, []byte("some content"))
	for cut := range data {
		if _, err := io.ReadAll(&FrameReader{Reader: bytes.NewReader(data[:cut]), Limit: 100}); !errors.Is(err, ErrFrames) {
			t.Fatalf("cut after %d of %d bytes: %v", cut, len(data), err)
		}
	}
}

func TestFrames_RejectMalformedInput(t *testing.T) {
	marker := func(total byte) []byte { return []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, total} }
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	frame := []byte{0, 0, 0, 2, 'a', 'b'}
	for _, tc := range []struct {
		name  string
		input []byte
		want  error
	}{
		{"valid", join(frame, marker(2)), nil},
		{"total too small", join(frame, marker(1)), ErrFrames},
		{"total too large", join(frame, marker(3)), ErrFrames},
		{"byte after the marker", join(frame, marker(2), []byte{0}), ErrFrames},
		{"frame after the marker", join(frame, marker(2), frame, marker(4)), ErrFrames},
		{"second marker", join(frame, marker(2), marker(2)), ErrFrames},
		{"frame over the maximum", join([]byte{0, 1, 0, 1}, make([]byte, MaxFrameBytes+1)), ErrFrames},
		{"unframed content", []byte("plain file content"), ErrFrames},
		{"content over the limit", join(frame, frame, frame, marker(6)), ErrFrameLimit},
	} {
		r := &FrameReader{Reader: bytes.NewReader(tc.input), Limit: 4}
		if _, err := io.ReadAll(r); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s: got %v want %v", tc.name, err, tc.want)
		}
		if _, err := r.Read(make([]byte, 1)); tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s: a later read forgot the error: %v", tc.name, err)
		}
	}
}
