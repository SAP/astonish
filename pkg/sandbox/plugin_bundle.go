package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/SAP/astonish/pkg/config"
)

// PluginBundleBaseDir is the in-sandbox directory plugin packages are
// unpacked into (one subdirectory per package digest hex). It is excluded
// from environment snapshots.
const PluginBundleBaseDir = "/opt/astonish/plugins"

var (
	pluginBundleDigestRe = regexp.MustCompile(`^sha256:([0-9a-f]{64})$`)
	pluginBundleDataRe   = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)

	// materializedPluginBundles records session+digest pairs already
	// materialised by this process, so repeated Connects are no-ops.
	materializedPluginBundles sync.Map
)

// PluginBundleRoot returns the in-sandbox root of the package with digest.
func PluginBundleRoot(digest string) (string, error) {
	m := pluginBundleDigestRe.FindStringSubmatch(digest)
	if m == nil {
		return "", fmt.Errorf("invalid plugin bundle digest %q", digest)
	}
	return PluginBundleBaseDir + "/" + m[1], nil
}

func validPluginDataDir(dir string) bool {
	if !pluginBundleDataRe.MatchString(dir) {
		return false
	}
	for _, part := range strings.Split(dir, "/") {
		if part == ".." || part == "." {
			return false
		}
	}
	return true
}

// MaterializePluginBundle makes sure the plugin package described by b is
// unpacked inside the session's sandbox at PluginBundleRoot(b.Digest), and
// that b.DataDir exists. Every package path is derived from the hex digest
// only. Repeat calls for the same session and digest are no-ops.
func MaterializePluginBundle(ctx context.Context, backend Backend, sessionID string, b *config.PluginBundle) error {
	if b == nil {
		return nil
	}
	if backend == nil || sessionID == "" {
		return errors.New("plugin bundle: backend and session are required")
	}
	root, err := PluginBundleRoot(b.Digest)
	if err != nil {
		return err
	}
	if b.DataDir != "" && !validPluginDataDir(b.DataDir) {
		return fmt.Errorf("plugin bundle: invalid data dir %q", b.DataDir)
	}
	key := sessionID + "\x00" + b.Digest
	if _, done := materializedPluginBundles.Load(key); done {
		return nil
	}
	hex := strings.TrimPrefix(root, PluginBundleBaseDir+"/")

	ready, err := backend.Exec(ctx, sessionID, ExecSpec{Command: []string{"test", "-f", root + "/.ready"}})
	if err != nil || ready == nil || ready.ExitCode != 0 {
		if b.Load == nil {
			return errors.New("plugin bundle: no package loader")
		}
		data, err := b.Load(ctx)
		if err != nil {
			return fmt.Errorf("plugin bundle: load package: %w", err)
		}
		tmp := "/tmp/astonish-plugin-" + hex + ".tgz"
		if err := backend.PushFile(ctx, sessionID, tmp, bytes.NewReader(data), 0o600); err != nil {
			return fmt.Errorf("plugin bundle: push package: %w", err)
		}
		script := fmt.Sprintf("set -e; mkdir -p %[1]s; rm -rf %[2]s.tmp; mkdir -p %[2]s.tmp; tar -xzf %[3]s -C %[2]s.tmp; touch %[2]s.tmp/.ready; rm -rf %[2]s; mv %[2]s.tmp %[2]s; rm -f %[3]s",
			PluginBundleBaseDir, root, tmp)
		res, err := backend.Exec(ctx, sessionID, ExecSpec{Command: []string{"sh", "-c", script}})
		if err != nil {
			return fmt.Errorf("plugin bundle: unpack: %w", err)
		}
		if res != nil && res.ExitCode != 0 {
			return fmt.Errorf("plugin bundle: unpack exited %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
		}
	}
	if b.DataDir != "" {
		res, err := backend.Exec(ctx, sessionID, ExecSpec{Command: []string{"mkdir", "-p", b.DataDir}})
		if err != nil {
			return fmt.Errorf("plugin bundle: create data dir: %w", err)
		}
		if res != nil && res.ExitCode != 0 {
			return fmt.Errorf("plugin bundle: create data dir exited %d", res.ExitCode)
		}
	}
	materializedPluginBundles.Store(key, struct{}{})
	return nil
}

// forgetMaterializedPluginBundles drops the memo (tests only).
func forgetMaterializedPluginBundles() {
	materializedPluginBundles.Range(func(k, _ any) bool { materializedPluginBundles.Delete(k); return true })
}
