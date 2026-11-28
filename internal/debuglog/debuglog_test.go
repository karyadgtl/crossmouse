package debuglog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetFilePreservesBufferedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "debug.log")
	l, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	l.Printf("first")
	if err := l.SetFile(path); err != nil {
		t.Fatal(err)
	}
	l.Printf("second")
	if err := l.SetFile(""); err != nil {
		t.Fatal(err)
	}
	l.Printf("third")
	if err := l.SetFile(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, line := range []string{"first", "second", "third"} {
		if strings.Count(got, line) != 1 {
			t.Fatalf("%q appears %d times in %q", line, strings.Count(got, line), got)
		}
	}
	if lines := l.Lines(10); len(lines) != 3 {
		t.Fatalf("in-memory lines = %d, want 3", len(lines))
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}
