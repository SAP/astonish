package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadFileRefusesBinary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "blob.bin")
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R'}
	if err := os.WriteFile(path, png, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadFile(nil, ReadFileArgs{Path: path, Force: true})
	if err == nil {
		t.Fatal("expected binary refusal error")
	}
	if !strings.Contains(err.Error(), "binary file") || !strings.Contains(err.Error(), ".bin") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestReadFileUTF8Text(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	text := "héllo wörld — 日本語 ✓\nsecond line\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := ReadFile(nil, ReadFileArgs{Path: path, Force: true})
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(res.Content, "日本語 ✓") {
		t.Fatalf("content missing unicode text: %q", res.Content)
	}
}

func TestReadFileUTF8RuneCutAtSampleBoundary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "long.txt")
	// 8191 ASCII bytes followed by a 3-byte rune straddles the 8 KB sample.
	content := strings.Repeat("a", readFileBinarySampleBytes-1) + "日" + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(nil, ReadFileArgs{Path: path, Force: true}); err != nil {
		t.Fatalf("text with rune cut at sample boundary refused: %v", err)
	}
}

func TestReadFileEmptyIsText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(nil, ReadFileArgs{Path: path, Force: true}); err != nil {
		t.Fatalf("empty file refused: %v", err)
	}
}

func TestReadFileImageSuggestsViewImage(t *testing.T) {
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "frame.png")
	header := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R'}
	if err := os.WriteFile(pngPath, header, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadFile(nil, ReadFileArgs{Path: pngPath, Force: true})
	if err == nil || !strings.Contains(err.Error(), "view_image") || !strings.Contains(err.Error(), "is an image") {
		t.Fatalf("image read must point to view_image, got %v", err)
	}

	zipPath := filepath.Join(dir, "bundle.zip")
	if err := os.WriteFile(zipPath, []byte{'P', 'K', 0x03, 0x04, 0x00, 0x00, 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ReadFile(nil, ReadFileArgs{Path: zipPath, Force: true})
	if err == nil || !strings.Contains(err.Error(), "binary file") || strings.Contains(err.Error(), "view_image") {
		t.Fatalf("non-image binary must keep the binary refusal, got %v", err)
	}
}
