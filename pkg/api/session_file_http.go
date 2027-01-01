package api

import (
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// sessionFileError maps session-file store errors to HTTP statuses without
// leaking internal causes to the client.
func sessionFileError(w http.ResponseWriter, err error) {
	var scopeErr *scopeRequiredError
	if errors.As(err, &scopeErr) {
		respondScopeRequired(w, scopeErr.Scope)
		return
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = store.ErrSessionFileNotFound
	}
	if errors.Is(err, fs.ErrPermission) {
		err = store.ErrSessionFileForbidden
	}
	var fileErr *sandbox.BotHomeFileError
	if errors.As(err, &fileErr) {
		switch fileErr.Code {
		case sandbox.BotHomeFileNotFound:
			err = store.ErrSessionFileNotFound
		case sandbox.BotHomeFileForbidden:
			err = store.ErrSessionFileForbidden
		case sandbox.BotHomeFileConflict:
			err = store.ErrSessionFileConflict
		}
	}
	switch {
	case errors.Is(err, store.ErrSessionFileForbidden):
		http.Error(w, "File access forbidden", http.StatusForbidden)
	case errors.Is(err, store.ErrSessionFileNotFound):
		http.Error(w, "File not found", http.StatusNotFound)
	case errors.Is(err, store.ErrSessionFileConflict):
		http.Error(w, "File changed; reload and retry", http.StatusConflict)
	case errors.Is(err, store.ErrSessionFileInvalid):
		http.Error(w, "Invalid file request", http.StatusBadRequest)
	case errors.Is(err, store.ErrSessionFileUnsupported):
		http.Error(w, "Session files unavailable", http.StatusServiceUnavailable)
	default:
		slog.Warn("session file request failed", "error", err)
		http.Error(w, "Session file operation failed", http.StatusInternalServerError)
	}
}

func sessionFileHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
}

// sessionPublicFilePath rejects traversal, aliases, control characters and
// credential/runtime trees, which stay inaccessible even by direct URL.
func sessionPublicFilePath(p string, root bool) bool {
	if root && p == "" {
		return true
	}
	if sandbox.ValidateBotHomeArtifactPath(p) != nil {
		return false
	}
	parts := strings.Split(p, "/")
	for i, part := range parts {
		switch part {
		case ".ssh", ".aws", ".azure", ".kube", ".docker", ".gnupg", ".pki", ".netrc", ".npmrc", ".pypirc", ".git-credentials", ".git", ".env", ".bash_history", ".zsh_history", ".python_history":
			return false
		}
		if strings.HasPrefix(part, ".env.") || part == ".astonish" || strings.HasPrefix(part, ".astonish-") || strings.HasPrefix(part, ".stage-") || strings.HasPrefix(part, ".tmp-") {
			return false
		}
		if part == ".config" && i+1 < len(parts) {
			switch parts[i+1] {
			case "astonish", "gcloud", "gh", "op", "rclone":
				return false
			}
		}
		if (part == ".cache" || part == ".local") && i+1 < len(parts) {
			rest := strings.Join(parts[i+1:], "/")
			if rest == "astonish" || strings.HasPrefix(rest, "astonish/") || rest == "share/astonish" || strings.HasPrefix(rest, "share/astonish/") || rest == "state/astonish" || strings.HasPrefix(rest, "state/astonish/") {
				return false
			}
		}
	}
	return !strings.ContainsFunc(p, func(r rune) bool { return r < 32 || r == 127 })
}

func sessionFilePreviewKind(p string) store.SessionFilePreviewKind {
	switch strings.ToLower(path.Ext(p)) {
	case ".txt", ".md", ".markdown", ".csv", ".tsv", ".json", ".yaml", ".yml", ".toml", ".xml", ".html", ".htm", ".svg", ".css", ".js", ".ts", ".tsx", ".jsx", ".py", ".go", ".rs", ".java", ".c", ".h", ".cpp", ".sh", ".sql", ".mmd", ".mermaid", ".drawio":
		return store.SessionFilePreviewText
	default:
		return store.SessionFilePreviewDownload
	}
}

// sessionFilePreviewRedactor uses only request-scoped credential stores and
// never falls back to daemon secrets.
func sessionFilePreviewRedactor(r *http.Request) (*credentials.Redactor, error) {
	svc := store.FromRequest(r)
	if svc == nil {
		return nil, store.ErrSessionFileUnsupported
	}
	redactor := credentials.NewRedactor()
	available := false
	for _, cs := range []store.CredentialStore{svc.Credentials, svc.PersonalCredentials} {
		if cs == nil {
			continue
		}
		available = true
		if err := cs.Reload(r.Context()); err != nil {
			return nil, store.ErrSessionFileUnsupported
		}
		redactor.HydrateFromStore(cs)
	}
	if !available || r.Context().Err() != nil {
		return nil, store.ErrSessionFileUnsupported
	}
	return redactor, nil
}

func sessionDownloadRange(value string, size int64) (store.SessionFileRange, bool, error) {
	if value == "" {
		return store.SessionFileRange{}, false, nil
	}
	bad := func() (store.SessionFileRange, bool, error) {
		return store.SessionFileRange{}, false, store.ErrSessionFileInvalid
	}
	if !strings.HasPrefix(value, "bytes=") || strings.Contains(value, ",") || size == 0 {
		return bad()
	}
	parts := strings.Split(strings.TrimPrefix(value, "bytes="), "-")
	if len(parts) != 2 {
		return bad()
	}
	if parts[0] == "" {
		n, e := strconv.ParseInt(parts[1], 10, 64)
		if e != nil || n <= 0 {
			return bad()
		}
		if n > size {
			n = size
		}
		return store.SessionFileRange{Offset: size - n, Length: n}, true, nil
	}
	start, e := strconv.ParseInt(parts[0], 10, 64)
	if e != nil || start < 0 || start >= size {
		return bad()
	}
	end := size - 1
	if parts[1] != "" {
		end, e = strconv.ParseInt(parts[1], 10, 64)
		if e != nil || end < start {
			return bad()
		}
		if end >= size {
			end = size - 1
		}
	}
	return store.SessionFileRange{Offset: start, Length: end - start + 1}, true, nil
}

// readAuthorizedSessionArtifact reads a file reconstructed from the session's
// persisted write events after the caller's session access was authorized.
func readAuthorizedSessionArtifact(r *http.Request, ss store.SessionStore, sessionID, filePath string) (string, bool) {
	meta, err := ss.GetSessionMeta(r.Context(), sessionID)
	if err != nil || meta == nil {
		return "", false
	}
	events, err := ss.ReadTranscriptEvents(r.Context(), studioChatAppName, effectiveUserID(r), sessionID)
	if err != nil {
		return "", false
	}
	return readArtifactContentFromEventSlice(events, filePath)
}
