package engine

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// The Downloads route (Desktop P5b). The app's webview cannot save a blob
// download, so files the user downloads from a chat (an artifact, a report's
// PDF or DOCX export) are posted here and written into the Downloads folder.
// The route only ever creates a new file in that one folder: the name is a
// sanitized base name, and an existing file is never overwritten.
const (
	pathDownloads = "/local/v1/downloads"
	// downloadsEnv overrides the folder (smoke tests).
	downloadsEnv = "ASTONISH_DESKTOP_DOWNLOADS_DIR"
	// downloadsNameMax caps the file name length in bytes.
	downloadsNameMax = 200
	// downloadsMaxTries is how many "name (n).ext" variants are tried.
	downloadsMaxTries = 99
)

// downloadsMaxBytes caps a saved file (a var so tests can lower it).
var downloadsMaxBytes int64 = 110 << 20

// downloadsDir is the folder files are saved into (created if missing),
// with symlinks resolved.
func (s *server) downloadsDir() (string, error) {
	dir := s.downloadsDirOverride
	if dir == "" {
		dir = os.Getenv(downloadsEnv)
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find the home folder: %w", err)
		}
		dir = filepath.Join(home, "Downloads")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- the user's Downloads folder
		return "", fmt.Errorf("create the downloads folder: %w", err)
	}
	return filepath.EvalSymlinks(dir)
}

// safeDownloadName returns a plain file name, or false when name has a path
// part or a control character, is empty, or is only dots. A ".." inside a
// name ("report..final.pdf") is fine: with no separator it cannot leave the
// folder, and leading dots are trimmed, so "." and ".." are refused.
func safeDownloadName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "/\\\x00") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", false
	}
	name = strings.TrimLeft(name, ".")
	if name == "" {
		return "", false
	}
	if len(name) > downloadsNameMax {
		ext := filepath.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		// Cutting at a byte count can split a multibyte rune; drop the
		// partial rune so the name stays valid UTF-8.
		stem := strings.ToValidUTF8(name[:downloadsNameMax-len(ext)], "")
		name = strings.TrimSpace(stem) + ext
	}
	return name, true
}

// createUnique creates dir/name, or "base (n).ext" when it exists.
func createUnique(dir, name string) (*os.File, string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i <= downloadsMaxTries; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		p := filepath.Join(dir, candidate)
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // #nosec G302 G304 -- a new file in the Downloads folder, sanitized name
		if err == nil {
			return f, p, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", fmt.Errorf("too many files named %q", name)
}

func (s *server) handleSaveDownload(w http.ResponseWriter, r *http.Request) {
	name, ok := safeDownloadName(r.URL.Query().Get("name"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid file name")
		return
	}
	if r.ContentLength > downloadsMaxBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "the file is too large")
		return
	}
	dir, err := s.downloadsDir()
	if err != nil {
		log.Printf("desktop-engine: downloads: %v", err)
		writeError(w, http.StatusInternalServerError, "could not open the downloads folder")
		return
	}
	f, path, err := createUnique(dir, name)
	if err != nil {
		log.Printf("desktop-engine: downloads: %v", err)
		writeError(w, http.StatusInternalServerError, "could not create the file")
		return
	}
	body := http.MaxBytesReader(w, r.Body, downloadsMaxBytes)
	_, err = io.Copy(f, body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "the file is too large")
			return
		}
		log.Printf("desktop-engine: downloads: write: %v", err)
		writeError(w, http.StatusInternalServerError, "could not save the file")
		return
	}
	if err := markQuarantined(path); err != nil {
		log.Printf("desktop-engine: downloads: quarantine: %v", err)
	}
	log.Printf("desktop-engine: saved a download (%s)", filepath.Base(path))
	writeJSON(w, http.StatusOK, map[string]string{"path": path, "name": filepath.Base(path)})
}
