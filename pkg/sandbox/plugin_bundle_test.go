package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/config"
)

const testBundleHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// pluginBundleBackend is a fake Backend recording plugin bundle operations.
type pluginBundleBackend struct {
	Backend
	mu      sync.Mutex
	ready   bool
	ops     []string
	pushed  map[string][]byte
	modes   map[string]os.FileMode
	streams []ExecStreamSpec
}

func (b *pluginBundleBackend) Kind() BackendKind { return BackendKindDocker }

func (b *pluginBundleBackend) Exec(_ context.Context, _ string, opts ExecSpec) (*ExecResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cmd := strings.Join(opts.Command, " ")
	b.ops = append(b.ops, "exec:"+cmd)
	if len(opts.Command) > 0 && opts.Command[0] == "test" {
		if b.ready {
			return &ExecResult{ExitCode: 0}, nil
		}
		return &ExecResult{ExitCode: 1}, nil
	}
	if len(opts.Command) == 3 && opts.Command[0] == "sh" {
		b.ready = true
	}
	return &ExecResult{ExitCode: 0}, nil
}

func (b *pluginBundleBackend) PushFile(_ context.Context, _ string, path string, content io.Reader, mode os.FileMode) error {
	data, _ := io.ReadAll(content)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ops = append(b.ops, "push:"+path)
	if b.pushed == nil {
		b.pushed, b.modes = map[string][]byte{}, map[string]os.FileMode{}
	}
	b.pushed[path], b.modes[path] = data, mode
	return nil
}

func (b *pluginBundleBackend) ExecStreaming(_ context.Context, _ string, opts ExecStreamSpec) (ExecStream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ops = append(b.ops, "stream:"+strings.Join(opts.Command, " "))
	b.streams = append(b.streams, opts)
	return nil, errors.New("fake: no stream")
}

func testBundle(loads *int) *config.PluginBundle {
	root := PluginBundleBaseDir + "/" + testBundleHex
	return &config.PluginBundle{
		Digest:  "sha256:" + testBundleHex,
		Root:    root,
		DataDir: "/var/lib/astonish/plugin-data/abcd",
		Cwd:     root + "/server",
		Load: func(context.Context) ([]byte, error) {
			*loads++
			return []byte("tgz-bytes"), nil
		},
	}
}

func TestMaterializeBundlePushThenExecOnce(t *testing.T) {
	forgetMaterializedPluginBundles()
	defer forgetMaterializedPluginBundles()
	ctx := context.Background()
	be := &pluginBundleBackend{}
	loads := 0
	b := testBundle(&loads)
	for i := 0; i < 3; i++ {
		if err := MaterializePluginBundle(ctx, be, "sess-1", b); err != nil {
			t.Fatal(err)
		}
	}
	if loads != 1 {
		t.Fatalf("Load called %d times, want 1", loads)
	}
	tmp := "/tmp/astonish-plugin-" + testBundleHex + ".tgz"
	if string(be.pushed[tmp]) != "tgz-bytes" || be.modes[tmp] != 0o600 {
		t.Fatalf("pushed = %q mode %o", be.pushed[tmp], be.modes[tmp])
	}
	// test -f, push, unpack, mkdir data — in that order, exactly once.
	if len(be.ops) != 4 {
		t.Fatalf("ops = %v", be.ops)
	}
	if !strings.HasPrefix(be.ops[0], "exec:test -f "+b.Root+"/.ready") || be.ops[1] != "push:"+tmp ||
		!strings.HasPrefix(be.ops[2], "exec:sh -c ") || be.ops[3] != "exec:mkdir -p "+b.DataDir {
		t.Fatalf("ops order = %v", be.ops)
	}
	for _, want := range []string{"tar -xzf " + tmp + " -C " + b.Root + ".tmp", "touch " + b.Root + ".tmp/.ready", "mv " + b.Root + ".tmp " + b.Root, "rm -f " + tmp} {
		if !strings.Contains(be.ops[2], want) {
			t.Errorf("unpack script missing %q: %s", want, be.ops[2])
		}
	}

	// A new session whose sandbox already has the package skips the push.
	be2 := &pluginBundleBackend{ready: true}
	if err := MaterializePluginBundle(ctx, be2, "sess-2", b); err != nil {
		t.Fatal(err)
	}
	if loads != 1 || len(be2.pushed) != 0 || len(be2.ops) != 2 {
		t.Fatalf("ready sandbox: loads=%d ops=%v", loads, be2.ops)
	}

	// Invalid digests and data dirs are rejected before any backend call.
	be3 := &pluginBundleBackend{}
	if err := MaterializePluginBundle(ctx, be3, "s", &config.PluginBundle{Digest: "sha256:../../etc"}); err == nil {
		t.Error("invalid digest accepted")
	}
	if err := MaterializePluginBundle(ctx, be3, "s", &config.PluginBundle{Digest: b.Digest, DataDir: "/x/../etc; rm -rf /"}); err == nil {
		t.Error("invalid data dir accepted")
	}
	if len(be3.ops) != 0 {
		t.Errorf("backend called for invalid bundle: %v", be3.ops)
	}
}

func TestConnectSetsPluginEnvAndCwd(t *testing.T) {
	forgetMaterializedPluginBundles()
	defer forgetMaterializedPluginBundles()
	be := &pluginBundleBackend{}
	loads := 0
	b := testBundle(&loads)
	cfg := config.MCPServerConfig{
		Command: b.Root + "/bin/server",
		Args:    []string{"--stdio"},
		Env:     map[string]string{"PLUGIN_ROOT": "/evil", "FOO": "bar"},
		Bundle:  b,
	}
	tr, _ := NewBackendMCPTransport(be, "sess-c", cfg)
	if _, err := tr.Connect(context.Background()); err == nil {
		t.Fatal("fake stream should fail Connect")
	}
	if len(be.streams) != 1 {
		t.Fatalf("streams = %d, ops=%v", len(be.streams), be.ops)
	}
	pushAt, streamAt := -1, -1
	for i, op := range be.ops {
		if strings.HasPrefix(op, "push:") && pushAt < 0 {
			pushAt = i
		}
		if strings.HasPrefix(op, "stream:") {
			streamAt = i
		}
	}
	if pushAt < 0 || streamAt < pushAt {
		t.Fatalf("bundle push must precede exec: %v", be.ops)
	}
	spec := be.streams[0]
	if spec.Env["PLUGIN_ROOT"] != b.Root || spec.Env["PLUGIN_DATA"] != b.DataDir || spec.Env["FOO"] != "bar" {
		t.Errorf("env = %v", spec.Env)
	}
	if spec.WorkDir != b.Cwd {
		t.Errorf("workdir = %q, want %q", spec.WorkDir, b.Cwd)
	}
	if strings.Join(spec.Command, " ") != b.Root+"/bin/server --stdio" {
		t.Errorf("command = %v", spec.Command)
	}

	// Without a bundle nothing is materialised and no plugin env is set.
	be2 := &pluginBundleBackend{}
	tr2, _ := NewBackendMCPTransport(be2, "sess-d", config.MCPServerConfig{Command: "server"})
	_, _ = tr2.Connect(context.Background())
	if len(be2.pushed) != 0 || len(be2.streams) != 1 || be2.streams[0].Env["PLUGIN_ROOT"] != "" || be2.streams[0].WorkDir != "" {
		t.Errorf("plain server affected: %v %+v", be2.ops, be2.streams)
	}
}
