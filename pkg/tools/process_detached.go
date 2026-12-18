//go:build unix

package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/secretenv"
)

// Detached processes back the process tools inside a sandbox node. There,
// every tool call is a short-lived `astonish node` process, so an in-memory
// process table (ProcessManager) is lost after one call and its PTY children
// die with it. A detached process instead runs in its own session with its
// state on disk under root/<id>/:
//
//	meta.json  command, workdir, start time
//	pid        wrapper pid (also its process group id)
//	out.log    combined stdout+stderr
//	exit       exit code, written when the command ends
//	stdin      FIFO feeding the command's stdin
//
// Any later node invocation can read, write, list or kill it.

// DefaultDetachedRoot is where sandbox nodes keep detached process state.
const DefaultDetachedRoot = "/tmp/astonish-proc"

const detachedReadLimit = 1 << 20

var (
	detachedMu sync.RWMutex
	detached   *detachedProcs
)

// EnableDetachedProcesses switches background shell_command and the process
// tools to the file-backed manager rooted at root. Called by `astonish node`.
func EnableDetachedProcesses(root string) {
	if root == "" {
		root = DefaultDetachedRoot
	}
	detachedMu.Lock()
	detached = &detachedProcs{root: root}
	detachedMu.Unlock()
}

func detachedManager() *detachedProcs {
	detachedMu.RLock()
	defer detachedMu.RUnlock()
	return detached
}

type detachedProcs struct{ root string }

type detachedMeta struct {
	ID        string    `json:"id"`
	Command   string    `json:"command"`
	WorkDir   string    `json:"workDir,omitempty"`
	StartedAt time.Time `json:"startedAt"`
}

const detachedWrapper = `exec 3<>"$D/stdin"
(cd "$W" 2>/dev/null; exec sh -c "$CMD") <&3 >"$D/out.log" 2>&1
echo $? >"$D/exit.tmp"
mv "$D/exit.tmp" "$D/exit"`

func (d *detachedProcs) dir(id string) (string, error) {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return "", fmt.Errorf("session %q not found", id)
	}
	p := filepath.Join(d.root, id)
	if st, err := os.Stat(filepath.Join(p, "meta.json")); err != nil || st.IsDir() {
		return "", fmt.Errorf("session %q not found", id)
	}
	return p, nil
}

// Start launches command detached and returns its id.
func (d *detachedProcs) Start(command, workDir string) (string, error) {
	id := uuid.NewString()[:8]
	dir := filepath.Join(d.root, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("detached: mkdir: %w", err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "stdin"), 0o600); err != nil {
		return "", fmt.Errorf("detached: mkfifo: %w", err)
	}
	if workDir != "" {
		workDir = expandPath(workDir)
	}
	meta, _ := json.Marshal(detachedMeta{ID: id, Command: command, WorkDir: workDir, StartedAt: time.Now().UTC()})
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		return "", err
	}
	cmd := exec.Command("sh", "-c", detachedWrapper)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = append(append(secretenv.Environ(), ProjectEnv()...),
		"EDITOR=true", "VISUAL=true", "TERM=xterm-256color",
		"PAGER=cat", "GIT_PAGER=cat", "GIT_TERMINAL_PROMPT=0",
		"D="+dir, "W="+workDir, "CMD="+command,
	)
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("failed to start command: %w", err)
	}
	pid := cmd.Process.Pid
	_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(pid)), 0o600)
	// Reap while this process lives; after it exits the wrapper is adopted.
	go func() { _ = cmd.Wait() }()
	return id, nil
}

func (d *detachedProcs) state(dir string) (pid int, running bool, exit *int) {
	raw, _ := os.ReadFile(filepath.Join(dir, "pid"))
	pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
	if b, err := os.ReadFile(filepath.Join(dir, "exit")); err == nil {
		code, convErr := strconv.Atoi(strings.TrimSpace(string(b)))
		if convErr != nil {
			code = -1
		}
		return pid, false, &code
	}
	if pid > 1 && pidAlive(pid) {
		return pid, true, nil
	}
	code := -1
	return pid, false, &code
}

// pidAlive is true for a live, non-zombie process.
func pidAlive(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		s := string(raw)
		if i := strings.LastIndexByte(s, ')'); i >= 0 && i+2 < len(s) && s[i+2] == 'Z' {
			return false
		}
	}
	return true
}

func readTail(path string, limit int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > limit {
		_, _ = f.Seek(st.Size()-limit, io.SeekStart)
	}
	b, _ := io.ReadAll(f)
	return b
}

// Read returns output from offset, the total size and the run state.
func (d *detachedProcs) Read(id string, offset int) (ProcessReadResult, error) {
	dir, err := d.dir(id)
	if err != nil {
		return ProcessReadResult{}, err
	}
	data := readTail(filepath.Join(dir, "out.log"), detachedReadLimit)
	_, running, exit := d.state(dir)
	res := ProcessReadResult{TotalBytes: len(data), Running: running}
	switch {
	case offset <= 0:
		res.Output = string(data)
	case offset < len(data):
		res.Output = string(data[offset:])
	}
	if !running {
		res.ExitCode = exit
	}
	return res, nil
}

// Write sends input to the process stdin and returns the new output.
func (d *detachedProcs) Write(id, input string) (ProcessWriteResult, error) {
	dir, err := d.dir(id)
	if err != nil {
		return ProcessWriteResult{}, err
	}
	if _, running, _ := d.state(dir); !running {
		return ProcessWriteResult{}, fmt.Errorf("process has exited (session %q)", id)
	}
	before := len(readTail(filepath.Join(dir, "out.log"), detachedReadLimit))
	f, err := os.OpenFile(filepath.Join(dir, "stdin"), os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ProcessWriteResult{}, fmt.Errorf("write to process failed: %w", err)
	}
	n, err := f.Write([]byte(input))
	f.Close()
	if err != nil {
		return ProcessWriteResult{}, fmt.Errorf("write to process failed: %w", err)
	}
	time.Sleep(500 * time.Millisecond)
	data := readTail(filepath.Join(dir, "out.log"), detachedReadLimit)
	_, running, exit := d.state(dir)
	res := ProcessWriteResult{BytesWritten: n, TotalBytes: len(data), Running: running}
	if before < len(data) {
		res.Output = string(data[before:])
	}
	if !running {
		res.ExitCode = exit
	}
	return res, nil
}

// List summarises every detached process, optionally filtered.
func (d *detachedProcs) List(filter string) ProcessListResult {
	entries, _ := os.ReadDir(d.root)
	out := ProcessListResult{Sessions: []ProcessSummary{}}
	type item struct {
		s  ProcessSummary
		at time.Time
	}
	var items []item
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(d.root, e.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
		if err != nil {
			continue
		}
		var m detachedMeta
		if json.Unmarshal(raw, &m) != nil || m.ID == "" {
			continue
		}
		if filter != "" && !strings.Contains(m.Command, filter) && !strings.Contains(m.ID, filter) {
			continue
		}
		pid, running, exit := d.state(dir)
		s := ProcessSummary{SessionID: m.ID, Command: m.Command, PID: pid, Running: running}
		end := time.Now()
		if !running {
			s.ExitCode = exit
			if st, err := os.Stat(filepath.Join(dir, "out.log")); err == nil {
				end = st.ModTime()
			}
		}
		if end.After(m.StartedAt) {
			s.Duration = end.Sub(m.StartedAt).Truncate(time.Second).String()
		}
		items = append(items, item{s, m.StartedAt})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
	for _, it := range items {
		out.Sessions = append(out.Sessions, it.s)
	}
	out.Count = len(out.Sessions)
	return out
}

// Kill terminates the process group: TERM, then KILL after 5s.
func (d *detachedProcs) Kill(id string) (ProcessKillResult, error) {
	dir, err := d.dir(id)
	if err != nil {
		return ProcessKillResult{}, err
	}
	pid, running, exit := d.state(dir)
	if !running {
		return ProcessKillResult{Status: "already_exited", ExitCode: exit}, nil
	}
	if pid <= 1 {
		return ProcessKillResult{}, fmt.Errorf("failed to kill process: no pid")
	}
	if own, err := syscall.Getpgid(0); err == nil && own == pid {
		return ProcessKillResult{}, errors.New("refusing to signal own process group")
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && pidAlive(pid) {
		time.Sleep(50 * time.Millisecond)
	}
	// Children that ignored TERM, or that outlived the wrapper, get KILL.
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_, _, exit = d.state(dir)
	return ProcessKillResult{Status: "killed", ExitCode: exit}, nil
}
