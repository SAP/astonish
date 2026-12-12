package k8s

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// A durable terminal prefix must never erase invalid framing or metadata. The
// HTTP operation owns its cancellation, not its caller or any compute resource.
func TestBotHomeFilesProtocolErrorOrdering(t *testing.T) {
	for _, protocol := range []string{"oversized-frame", "invalid-frame", "malformed-metadata"} {
		for _, terminal := range []string{sandbox.FileServiceDurable, sandbox.FileServiceFailed} {
			t.Run(protocol+"/"+terminal, func(t *testing.T) {
				var calls atomic.Int32
				b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
					calls.Add(1)
					switch protocol {
					case "oversized-frame":
						var header [5]byte
						header[0] = 1
						binary.BigEndian.PutUint32(header[1:], 0xffffffff)
						_, _ = w.Write(header[:])
					case "invalid-frame":
						sharedHomeFrame(w, 99, nil)
					case "malformed-metadata":
						sharedHomeFrame(w, 1, []byte("{bad}\n"))
					}
					sharedHomeTerminal(w, g, terminal)
				})
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				if _, err := b.StatBotHomeFile(parent, h, "x"); err == nil {
					t.Fatal("protocol rejection lost after terminal")
				}
				if parent.Err() != nil {
					t.Fatal("operation cancelled caller")
				}
				if calls.Load() != 1 {
					t.Fatalf("protocol failure replayed: %d", calls.Load())
				}
			})
		}
	}
}

func TestBotHomeFilesMissingAndUnsafe(t *testing.T) {
	b, h, root := localHomeFilesBackend(t)
	if err := os.WriteFile(filepath.Join(root, "public/existing.md"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(path string, want error) {
		t.Helper()
		if entry, err := b.StatBotHomeFile(t.Context(), h, path); !errors.Is(err, want) || entry != nil {
			t.Fatalf("stat %q got %+v %v want %v", path, entry, err, want)
		}
		stream, err := b.OpenBotHomeFile(t.Context(), h, path, store.BotFileRange{})
		if stream != nil {
			_ = stream.Close()
		}
		if !errors.Is(err, want) || stream != nil {
			t.Fatalf("open %q got %v want %v", path, err, want)
		}
	}
	// Missing files in a safe tree retain their ordinary not-found classification.
	for _, path := range []string{"SOUL.md", "missing/SOUL.md"} {
		t.Run("safe/"+path, func(t *testing.T) { check(path, store.ErrBotNotFound) })
	}
	if err := os.Symlink(root, filepath.Join(root, "public/escape")); err != nil {
		t.Fatal(err)
	}
	// Whole-tree validation denies every operation while a hostile inode exists,
	// including reads of otherwise safe files and missing paths.
	for _, path := range []string{"SOUL.md", "missing/SOUL.md", "escape/missing", "escape", "existing.md"} {
		t.Run("unsafe/"+path, func(t *testing.T) { check(path, sandbox.ErrFileServiceDenied) })
	}
	if err := os.Remove(filepath.Join(root, "public/escape")); err != nil {
		t.Fatal(err)
	}
	if entry, err := b.StatBotHomeFile(t.Context(), h, "existing.md"); err != nil || entry.SizeBytes != 2 {
		t.Fatalf("entry=%+v err=%v", entry, err)
	}
	if raw, err := os.ReadFile(filepath.Join(root, "public/existing.md")); err != nil || string(raw) != "ok" {
		t.Fatalf("denied reads changed existing bytes: %q %v", raw, err)
	}
	if err := os.RemoveAll(filepath.Join(root, "public")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.StatBotHomeFile(t.Context(), h, "SOUL.md"); err == nil || errors.Is(err, store.ErrBotNotFound) {
		t.Fatalf("missing physical root must fail closed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "public")); !os.IsNotExist(err) {
		t.Fatal("read provisioned root")
	}
}

func TestBotHomeFilesErrorResponseJoin(t *testing.T) {
	for _, tc := range []struct {
		name, wire string
		want       error
	}{
		{"missing", "{\"error\":{\"code\":\"not_found\"}}\n", store.ErrBotNotFound},
		{"forbidden", "{\"error\":{\"code\":\"forbidden\"}}\n", store.ErrBotForbidden},
		{"malformed", "{bad}\n", nil}, {"truncated", "{\"path\":", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, state := range []string{sandbox.FileServiceDurable, sandbox.FileServiceFailed} {
				var calls atomic.Int32
				b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
					calls.Add(1)
					sharedHomeFrame(w, 1, []byte(tc.wire))
					sharedHomeTerminal(w, g, state)
				})
				_, err := b.StatBotHomeFile(t.Context(), h, "x")
				if err == nil {
					t.Fatal("error response accepted")
				}
				if state == sandbox.FileServiceDurable && tc.want != nil && !errors.Is(err, tc.want) {
					t.Fatalf("classification discarded: %v", err)
				}
				if state == sandbox.FileServiceFailed && !strings.Contains(err.Error(), "file operation failed") {
					t.Fatalf("terminal failure discarded: %v", err)
				}
				if calls.Load() != 1 {
					t.Fatal("error response replayed")
				}
			}
		})
	}
}

func TestBotHomeFilesRejectMalformedRequestBeforeAPI(t *testing.T) {
	b, h := sharedHomeFilesBackend(t, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) {
		t.Error("invalid request reached file service")
	})
	for _, path := range []string{"", "/etc/passwd", "../private", "a//b", "."} {
		if _, err := b.StatBotHomeFile(t.Context(), h, path); !errors.Is(err, store.ErrBotInvalid) {
			t.Fatalf("stat %q: %v", path, err)
		}
		if _, err := b.OpenBotHomeFile(t.Context(), h, path, store.BotFileRange{}); !errors.Is(err, store.ErrBotInvalid) {
			t.Fatalf("open %q: %v", path, err)
		}
	}
	if _, err := b.ListBotHomeFiles(t.Context(), h, ".", "../foreign", 1); !errors.Is(err, store.ErrBotInvalid) {
		t.Fatal(err)
	}
	if _, err := b.OpenBotHomeFile(t.Context(), h, "safe", store.BotFileRange{Offset: -1}); !errors.Is(err, store.ErrBotInvalid) {
		t.Fatal(err)
	}
}

// Shared layout authority is the signed binding; control files replace the old
// writable .owner marker and are never exposed to compute.
func TestBotHomeFilesRootIdentity(t *testing.T) {
	for _, mode := range []string{"wrong-owner", "public-symlink", "private-symlink", "control-symlink", "control-lock-symlink", "control-lock-hardlink"} {
		t.Run(mode, func(t *testing.T) {
			b, h, root := localHomeFilesBackend(t)
			outside := t.TempDir()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(os.WriteFile(filepath.Join(outside, "file.txt"), []byte("outside"), 0600))
			switch mode {
			case "wrong-owner":
				h = h.Clone()
				h.Scope.UserID = "foreign"
			case "public-symlink", "private-symlink", "control-symlink":
				name := strings.TrimSuffix(mode, "-symlink")
				must(os.RemoveAll(filepath.Join(root, name)))
				must(os.Symlink(outside, filepath.Join(root, name)))
			case "control-lock-symlink":
				lock := filepath.Join(root, "control/resource-lock")
				must(os.Remove(lock))
				must(os.Symlink(filepath.Join(outside, "file.txt"), lock))
			case "control-lock-hardlink":
				must(os.Link(filepath.Join(root, "control/resource-lock"), filepath.Join(outside, "lock")))
			}
			approved := false
			if mode == "private-symlink" {
				_, err := b.PutBotContent(t.Context(), h, store.BotContentArtifact, 1, strings.NewReader("x"), 1, func(f func() error) error { approved = true; return f() })
				if err == nil || approved {
					t.Fatalf("unsafe private root accepted: approved=%v err=%v", approved, err)
				}
			} else if _, err := b.StatBotHomeFile(t.Context(), h, "file.txt"); err == nil {
				t.Fatal("unsafe physical root or owner accepted")
			}
			raw, err := os.ReadFile(filepath.Join(outside, "file.txt"))
			must(err)
			if string(raw) != "outside" {
				t.Fatal("outside file mutated")
			}
			entries, err := os.ReadDir(outside)
			must(err)
			want := 1
			if mode == "control-lock-hardlink" {
				want++
			}
			if len(entries) != want {
				t.Fatal("outside root mutated")
			}
		})
	}
}

func TestBotHomeFilesNoFallbackOrReplay(t *testing.T) {
	for _, mode := range []string{"denied", "replay", "failed", "uncertain", "missing-terminal"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
				calls.Add(1)
				switch mode {
				case "denied":
					http.Error(w, "denied", http.StatusForbidden)
				case "replay":
					http.Error(w, "replay", http.StatusConflict)
				case "failed":
					sharedHomeTerminal(w, g, sandbox.FileServiceFailed)
				case "uncertain":
					sharedHomeTerminal(w, g, sandbox.FileServiceUncertain)
				case "missing-terminal":
					sharedHomeFrame(w, 1, []byte("{\"path\":\"x\"}\n"))
				}
			})
			if err := b.BindBotHomeSession(h, "canonical"); err != nil {
				t.Fatal(err)
			}
			_, err := b.StatBotHomeFile(t.Context(), h, "x")
			if err == nil {
				t.Fatal("unproven file operation accepted")
			}
			if mode == "denied" && !errors.Is(err, sandbox.ErrFileServiceDenied) {
				t.Fatal(err)
			}
			if mode == "replay" && !errors.Is(err, sandbox.ErrFileServiceReplay) {
				t.Fatal(err)
			}
			if mode == "uncertain" && !errors.Is(err, sandbox.ErrFileServiceUncertain) {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Fatalf("service failure replayed: %d", calls.Load())
			}
		})
	}
}

func TestBotHomeFilesMetadataLineParity(t *testing.T) {
	b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
		sharedHomeFrame(w, 1, []byte("{\"error\":{\"code\":\"not_found\"}}\n"))
		sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
	})
	if _, err := b.StatBotHomeFile(t.Context(), h, "missing"); !errors.Is(err, store.ErrBotNotFound) {
		t.Fatal(err)
	}
	if s, err := b.OpenBotHomeFile(t.Context(), h, "missing", store.BotFileRange{}); !errors.Is(err, store.ErrBotNotFound) {
		if s != nil {
			_ = s.Close()
		}
		t.Fatal(err)
	}
}
