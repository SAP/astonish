package api

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Bot uploads: files the user pastes, drops or attaches in the Bot composer
// are written into the Bot's own container under <workspace>/uploads, so the
// Employee and its agents (whose role sessions share the container) can use
// them, and they stay in the Bot's files. A .zip is also extracted into a
// folder next to it.

// botUploadMaxBytes caps one uploaded file.
const botUploadMaxBytes int64 = 100 << 20

// Zip extraction limits: an archive over either is stored, not extracted
// (zip bombs would otherwise fill the Bot's disk, which is shared with the
// host on Docker).
var (
	botUnzipMaxBytes   int64 = 1 << 30 // total uncompressed size
	botUnzipMaxEntries       = 10000
)

// BotUploadsDir is the workspace folder uploads land in.
const BotUploadsDir = "uploads"

// botUploadTimeout bounds the push + move + extraction of one file.
var botUploadTimeout = 5 * time.Minute

// BotUploadResult is the JSON response of an upload.
type BotUploadResult struct {
	Name string `json:"name"`
	// Path is the absolute path inside the Bot's container.
	Path string `json:"path"`
	// RelPath is Path relative to the workspace (what the Files tab shows).
	RelPath string `json:"relPath"`
	Size    int64  `json:"size"`
	// ExtractedTo / ExtractedRelPath are set when a zip was extracted.
	ExtractedTo      string `json:"extractedTo,omitempty"`
	ExtractedRelPath string `json:"extractedRelPath,omitempty"`
	ExtractedFiles   int    `json:"extractedFiles,omitempty"`
	ExtractError     string `json:"extractError,omitempty"`
}

// botUploadName reduces a client file name to one safe path element.
// It returns "" when nothing usable is left.
func botUploadName(raw string) string {
	raw = strings.ReplaceAll(raw, "\\", "/")
	raw = path.Base(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsControl(r) || r == '/' {
			continue
		}
		b.WriteRune(r)
	}
	name := strings.TrimSpace(b.String())
	if len(name) > 180 {
		ext := path.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		name = strings.TrimSpace(name[:180-len(ext)]) + ext
	}
	if name == "" || name == "." || name == ".." || strings.Trim(name, ".") == "" {
		return ""
	}
	return name
}

// botUploadIsZip reports whether the upload should be extracted.
func botUploadIsZip(name, contentType string) bool {
	if strings.HasSuffix(strings.ToLower(name), ".zip") {
		return true
	}
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	return ct == "application/zip" || ct == "application/x-zip-compressed"
}

// botUploadScript moves the pushed temp file to a unique name in the uploads
// folder and, when extract is set, extracts it into a unique sibling folder.
// It prints "dest\textractDir\tfileCount\textractError".
// Extraction runs with a file-size limit (ulimit -f) as a second guard on top
// of the checked declared sizes.
func botUploadScript(workspace, tmp, name string, extract bool) string {
	x := "0"
	if extract {
		x = "1"
	}
	return fmt.Sprintf(`W=%s; T=%s; N=%s; X=%s; L=%d
U="$W/%s"
mkdir -p "$U" || exit 4
case "$N" in
  .*.*|[!.]*.*) base="${N%%.*}"; ext=".${N##*.}" ;;
  *) base="$N"; ext="" ;;
esac
D="$U/$N"; i=2
while [ -e "$D" ]; do D="$U/$base ($i)$ext"; i=$((i+1)); done
mv -f -- "$T" "$D" || exit 5
chmod 0644 -- "$D" 2>/dev/null
E=""; C=0; ERR=""
if [ "$X" = 1 ]; then
  E="$U/$base"; i=2
  while [ -e "$E" ]; do E="$U/$base ($i)"; i=$((i+1)); done
  mkdir -p -- "$E"
  if command -v unzip >/dev/null 2>&1; then
    OUT=$( (ulimit -f "$L" 2>/dev/null; unzip -q -o -- "$D" -d "$E") 2>&1); RC=$?
    [ "$RC" -le 1 ] || ERR="unzip: $(printf '%%s' "$OUT" | head -c 300 | tr '\n\t' '  ')"
  elif command -v python3 >/dev/null 2>&1; then
    OUT=$( (ulimit -f "$L" 2>/dev/null; python3 -m zipfile -e "$D" "$E") 2>&1) || ERR="unzip: $(printf '%%s' "$OUT" | tail -c 300 | tr '\n\t' '  ')"
  else
    ERR="no unzip tool in the container"
  fi
  if [ -n "$ERR" ]; then rm -rf -- "$E"; E=""; else C=$(find "$E" -type f | wc -l | tr -d ' '); fi
fi
printf '%%s\t%%s\t%%s\t%%s\n' "$D" "$E" "$C" "$ERR"
`, shellQuote(workspace), shellQuote(tmp), shellQuote(name), x, botUnzipMaxBytes/512, BotUploadsDir)
}

// botZipCheck inspects a zip's central directory and reports why it must not
// be extracted ("" = safe): too large uncompressed, too many entries, symlink
// entries, or entry names that leave the target folder.
func botZipCheck(f io.ReaderAt, size int64) string {
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return "not a valid zip file"
	}
	if len(zr.File) > botUnzipMaxEntries {
		return fmt.Sprintf("it has more than %d entries", botUnzipMaxEntries)
	}
	var total uint64
	for _, e := range zr.File {
		total += e.UncompressedSize64
		if total > uint64(botUnzipMaxBytes) {
			return fmt.Sprintf("it unpacks to more than %d MB", botUnzipMaxBytes>>20)
		}
		if e.Mode()&os.ModeSymlink != 0 {
			return "it contains symbolic links"
		}
		n := strings.ReplaceAll(e.Name, "\\", "/")
		if strings.HasPrefix(n, "/") || n == ".." || strings.HasPrefix(n, "../") || strings.Contains(n, "/../") || strings.HasSuffix(n, "/..") {
			return "it contains paths outside its folder"
		}
	}
	return ""
}

// botSpoolZip copies the upload body to a local temp file (at most
// botUploadMaxBytes) so its central directory can be checked before it is
// pushed. The caller removes the file.
func botSpoolZip(body io.Reader) (*os.File, int64, error) {
	f, err := os.CreateTemp("", "astonish-bot-upload-*.zip")
	if err != nil {
		return nil, 0, err
	}
	n, err := io.Copy(f, io.LimitReader(body, botUploadMaxBytes+1))
	if err == nil && n > botUploadMaxBytes {
		err = errBotUploadTooLarge
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, 0, err
	}
	return f, n, nil
}

var errBotUploadTooLarge = errors.New("upload too large")

// BotFileUploadHandler handles POST /api/studio/bots/{id}/files/upload?name=
// with the raw file as the body. extract=0 keeps a zip packed. An
// idle-paused Bot's container is resumed first.
func BotFileUploadHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	name := botUploadName(r.URL.Query().Get("name"))
	if name == "" {
		respondError(w, http.StatusBadRequest, "a file name is required")
		return
	}
	if r.ContentLength < 0 {
		respondError(w, http.StatusLengthRequired, "the upload size is required")
		return
	}
	if r.ContentLength > botUploadMaxBytes {
		respondError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("%s is larger than %d MB", name, botUploadMaxBytes>>20))
		return
	}
	if t.bot.SessionID == "" {
		respondError(w, http.StatusConflict, "the Bot has no workspace yet")
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		slog.Warn("bot upload: sandbox", "bot", t.bot.ID, "error", err)
		respondError(w, http.StatusServiceUnavailable, "The Bot's computer is not available")
		return
	}
	if err := botEnsureContainer(r, pool, t.bot.SessionID); err != nil {
		slog.Warn("bot upload: start container", "bot", t.bot.ID, "error", err)
		respondError(w, http.StatusBadGateway, "Could not start the Bot's computer; try again")
		return
	}
	extract := botUploadIsZip(name, r.Header.Get("Content-Type")) && r.URL.Query().Get("extract") != "0"
	res, err := botStoreUpload(r.Context(), pool, t.bot.SessionID, name, r, extract)
	if errors.Is(err, errBotUploadTooLarge) {
		respondError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("%s is larger than %d MB", name, botUploadMaxBytes>>20))
		return
	}
	if err != nil {
		slog.Warn("bot upload", "bot", t.bot.ID, "name", name, "error", err)
		respondError(w, http.StatusBadGateway, fmt.Sprintf("Could not save %s in the Bot's computer; try again", name))
		return
	}
	codeTouchActivity(r, t.bot.SessionID)
	respondJSON(w, http.StatusOK, res)
}

// botStoreUpload pushes the body to a temp path in the container, then moves
// (and optionally extracts) it into the uploads folder. A zip to extract is
// checked first (botZipCheck); one that fails the check is stored packed and
// the reason is returned in ExtractError.
func botStoreUpload(ctx context.Context, pool sandbox.ToolNodePool, sessionID, name string, r *http.Request, extract bool) (*BotUploadResult, error) {
	ctx, cancel := context.WithTimeout(ctx, botUploadTimeout)
	defer cancel()
	backend := pool.GetBackend()
	ws := codeWorkspace(pool)
	var body io.Reader = http.MaxBytesReader(nil, r.Body, botUploadMaxBytes)
	refused := ""
	if extract {
		f, n, err := botSpoolZip(body)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
		if refused = botZipCheck(f, n); refused != "" {
			extract = false
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		body = f
	}
	tmp := "/tmp/astonish-upload-" + uuid.NewString()
	cleanup := func() {
		_, _ = backend.Exec(context.WithoutCancel(ctx), sessionID, sandbox.ExecSpec{Command: []string{"rm", "-f", "--", tmp}})
	}
	if err := backend.PushFile(ctx, sessionID, tmp, body, 0o644); err != nil {
		cleanup() // a partial push may have left the temp file
		return nil, fmt.Errorf("copy %s into the Bot's computer: %w", name, err)
	}
	out, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-c", botUploadScript(ws, tmp, name, extract)}})
	if err != nil || out == nil || out.ExitCode != 0 {
		cleanup()
		if err == nil && out != nil {
			err = fmt.Errorf("exit %d: %s", out.ExitCode, strings.TrimSpace(string(out.Stderr)))
		}
		return nil, fmt.Errorf("save %s in the uploads folder: %w", name, err)
	}
	fields := strings.SplitN(strings.TrimRight(string(out.Stdout), "\r\n"), "\t", 4)
	for len(fields) < 4 {
		fields = append(fields, "")
	}
	res := &BotUploadResult{Name: path.Base(fields[0]), Path: fields[0], RelPath: botWorkspaceRel(ws, fields[0]), Size: r.ContentLength, ExtractError: fields[3]}
	if res.Path == "" {
		res.Path = ws + "/" + BotUploadsDir + "/" + name
		res.Name, res.RelPath = name, BotUploadsDir+"/"+name
	}
	if fields[1] != "" {
		res.ExtractedTo, res.ExtractedRelPath = fields[1], botWorkspaceRel(ws, fields[1])
		res.ExtractedFiles, _ = strconv.Atoi(strings.TrimSpace(fields[2]))
	}
	if refused != "" {
		res.ExtractError = "not extracted because " + refused
	}
	return res, nil
}

// botWorkspaceRel returns p relative to the workspace (p when outside it).
func botWorkspaceRel(ws, p string) string {
	if rel, ok := strings.CutPrefix(p, strings.TrimRight(ws, "/")+"/"); ok {
		return rel
	}
	return p
}
