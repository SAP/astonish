package docker

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

// EnvSandboxDir overrides the root of the Docker backend's layers and uppers
// directories (<dir>/layers, <dir>/uppers). Explicit Config values win.
const EnvSandboxDir = "ASTONISH_SANDBOX_DIR"

// probeWhiteout creates and removes a file named like an overlay whiteout
// (.wh.*) in dir. Overlay filesystems such as fuse-overlayfs refuse such
// names (EINVAL), and layer extraction needs them. Replaced in tests.
var probeWhiteout = func(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- layers dir is world-readable by design
		return err
	}
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	p := filepath.Join(dir, ".wh.astonish-probe-"+hex.EncodeToString(b[:]))
	f, err := os.Create(p) // #nosec G304 -- fixed name inside the configured layers dir
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(p)
}

// checkLayersWhiteouts fails early, before any build step, when LayersDir
// cannot hold overlay whiteout files. The result is cached per backend.
func (db *DockerBackend) checkLayersWhiteouts() error {
	db.whiteoutOnce.Do(func() {
		if err := probeWhiteout(db.cfg.LayersDir); err != nil {
			db.whiteoutErr = fmt.Errorf("sandbox/docker: layers directory %s cannot store overlay whiteout files (.wh.*) — it is on an overlay filesystem (%v). Point %s at a directory on a regular filesystem (in Code Cloud: /astonish/session-data/astonish)", db.cfg.LayersDir, err, EnvSandboxDir)
		}
	})
	return db.whiteoutErr
}
