package store

import (
	"errors"
	"io"
	"time"
)

// SessionFileKind distinguishes regular files from directories in the shared
// session workspace.
type SessionFileKind string

// SessionFilePreviewKind tells clients whether a file may be previewed inline.
type SessionFilePreviewKind string

const (
	SessionFileRegular         SessionFileKind        = "file"
	SessionFileDirectory       SessionFileKind        = "directory"
	SessionFilePreviewText     SessionFilePreviewKind = "text"
	SessionFilePreviewDownload SessionFilePreviewKind = "download"
	SessionFilePageDefault                            = 100
	SessionFilePageMax                                = 500
	SessionFilePreviewMaxBytes int64                  = 256 << 10
)

// SessionFileEntry is public metadata for one file in a session workspace.
type SessionFileEntry struct {
	Path       string                 `json:"path"`
	Kind       SessionFileKind        `json:"kind"`
	SizeBytes  int64                  `json:"size_bytes"`
	ModifiedAt time.Time              `json:"modified_at"`
	Freshness  string                 `json:"freshness"`
	SHA256     string                 `json:"sha256,omitempty"`
	Preview    SessionFilePreviewKind `json:"preview"`
}

// SessionFilePage is one bounded directory listing page.
type SessionFilePage struct {
	Entries []SessionFileEntry `json:"entries"`
	Next    string             `json:"next,omitempty"`
}

// SessionFileRange selects bytes. Length zero means through EOF; negative
// values are rejected.
type SessionFileRange struct{ Offset, Length int64 }

// Validate rejects negative or overflowing ranges.
func (r SessionFileRange) Validate() error {
	if r.Offset < 0 || r.Length < 0 || r.Length > (1<<63-1)-r.Offset {
		return ErrSessionFileInvalid
	}
	return nil
}

// SessionFileStream must cancel and join the owned transport on Close; reads
// surface terminal errors.
type SessionFileStream struct {
	io.ReadCloser
	Entry SessionFileEntry
}

var (
	ErrSessionFileConflict    = errors.New("session file revision conflict")
	ErrSessionFileForbidden   = errors.New("session file operation forbidden")
	ErrSessionFileUnsupported = errors.New("session file capability unsupported")
	ErrSessionFileNotFound    = errors.New("session file not found")
	ErrSessionFileInvalid     = errors.New("invalid session file request")
)
