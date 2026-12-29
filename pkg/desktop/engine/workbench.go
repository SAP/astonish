package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// Errors of confine, mapped to 400 and 403.
var (
	errInvalidPath  = errors.New("invalid path")
	errOutsideRoot  = errors.New("path is outside the session folder")
	errRootNotFound = errors.New("session folder not found")
)

const (
	// maxFileEntries caps one directory listing.
	maxFileEntries = 2000
	// maxFilePreview is how much of a file the Files tab shows (FilesPane
	// says "the first 256 KB").
	maxFilePreview = 256 << 10
)

// cleanRel validates a slash-separated path relative to a session root, with
// the same rules as the Code Cloud files API: no absolute paths, no "."/".."
// or empty segments. "" is the root itself.
func cleanRel(rel string) (string, error) {
	rel = strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if rel == "" {
		return "", nil
	}
	if strings.ContainsRune(rel, 0) {
		return "", errInvalidPath
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errInvalidPath
		}
	}
	return rel, nil
}

// confine resolves rel inside root and returns its absolute path. Symlinks
// are resolved on the deepest existing prefix, so a link pointing outside the
// root is rejected even when the final element does not exist yet.
func confine(root, rel string) (string, error) {
	clean, err := cleanRel(rel)
	if err != nil {
		return "", err
	}
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", errRootNotFound
	}
	abs := filepath.Join(rootReal, filepath.FromSlash(clean))
	// Resolve the deepest existing ancestor.
	existing, rest := abs, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", errInvalidPath
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", errInvalidPath
	}
	if !within(rootReal, real) {
		return "", errOutsideRoot
	}
	return filepath.Join(real, rest), nil
}

// within reports whether p is root or inside it.
func within(root, p string) bool {
	r, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return r == "." || (r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)))
}

// relTo returns abs relative to root, slash-separated.
func relTo(root, abs string) string {
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		rootReal = root
	}
	r, err := filepath.Rel(rootReal, abs)
	if err != nil || r == "." {
		return ""
	}
	return filepath.ToSlash(r)
}

// writePathError answers a confine error.
func writePathError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errOutsideRoot):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, errRootNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	default:
		writeError(w, http.StatusBadRequest, errInvalidPath.Error())
	}
}

// sessionRoot resolves the folder session sid of repo works in: the running
// child's working directory, else the store's answer (a workspace checkout
// or the repository). It writes the error response and returns ok=false.
func (s *server) sessionRoot(w http.ResponseWriter, r *http.Request, repo Repository, sid string) (string, bool) {
	var root string
	if c := s.repoChild(repo, sid); c != nil {
		dir, err := c.root(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, "session is not responding")
			return "", false
		}
		root = dir
	} else if s.sessions.get(sid) != nil {
		writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
		return "", false
	} else if s.store != nil {
		dir, err := s.store.Root(r.Context(), repo.Path, sid)
		if errors.Is(err, ErrSessionNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return "", false
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return "", false
		}
		root = dir
	} else {
		writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
		return "", false
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		writeError(w, http.StatusNotFound, errRootNotFound.Error())
		return "", false
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		writeError(w, http.StatusNotFound, errRootNotFound.Error())
		return "", false
	}
	return real, true
}

// withSessionRoot wraps a handler that works on a session's folder.
func (s *server) withSessionRoot(h func(w http.ResponseWriter, r *http.Request, root string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.repository(w, r)
		if !ok {
			return
		}
		root, ok := s.sessionRoot(w, r, repo, r.PathValue("sid"))
		if !ok {
			return
		}
		h(w, r, root)
	}
}

// fileEntry mirrors the Code Cloud CodeFileEntry.
type fileEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
}

func handleListFiles(w http.ResponseWriter, r *http.Request, root string) {
	rel := r.URL.Query().Get("path")
	abs, err := confine(root, rel)
	if err != nil {
		writePathError(w, err)
		return
	}
	dir, err := openInRoot(root, abs)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, "folder not found")
			return
		}
		writeError(w, http.StatusForbidden, errOutsideRoot.Error())
		return
	}
	des, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, "folder not found")
			return
		}
		writeError(w, http.StatusBadRequest, "not a folder")
		return
	}
	base := relTo(root, abs)
	entries := make([]fileEntry, 0, len(des))
	for _, de := range des {
		if de.Name() == ".git" {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		dir := info.IsDir()
		if info.Mode()&os.ModeSymlink != 0 {
			// Show links by what they point at, but only inside the root.
			target, err := confine(root, strings.TrimPrefix(base+"/"+de.Name(), "/"))
			if err != nil {
				continue
			}
			if st, err := os.Stat(target); err == nil {
				dir = st.IsDir()
				info = st
			}
		}
		p := de.Name()
		if base != "" {
			p = base + "/" + de.Name()
		}
		size := info.Size()
		if dir {
			size = 0
		}
		entries = append(entries, fileEntry{Name: de.Name(), Path: p, Dir: dir, Size: size})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Dir != entries[j].Dir {
			return entries[i].Dir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	truncated := false
	if len(entries) > maxFileEntries {
		entries, truncated = entries[:maxFileEntries], true
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": base, "entries": entries, "truncated": truncated})
}

// isText reports whether b (possibly cut at the preview cap) is UTF-8 text.
func isText(b []byte, cut bool) bool {
	if bytes.IndexByte(b, 0) >= 0 {
		return false
	}
	if utf8.Valid(b) {
		return true
	}
	if !cut {
		return false
	}
	// Allow one rune split by the cap.
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if utf8.Valid(b[:len(b)-i]) {
			return true
		}
	}
	return false
}

func handleFileContent(w http.ResponseWriter, r *http.Request, root string) {
	rel := r.URL.Query().Get("path")
	if rel == "" {
		writeError(w, http.StatusBadRequest, errInvalidPath.Error())
		return
	}
	abs, err := confine(root, rel)
	if err != nil {
		writePathError(w, err)
		return
	}
	// Only regular files: opening a FIFO or device would block or stream.
	if st, err := os.Stat(abs); err != nil {
		writeError(w, http.StatusNotFound, "file not found")
		return
	} else if !st.Mode().IsRegular() {
		writeError(w, http.StatusBadRequest, "not a regular file")
		return
	}
	// Open through os.Root: even if a path component is swapped for a symlink
	// after confine, the open cannot leave the session root.
	f, err := openInRoot(root, abs)
	if err != nil {
		writeError(w, http.StatusForbidden, errOutsideRoot.Error())
		return
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		writeError(w, http.StatusBadRequest, "not a regular file")
		return
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxFilePreview+1))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	truncated := len(buf) > maxFilePreview
	if truncated {
		buf = buf[:maxFilePreview]
	}
	if !isText(buf, truncated) {
		writeError(w, http.StatusUnsupportedMediaType, "not a text file")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	if truncated {
		h.Set("X-Astonish-Truncated", "1")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf)
}

// decodeBody decodes a small JSON request body; an empty body is allowed.
func decodeBody(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	return nil
}

// openInRoot opens abs (already confined) relative to root with os.Root,
// which refuses any path that resolves outside root at open time.
func openInRoot(root, abs string) (*os.File, error) {
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(rootReal, abs)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(rootReal)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.Open(rel)
}
