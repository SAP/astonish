package sandbox

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/SAP/astonish/pkg/store"
)

// SessionWorkspaceBinder is optional trusted composition; binding is immutable
// and must be recorded before session preparation. It never acquires compute.
type SessionWorkspaceBinder interface {
	BindSessionWorkspace(string, store.FileStorageBinding) error
}

// DefaultSessionWorkspaceMount is where shared, always-available session file
// storage is mounted inside managed compute. Files outside it live only in
// disposable compute and are not served by the file service.
const DefaultSessionWorkspaceMount = "/workspace"

// SessionWorkspaceMountOrDefault returns the trusted mount path, defaulting to
// DefaultSessionWorkspaceMount.
func SessionWorkspaceMountOrDefault(mountPath string) string {
	if mountPath == "" {
		return DefaultSessionWorkspaceMount
	}
	return mountPath
}

type SessionWorkspace struct {
	Binding   store.FileStorageBinding
	MountPath string
}

func (w SessionWorkspace) Validate() error {
	if err := w.Binding.Validate(); err != nil {
		return err
	}
	if w.Binding.Adapter != store.SharedFilesV1 {
		return errors.New("legacy workspace must use its recorded adapter")
	}
	if !strings.HasPrefix(w.MountPath, "/") || path.Clean(w.MountPath) != w.MountPath || w.MountPath == "/" || strings.Contains(w.MountPath, "\x00") {
		return errors.New("invalid workspace mount path")
	}
	return nil
}

// SessionWorkspaceInitializer allocates scoped storage, not execution resources.
type SessionWorkspaceInitializer interface {
	InitializeSessionWorkspace(context.Context, store.FileStorageBinding) error
}
