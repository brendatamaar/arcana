package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brendatamaar/arcana/internal/filelock"
)

// T17, unit part: a refused server has not opened the database or written anything else.
func TestServe_LocksBeforeItTouchesTheDatabase(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	filename := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(filename, fmt.Appendf(nil, "data_dir: %q\n", data), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := filelock.AcquireServe(data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	root := newRootCommand()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"--config", filename, "serve"})
	if err = root.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "another arcana serve is already using data_dir") {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(data)
	if err != nil || len(entries) != 2 {
		t.Fatalf("the refused server wrote to data_dir: %v %v", entries, err)
	}
}
