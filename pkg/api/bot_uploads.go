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
	"github.com/SAP/astonish/pkg/tools"
)

// Bot uploads: files the user pastes, drops or attaches in the Bot composer
// are written into the Bot's own container under <workspace>/uploads, so the
// Lead and its agents (whose role sessions share the container) can use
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

// botUploadSlots bounds concurrent uploads per daemon process: each may hold
// up to botUploadMaxBytes on the daemon's temp disk (TMPDIR) while a zip is
// checked, and some backends buffer a push in memory.
var botUploadSlots = make(chan struct{}, 4)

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
	// Skills lists the Bot skills installed from the zip (skills/<name>):
	// only skills the Bot did not have yet.
	Skills []string `json:"skills,omitempty"`
	// PendingSkills are skills in the zip whose name the Bot already has.
	// An upload never replaces a Bot skill; these stay in the extracted
	// folder until the Lead installs one on purpose.
	PendingSkills []BotPendingSkill `json:"pendingSkills,omitempty"`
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

// botUnzipPy extracts argv[1] into argv[2] with a running total of written
// bytes (limit argv[3]) and an entry limit (argv[4]). It refuses symlinks,
// absolute, drive-letter and ".." paths. Any failure prints one line and
// exits non-zero; the caller removes the partial folder.
const botUnzipPy = `import os, sys, zipfile
src, dst, limit, maxn = sys.argv[1], sys.argv[2], int(sys.argv[3]), int(sys.argv[4])
def fail(msg):
    sys.stderr.write(msg + "\n")
    sys.exit(1)
total = 0
try:
    with zipfile.ZipFile(src) as z:
        infos = z.infolist()
        if len(infos) > maxn:
            fail("it has more than %d entries" % maxn)
        root = os.path.realpath(dst)
        for i in infos:
            name = i.filename.replace("\\", "/")
            if (i.external_attr >> 16) & 0o170000 == 0o120000:
                fail("it contains symbolic links")
            parts = [p for p in name.split("/") if p not in ("", ".")]
            if name.startswith("/") or ".." in parts or (parts and len(parts[0]) == 2 and parts[0][1] == ":"):
                fail("it contains paths outside its folder")
            if not parts:
                continue
            out = os.path.join(root, *parts)
            if name.endswith("/"):
                os.makedirs(out, exist_ok=True)
                continue
            os.makedirs(os.path.dirname(out), exist_ok=True)
            with z.open(i) as r, open(out, "wb") as w:
                while True:
                    b = r.read(1 << 20)
                    if not b:
                        break
                    total += len(b)
                    if total > limit:
                        fail("it unpacks to more than %d MB" % (limit >> 20))
                    w.write(b)
except SystemExit:
    raise
except zipfile.BadZipFile:
    fail("not a valid zip file")
except Exception as e:
    fail("could not unpack it: " + str(e)[:200])
`

// botUploadScript moves the pushed temp file to a unique name in the uploads
// folder and, when extract is set, extracts it into a unique sibling folder.
// It prints "dest\textractDir\tfileCount\textractError".
// Extraction runs botUnzipPy, which re-checks every entry and stops once the
// bytes actually written exceed botUnzipMaxBytes in total (declared sizes can
// lie), so the limit does not depend on ulimit or the shell's block size.
func botUploadScript(workspace, tmp, name string, extract bool) string {
	return botUploadScriptID(workspace, tmp, name, extract, botUploadID(tmp))
}

// botUploadID is the id an upload's staging folder and claims are named
// after (the temp file's uuid), so request cleanup can find them.
func botUploadID(tmp string) string {
	id := strings.TrimPrefix(path.Base(tmp), "astonish-upload-")
	if id == "" || id == path.Base(tmp) {
		// Not a server temp name: never share an id between uploads.
		id = uuid.NewString()
	}
	return id
}

// botUploadCleanup removes what an interrupted upload left. It runs
// independently of the request (which may already be cancelled) but is
// bounded: the exec gets a deadline, and the caller stops waiting at that
// deadline even when a backend does not honour it, so a stalled cleanup
// never holds the upload slot.
func botUploadCleanup(ctx context.Context, backend sandbox.Backend, sessionID, ws, tmp string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), botUploadCleanupTimeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = backend.Exec(cctx, sessionID, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", botUploadCleanupScript(ws, tmp)}})
	}()
	select {
	case <-done:
	case <-cctx.Done():
		slog.Warn("bot upload: cleanup did not finish in time", "session", sessionID)
	}
}

// botUploadCleanupTimeout bounds the cleanup of an interrupted upload.
var botUploadCleanupTimeout = 15 * time.Second

// botUploadCleanupScript removes what an interrupted upload left: the temp
// file, its staging folder and any claim folders it holds.
func botUploadCleanupScript(workspace, tmp string) string {
	id := botUploadID(tmp)
	// Claims of dot-prefixed names (".env.claim-<id>") are matched too.
	return fmt.Sprintf(`rm -f -- %s; U=%s; rm -rf -- "$U/.upload-%s"; for c in "$U"/*.claim-%s "$U"/.*.claim-%s; do [ -d "$c" ] && rmdir -- "$c"; done; exit 0`,
		shellQuote(tmp), shellQuote(workspace+"/"+BotUploadsDir), id, id, id)
}

func botUploadScriptID(workspace, tmp, name string, extract bool, id string) string {
	x := "0"
	if extract {
		x = "1"
	}
	return "PYX=" + shellQuote(botUnzipPy) + "\nI=" + shellQuote(id) + "\n" + fmt.Sprintf(`W=%s; T=%s; N=%s; X=%s; L=%d; M=%d
U="$W/%s"
mkdir -p "$U" || exit 4
case "$N" in
  .*.*|[!.]*.*) base="${N%%.*}"; ext=".${N##*.}" ;;
  *) base="$N"; ext="" ;;
esac
# Publish under a unique name. Each candidate is claimed with an exclusive
# create that never opens what is there (mkdir of "<name>.claim": atomic, and
# a FIFO, device or symlink in the way just fails it), so concurrent uploads
# of the same name never pick the same one. The upload is then published with
# a no-replace hard link (ln fails when the name exists, of any type) and the
# claim removed.
# The pushed temp file may be on another filesystem: it is first moved into
# this upload's own staging folder inside the uploads folder (named after
# the upload id, so the server can remove it if the request is cut off), so
# the link is local. Permissions are set on the staged file, never on a
# published path.
STG="$U/.upload-$I"
mkdir -- "$STG" || exit 5
mv -f -- "$T" "$STG/f" || { rm -rf -- "$STG"; exit 5; }
chmod 0644 -- "$STG/f" 2>/dev/null
D="$U/$N"; i=2
while :; do
  # The claim (mkdir, never opens what is there) coordinates publishers;
  # the link itself is exact-destination and no-replace (ln -T fails on any
  # existing path, a folder included), so even a writer that ignores the
  # claim can never get the upload published inside something else.
  if [ ! -e "$D" ] && [ ! -L "$D" ] && mkdir -- "$D.claim-$I" 2>/dev/null; then
    if ln -T -- "$STG/f" "$D" 2>/dev/null; then rmdir -- "$D.claim-$I"; break; fi
    rmdir -- "$D.claim-$I"
  fi
  [ "$i" -le 1000 ] || { rm -rf -- "$STG"; exit 5; }
  D="$U/$base ($i)$ext"; i=$((i+1))
done
rm -rf -- "$STG"
E=""; C=0; ERR=""
if [ "$X" = 1 ]; then
  # Claim the extraction folder atomically (mkdir fails when anything is
  # there). The archive is already saved: if no folder can be claimed, the
  # upload still succeeds and reports why it was not extracted.
  E="$U/$base"; i=2
  until mkdir -- "$E" 2>/dev/null; do
    if [ "$i" -gt 1000 ]; then E=""; ERR="no free folder name to extract it into"; break; fi
    E="$U/$base ($i)"; i=$((i+1))
  done
  if [ -z "$E" ]; then :
  elif command -v python3 >/dev/null 2>&1; then
    OUT=$(python3 -c "$PYX" "$D" "$E" "$L" "$M" 2>&1) || ERR="$(printf '%%s' "$OUT" | tail -n 1 | head -c 300 | tr '\n\t' '  ')"
  else
    ERR="python3 is not available in the Bot's computer"
  fi
  if [ -n "$ERR" ]; then rm -rf -- "$E"; E=""; else C=$(find "$E" -type f | wc -l | tr -d ' '); fi
fi
S=""; P=""
if [ -n "$E" ]; then
  # Install every new skill (a folder with SKILL.md, at most two levels deep)
  # as a Bot skill: skills/<name>/ where <name> is the frontmatter name. An
  # existing skill is never replaced by an upload: it is listed as pending
  # (name=folder) for the Lead to install on purpose. A new skill is
  # staged and moved into place in one step, so a failed copy leaves nothing.
  find "$E" -maxdepth 3 -name SKILL.md -type f 2>/dev/null | head -n 20 > "$E.skills" || true
  while IFS= read -r SK; do
    SRC=$(dirname -- "$SK")
    SN=$(sed -n '1,30{s/^name:[[:space:]]*//p;}' "$SK" | head -n 1 | tr -d '"\r' | tr -c 'A-Za-z0-9._\n-' '-' | sed 's/^[-.]*//; s/-*$//')
    [ -n "$SN" ] || SN=$(basename -- "$SRC" | tr -c 'A-Za-z0-9._\n-' '-' | sed 's/^[-.]*//; s/-*$//')
    [ -n "$SN" ] || continue
    DST="$W/%s/$SN"
    STG="$W/%s/.$SN.upload.$$"
    mkdir -p -- "$W/%s" || continue
    # Stage first, then claim the exact destination with mkdir (atomic: of
    # concurrent installs only one creates it; an existing skill makes it
    # fail) and rename the staged folder onto that empty claim (-T: onto
    # DST itself, never into it). A lost claim is reported as pending.
    rm -rf -- "$STG"
    if ! cp -R -- "$SRC" "$STG"; then rm -rf -- "$STG"; continue; fi
    if ! mkdir -- "$DST" 2>/dev/null; then rm -rf -- "$STG"; P="$P${P:+,}$SN=$SRC"; continue; fi
    if mv -T -- "$STG" "$DST"; then S="$S${S:+,}%s/$SN"; else rmdir -- "$DST" 2>/dev/null; rm -rf -- "$STG"; fi
  done < "$E.skills"
  rm -f -- "$E.skills"
fi
printf '%%s\t%%s\t%%s\t%%s\t%%s\t%%s\n' "$D" "$E" "$C" "$ERR" "$S" "$P"
`, shellQuote(workspace), shellQuote(tmp), shellQuote(name), x, botUnzipMaxBytes, botUnzipMaxEntries, BotUploadsDir, tools.BotSkillsDir, tools.BotSkillsDir, tools.BotSkillsDir, tools.BotSkillsDir)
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
		if strings.HasPrefix(n, "/") || n == ".." || strings.HasPrefix(n, "../") || strings.Contains(n, "/../") || strings.HasSuffix(n, "/..") ||
			(len(n) >= 2 && n[1] == ':' && unicode.IsLetter(rune(n[0]))) {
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
	select {
	case botUploadSlots <- struct{}{}:
		defer func() { <-botUploadSlots }()
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for an upload slot: %w", ctx.Err())
	}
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
	cleanup := func() { botUploadCleanup(ctx, backend, sessionID, ws, tmp) }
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
	fields := strings.SplitN(strings.TrimRight(string(out.Stdout), "\r\n"), "\t", 6)
	for len(fields) < 6 {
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
	if fields[4] != "" {
		res.Skills = strings.Split(fields[4], ",")
	}
	for _, kv := range strings.Split(fields[5], ",") {
		if n, src, ok := strings.Cut(kv, "="); ok && n != "" {
			res.PendingSkills = append(res.PendingSkills, BotPendingSkill{Name: n, Path: src, RelPath: botWorkspaceRel(ws, src)})
		}
	}
	if refused != "" {
		res.ExtractError = "not extracted because " + refused
	}
	return res, nil
}

// BotPendingSkill is a skill in an uploaded zip that was not installed
// because the Bot already has a skill with that name.
type BotPendingSkill struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	RelPath string `json:"relPath"`
}

// botWorkspaceRel returns p relative to the workspace (p when outside it).
func botWorkspaceRel(ws, p string) string {
	if rel, ok := strings.CutPrefix(p, strings.TrimRight(ws, "/")+"/"); ok {
		return rel
	}
	return p
}
