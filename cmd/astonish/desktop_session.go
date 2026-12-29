package astonish

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/desktop/sessionhost"
	"github.com/SAP/astonish/pkg/gitutil"
	"github.com/SAP/astonish/pkg/launcher"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui/backend"
)

type desktopSessionFlags struct {
	Dir           string
	Session       string
	Socket        string
	Workspace     backend.WorkspaceMode
	WorkspaceCopy backend.WorkspaceCopyMode
	WorkspaceBase string
}

func parseDesktopSessionFlags(args []string) (desktopSessionFlags, error) {
	fs := flag.NewFlagSet("desktop-session", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "repository directory (absolute, existing)")
	sess := fs.String("session", "", "session id to resume (empty = new session)")
	sock := fs.String("socket", "", "unix socket path (parent dir must be mode 0700)")
	ws := fs.String("workspace", "current", "current or independent (new session in a managed workspace)")
	wsCopy := fs.String("workspace-copy", "", "committed or current-work (with --workspace independent)")
	wsBase := fs.String("workspace-base", "", "base ref of a new workspace (with --workspace independent)")
	if err := fs.Parse(args); err != nil {
		return desktopSessionFlags{}, err
	}
	if fs.NArg() > 0 {
		return desktopSessionFlags{}, fmt.Errorf("desktop-session: unexpected arguments: %v", fs.Args())
	}
	if *dir == "" || !filepath.IsAbs(*dir) {
		return desktopSessionFlags{}, errors.New("desktop-session: --dir must be an absolute path")
	}
	if st, err := os.Stat(*dir); err != nil || !st.IsDir() {
		return desktopSessionFlags{}, fmt.Errorf("desktop-session: --dir %q is not an existing directory", *dir)
	}
	if *sock == "" {
		return desktopSessionFlags{}, errors.New("desktop-session: --socket is required")
	}
	mode := backend.WorkspaceMode(*ws)
	if mode != backend.WorkspaceCurrent && mode != backend.WorkspaceIndependent {
		return desktopSessionFlags{}, fmt.Errorf("desktop-session: --workspace must be current or independent, not %q", *ws)
	}
	if err := launcher.ValidateCodeWorkspaceOptions(mode, *wsBase, backend.WorkspaceCopyMode(*wsCopy)); err != nil {
		return desktopSessionFlags{}, fmt.Errorf("desktop-session: %w", err)
	}
	if mode == backend.WorkspaceIndependent && *sess != "" {
		return desktopSessionFlags{}, errors.New("desktop-session: --workspace independent starts a new session; omit --session")
	}
	return desktopSessionFlags{
		Dir: *dir, Session: *sess, Socket: *sock,
		Workspace: mode, WorkspaceCopy: backend.WorkspaceCopyMode(*wsCopy), WorkspaceBase: *wsBase,
	}, nil
}

// handleDesktopSessionCommand hosts one local Code session for the desktop
// engine on a private Unix socket. Stdout carries exactly one protocol line,
// so all logging goes to <configDir>/logs/desktop-session-<pid>.log.
func handleDesktopSessionCommand(args []string) error {
	flags, err := parseDesktopSessionFlags(args)
	if err != nil {
		return err
	}
	if configDir, err := config.ConfigDirFromBase(""); err == nil {
		logDir := filepath.Join(configDir, "logs")
		if err := os.MkdirAll(logDir, 0o700); err == nil {
			name := fmt.Sprintf("desktop-session-%d.log", os.Getpid())
			if f, err := os.OpenFile(filepath.Join(logDir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				defer f.Close()
				log.SetOutput(f)
			} else {
				log.SetOutput(os.Stderr)
			}
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = launcher.RunDesktopSession(ctx, launcher.DesktopSessionOptions{
		Stdin:      os.Stdin,
		Stdout:     os.Stdout,
		WorkingDir: flags.Dir,
		SessionID:  flags.Session,
		Socket:     flags.Socket,

		Workspace:     flags.Workspace,
		WorkspaceCopy: flags.WorkspaceCopy,
		WorkspaceBase: flags.WorkspaceBase,
	})
	// The session or its workspace is held by another Astonish process.
	if errors.Is(err, persistentsession.ErrCodeSessionLocked) || errors.Is(err, gitutil.ErrWorkspaceBusy) {
		// A distinct exit code tells the engine "held elsewhere" (423)
		// without depending on the wording of the message.
		log.Printf("desktop-session: %v", err)
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(sessionhost.ExitSessionLocked)
	}
	return err
}
