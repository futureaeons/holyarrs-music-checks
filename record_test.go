package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecorderOnlyWithTheMarker(t *testing.T) {
	dir := t.TempDir()
	r := newRecorder(dir, slog.New(slog.DiscardHandler))
	r.record([]byte(`{"event":"library.import","id":1}`))
	if _, err := os.Stat(filepath.Join(dir, recordFile)); err == nil {
		t.Fatal("recorded without the marker")
	}
	if err := os.WriteFile(filepath.Join(dir, recordMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.record([]byte(`{"event":"library.import","id":2}`))
	r.record([]byte("{\"event\":\"library.adopted\",\"id\":3}\n"))
	r.record([]byte("not json"))
	_ = os.Remove(filepath.Join(dir, recordMarker))
	r.record([]byte(`{"event":"library.import","id":4}`))
	b, err := os.ReadFile(filepath.Join(dir, recordFile))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"event\":\"library.import\",\"id\":2}\n{\"event\":\"library.adopted\",\"id\":3}\nnot json\n"
	if string(b) != want {
		t.Fatalf("%q", b)
	}
	fi, _ := os.Stat(filepath.Join(dir, recordFile))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestRecorderCap(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, recordMarker), nil, 0o600)
	var logs bytes.Buffer
	r := newRecorder(dir, slog.New(slog.NewTextHandler(&logs, nil)))
	r.max = 25
	for range 5 {
		r.record([]byte("0123456789")) // 11 bytes with the newline
	}
	b, _ := os.ReadFile(filepath.Join(dir, recordFile))
	if len(b) != 22 || strings.Count(logs.String(), "recording is full") != 1 {
		t.Fatalf("%d bytes; log:\n%s", len(b), logs.String())
	}
	// Deleting the file starts it again.
	_ = os.Remove(filepath.Join(dir, recordFile))
	r.record([]byte("again"))
	if b, _ := os.ReadFile(filepath.Join(dir, recordFile)); string(b) != "again\n" {
		t.Fatalf("%q", b)
	}
}
