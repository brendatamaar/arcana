package protocol

import (
	"encoding/binary"
	"errors"
	"io"
)

// Uploads reach the helper as frames: a 4 byte big-endian length (1 to MaxFrameBytes) and that
// many bytes of content. The end marker is a zero length followed by the total content size in
// 8 bytes, and nothing may follow it. End of input alone never means that an upload is complete.
const (
	MaxFrameBytes  = 65536
	frameHeader    = 4
	frameSizeBytes = 8
)

var (
	// ErrFrames means that the upload is incomplete or malformed and must be discarded.
	ErrFrames = errors.New("upload is incomplete or malformed")
	// ErrFrameLimit means that the content exceeds the size limit.
	ErrFrameLimit = errors.New("upload exceeds its size limit")
)

// FrameWriter splits content into frames. Only Finish marks the upload as complete.
type FrameWriter struct {
	Writer io.Writer
	total  uint64
}

func (w *FrameWriter) Write(data []byte) (int, error) {
	written := 0
	for len(data) > 0 {
		n := min(len(data), MaxFrameBytes)
		if _, err := w.Writer.Write(binary.BigEndian.AppendUint32(nil, uint32(n))); err != nil { // #nosec G115 -- at most MaxFrameBytes
			return written, err
		}
		if _, err := w.Writer.Write(data[:n]); err != nil {
			return written, err
		}
		written += n
		w.total += uint64(n) // #nosec G115 -- positive
		data = data[n:]
	}
	return written, nil
}

// Finish writes the end marker.
func (w *FrameWriter) Finish() error {
	_, err := w.Writer.Write(binary.BigEndian.AppendUint64(make([]byte, frameHeader), w.total))
	return err
}

// FrameReader returns the content of framed input. It returns io.EOF only after a valid end marker
// that is followed by end of input. Every later read repeats the first error.
type FrameReader struct {
	Reader io.Reader
	Limit  int64 // of content, without frame overhead

	total  int64
	remain int
	err    error
}

// Total is the number of content bytes read so far.
func (r *FrameReader) Total() int64 { return r.total }

func (r *FrameReader) Read(data []byte) (int, error) {
	if len(data) == 0 || r.err != nil {
		return 0, r.err
	}
	if r.remain == 0 {
		if r.err = r.next(); r.err != nil {
			return 0, r.err
		}
	}
	n, err := r.Reader.Read(data[:min(len(data), r.remain)])
	r.remain -= n
	r.total += int64(n)
	if err != nil && (err != io.EOF || n == 0) {
		r.err = ErrFrames
	}
	return n, r.err
}

// next reads the header of the next frame, or the end marker and the end of input.
func (r *FrameReader) next() error {
	var header [frameHeader]byte
	if _, err := io.ReadFull(r.Reader, header[:]); err != nil {
		return ErrFrames
	}
	size := binary.BigEndian.Uint32(header[:])
	switch {
	case size > MaxFrameBytes:
		return ErrFrames
	case size > 0:
		if int64(size) > r.Limit-r.total {
			return ErrFrameLimit
		}
		r.remain = int(size)
		return nil
	}
	var total [frameSizeBytes + 1]byte // one more byte than the marker has
	n, err := io.ReadFull(r.Reader, total[:])
	if n != frameSizeBytes || err != io.ErrUnexpectedEOF || binary.BigEndian.Uint64(total[:]) != uint64(r.total) { // #nosec G115 -- never negative
		return ErrFrames
	}
	return io.EOF
}
