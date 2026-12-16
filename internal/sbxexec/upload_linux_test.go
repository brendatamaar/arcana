package sbxexec

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/helper/protocol"
)

func framed(content []byte) io.Reader {
	var out bytes.Buffer
	w := protocol.FrameWriter{Writer: &out}
	_, _ = w.Write(content)
	_ = w.Finish()
	return &out
}

// entries lists a directory, hidden names included.
func entries(t *testing.T, directory string) string {
	t.Helper()
	items, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	names := ""
	for _, item := range items {
		names += item.Name() + " "
	}
	return names
}

func TestPut_AnythingButACompleteUploadKeepsTheOldFile(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	whole, _ := io.ReadAll(framed([]byte("new content")))
	put := func(input []byte) int {
		if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, err := fileCommand([]string{"put", "--root", root, "--path", target, "--max-bytes", "11"}, bytes.NewReader(input), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	content := func() string {
		data, err := os.ReadFile(target) // #nosec G304 -- owned test fixture
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for cut := range whole {
		if code := put(whole[:cut]); code != protocol.FileIncomplete || content() != "old" || entries(t, root) != "target " {
			t.Fatalf("cut after %d bytes: exit %d, content %q, directory %s", cut, code, content(), entries(t, root))
		}
	}
	if code := put(append(bytes.Clone(whole), 'x')); code != protocol.FileIncomplete || content() != "old" {
		t.Fatalf("extra byte: exit %d, content %q", code, content())
	}
	if code := put(whole); code != 0 || content() != "new content" || entries(t, root) != "target " {
		t.Fatalf("complete upload: exit %d, content %q", code, content())
	}
	empty, _ := io.ReadAll(framed(nil))
	if code := put(empty); code != 0 || content() != "" {
		t.Fatalf("empty file: exit %d, content %q", code, content())
	}
}

func archive(t *testing.T, names ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 4}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte("data"))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestUnpack_FailsWithoutTheEndMarkerEvenIfTarSucceeds(t *testing.T) {
	whole, _ := io.ReadAll(framed(archive(t, "a", "b")))
	unpack := func(input []byte) (int, string, string) {
		root := t.TempDir()
		var output bytes.Buffer
		code, err := fileCommand([]string{"unpack", "--root", root, "--path", root, "--max-bytes", "100000"}, bytes.NewReader(input), &output)
		if err != nil {
			t.Fatal(err)
		}
		return code, entries(t, root), output.String()
	}
	size := len(archive(t, "a", "b"))
	if code, names, output := unpack(whole); code != 0 || names != "a b " || output != fmt.Sprintf("{\"size_bytes\":%d}\n", size) {
		t.Fatalf("complete: exit %d, %s, %q", code, names, output)
	}
	// All content arrived and tar extracted everything; only the marker is missing.
	if code, names, output := unpack(whole[:4+size]); code != protocol.FileIncomplete || names != "a b " || output != "" {
		t.Fatalf("no marker: exit %d, %s, %q", code, names, output)
	}
	if code, _, _ := unpack(append(bytes.Clone(whole), 'x')); code != protocol.FileIncomplete {
		t.Fatalf("extra byte: exit %d", code)
	}
	broken, _ := io.ReadAll(framed(archive(t, "a")[:40]))
	if code, _, _ := unpack(broken); code != protocol.FileInvalid {
		t.Fatalf("complete upload of a broken archive: exit %d", code)
	}
}

// TestHelperProcess is the real helper command line, run as a child process.
func TestHelperProcess(*testing.T) {
	if os.Getenv("ARCANA_TEST_HELPER") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Exit(MainWithDir(os.Args[i+1:], os.TempDir(), io.Discard))
		}
	}
}

func helperCommand(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestHelperProcess$", "--"}, args...)...) // #nosec G204 G702 -- this test binary
	cmd.Env = append(os.Environ(), "ARCANA_TEST_HELPER=1")
	return cmd
}

// The exit code 125 belongs to helpers that do not know a command. An upload command that used it
// itself would make the server call a current sandbox outdated.
func TestUploadCommands_NeverExitLikeAnUnknownCommand(t *testing.T) {
	root := t.TempDir()
	exit := func(stdin io.Reader, args ...string) int {
		cmd := helperCommand(args...)
		cmd.Stdin = stdin
		_ = cmd.Run()
		return cmd.ProcessState.ExitCode()
	}
	for _, command := range []string{"write", "unknown"} { // "write" is the command from before framed uploads
		if code := exit(nil, command, "--root", root, "--path", root+"/a"); code != protocol.HelperUnknown {
			t.Errorf("%s: exit %d", command, code)
		}
	}
	for _, command := range []string{"put", "unpack"} {
		for name, args := range map[string][]string{
			"no arguments": {}, "unknown flag": {"--new-flag"}, "outside the roots": {"--root", root, "--path", "/etc/x"},
			"no input": {"--root", root, "--path", root + "/a"}, "target is a directory": {"--root", root, "--path", root},
			"no such place": {"--root", "/proc", "--path", "/proc/none/a"}, "bad limit": {"--root", root, "--path", root + "/a", "--max-bytes", "-1"},
		} {
			for input, stdin := range map[string]io.Reader{"nothing": nil, "frames": framed([]byte("x"))} {
				if code := exit(stdin, append([]string{command}, args...)...); code == protocol.HelperUnknown || code == 0 && name != "no input" {
					t.Errorf("%s with %s and %s: exit %d", command, name, input, code)
				}
			}
		}
	}
}

// Signals never decide whether the file is replaced, and leave no temporary file at any moment.
func TestPut_TerminationLeavesTheOldOrTheNewFile(t *testing.T) {
	whole, _ := io.ReadAll(framed(bytes.Repeat([]byte("n"), 100_000)))
	for round := range 120 {
		root := t.TempDir()
		target := filepath.Join(root, "target")
		if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := helperCommand("put", "--root", root, "--path", target)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		input := whole
		if round%2 == 0 {
			input = whole[:len(whole)/2]
		}
		go func() { _, _ = stdin.Write(input); _ = stdin.Close() }()
		time.Sleep(time.Duration(round) * 500 * time.Microsecond) // from process start to past the rename
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
		data, err := os.ReadFile(target) // #nosec G304 -- owned test fixture
		if err != nil {
			t.Fatal(err)
		}
		complete := round%2 == 1 && len(data) == 100_000
		if string(data) != "old" && !complete || entries(t, root) != "target " {
			t.Fatalf("round %d: %d bytes, directory %s", round, len(data), entries(t, root))
		}
	}
}

// An image's tar may exit with success before it has read everything. What it left still counts.
func TestExtractUpload_ChecksWhatTarDidNotRead(t *testing.T) {
	content := make([]byte, 4<<20) // more than a pipe holds
	var complete bytes.Buffer
	frames := protocol.FrameWriter{Writer: &complete}
	if _, err := frames.Write(content); err != nil {
		t.Fatal(err)
	}
	cut := bytes.Clone(complete.Bytes())
	if err := frames.Finish(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		input []byte
		want  error
	}{{complete.Bytes(), nil}, {cut, protocol.ErrFrames}} {
		size, err := extractUpload(exec.Command("true"), &protocol.FrameReader{Reader: bytes.NewReader(test.input), Limit: 8 << 20})
		if !errors.Is(err, test.want) || err == nil && size != int64(len(content)) {
			t.Fatal(size, err)
		}
	}
}
