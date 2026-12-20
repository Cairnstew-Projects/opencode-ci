package safeio

import (
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadFileRejectsOversized(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.json")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 11)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(path, 10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	data, err := ReadFile(path, 11)
	if err != nil || string(data) != strings.Repeat("x", 11) {
		t.Fatalf("exact limit should pass: data=%q err=%v", data, err)
	}
}

func TestReadUpToKeepsExtraByte(t *testing.T) {
	data, err := ReadUpTo(strings.NewReader("abcdef"), 3)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "abcd" {
		t.Fatalf("want budget+1 bytes, got %q", data)
	}
	data, err = ReadUpTo(strings.NewReader("abc"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "abc" {
		t.Fatalf("max=0 should mean unlimited, got %q", data)
	}
	if _, err := ReadUpTo(io.LimitReader(nil, 0), 1); err != nil {
		t.Fatal(err)
	}
}

func TestReadUpToMaxInt64DoesNotOverflow(t *testing.T) {
	data, err := ReadUpTo(strings.NewReader("abc"), math.MaxInt64)
	if err != nil || string(data) != "abc" {
		t.Fatalf("max limit overflowed: data=%q err=%v", data, err)
	}
}
