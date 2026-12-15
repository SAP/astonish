package astonish

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
	"golang.org/x/term"
)

// Internal, ungated sandbox plumbing. Authorization is the outer Unix peer's
// UID, never login state or possession of the public run token.
func handleRunSupervisorCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: astonish run-supervisor {serve,hello,open,launch,seal,terminate,mount-public,port-relay,service-start,service-stop,service-status}")
	}
	if args[0] == "idmap-userns" {
		return sandbox.RunSupervisorIDMapUserNS()
	}
	if args[0] == "worker" {
		return sandbox.RunSupervisorWorker()
	}
	if args[0] == "exec-worker" {
		return sandbox.RunSupervisorExecWorker()
	}
	if args[0] == "port-relay" {
		return runSupervisorPortRelay(args[1:], os.Stdin, os.Stdout)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	err := runSupervisorCommand(ctx, args, os.Stdin, os.Stdout, os.Stderr)
	var exit *RunSupervisorExitError
	if errors.As(err, &exit) {
		os.Exit(exit.Code)
	}
	return err
}
func runSupervisorCommand(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	if len(args) == 0 {
		return errors.New("supervisor operation required")
	}
	fs := flag.NewFlagSet("run-supervisor "+args[0], flag.ContinueOnError)
	fs.SetOutput(errOut)
	source := fs.String("source", "", "canonical service public subtree mount")
	target := fs.String("target", "", "exact declared workspace/home target")
	socket := fs.String("socket", "/run/astonish-supervisor/control.sock", "outer supervisor socket")
	root := fs.String("rootfs", "/sandbox/rootfs", "composed workload root")
	cgroup := fs.String("cgroup-root", "/sys/fs/cgroup/astonish-runs", "dedicated empty outer cgroup v2 hierarchy")
	worker := fs.String("worker-binary", "/usr/local/bin/astonish", "trusted outer binary")
	incarnation := fs.String("incarnation", "", "physical incarnation UUID")
	uid := fs.Uint("uid", 1000, "workload UID (nonzero)")
	gid := fs.Uint("gid", 1000, "workload GID (nonzero)")
	boot := fs.String("boot-id", "", "observed supervisor boot UUID")
	token := fs.String("token-json", "", "exact ComputeRunToken JSON (not a bearer credential)")
	workdir := fs.String("workdir", "/", "workload working directory")
	tty := fs.Bool("tty", false, "allocate isolated native PTY")
	rows := fs.Uint("rows", 24, "PTY rows")
	cols := fs.Uint("cols", 80, "PTY columns")
	framed := fs.Bool("framed", false, "typed input/resize and output/result JSON frames")
	secretFiles := fs.String("secret-files-json", "", "Open-only map of ephemeral secret filenames to base64 bytes")
	authorityIDs := fs.String("authority-ids-json", "", "Open-only IDs of explicitly revocable scoped grants")
	service := fs.String("service", "", "fixed session service (service-* operations only)")
	width := fs.Int("width", 0, "session service viewport width")
	height := fs.Int("height", 0, "session service viewport height")
	var env supervisorEnvironment
	fs.Var(&env, "env", "explicit workload KEY=VALUE (repeatable)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if args[0] == "mount-public" {
		if len(fs.Args()) != 0 || *uid > 0xffffffff || *gid > 0xffffffff {
			return errors.New("invalid public mount arguments or uid/gid")
		}
		return sandbox.MountSupervisorPublic(ctx, *source, *target, uint32(*uid), uint32(*gid))
	}
	if *source != "" || *target != "" {
		return errors.New("public mount paths require mount-public")
	}
	if args[0] == "serve" {
		id, err := uuid.Parse(*incarnation)
		if err != nil {
			return fmt.Errorf("incarnation: %w", err)
		}
		if *uid > 0xffffffff || *gid > 0xffffffff {
			return errors.New("workload uid/gid out of range")
		}
		service, err := sandbox.NewRunSupervisor(sandbox.RunSupervisorConfig{Socket: *socket, RootFS: *root, CgroupRoot: *cgroup, WorkerBinary: *worker, Incarnation: sandbox.ComputeIncarnation(id), UID: uint32(*uid), GID: uint32(*gid)})
		if err != nil {
			return err
		}
		return service.Serve(ctx)
	}
	switch args[0] {
	case sandbox.RunSupervisorServiceStart, sandbox.RunSupervisorServiceStop, sandbox.RunSupervisorServiceStatus:
		return runSupervisorServiceCommand(ctx, args[0], *socket, *boot, *service, *width, *height, len(fs.Args()) != 0 || len(env) != 0, out, errOut)
	}
	if *service != "" {
		return errors.New("--service requires a service-* operation")
	}
	if *rows == 0 || *cols == 0 || *rows > 65535 || *cols > 65535 {
		return errors.New("invalid PTY size")
	}
	req := sandbox.RunSupervisorRequest{Operation: args[0], Argv: fs.Args(), Env: env, Workdir: *workdir, TTY: *tty, Rows: uint16(*rows), Cols: uint16(*cols)}
	if *secretFiles != "" || *authorityIDs != "" {
		if req.Operation != sandbox.RunSupervisorOpen {
			return errors.New("grant declarations require open")
		}
		if *secretFiles != "" {
			if err := json.Unmarshal([]byte(*secretFiles), &req.SecretFiles); err != nil {
				return err
			}
		}
		if *authorityIDs != "" {
			if err := json.Unmarshal([]byte(*authorityIDs), &req.AuthorityIDs); err != nil {
				return err
			}
		}
	}
	switch args[0] {
	case sandbox.RunSupervisorHello:
	case sandbox.RunSupervisorOpen, sandbox.RunSupervisorLaunch, sandbox.RunSupervisorSeal, sandbox.RunSupervisorTerminate:
		id, err := uuid.Parse(*boot)
		if err != nil {
			return fmt.Errorf("boot-id: %w", err)
		}
		req.BootID = id
		if err := json.Unmarshal([]byte(*token), &req.Token); err != nil {
			return fmt.Errorf("token-json: %w", err)
		}
		if err := req.Token.Validate(); err != nil {
			return err
		}
	default:
		return errors.New("unknown supervisor operation")
	}
	var frame sandbox.RunSupervisorFrame
	var err error
	if *framed && req.Operation == sandbox.RunSupervisorLaunch {
		input := make(chan sandbox.RunSupervisorFrame)
		pumpCtx, pumpCancel := context.WithCancel(ctx)
		defer pumpCancel()
		reader, e := sandbox.RunSupervisorInput(pumpCtx, in)
		if e != nil {
			return e
		}
		pumpDone := make(chan struct{})
		stopPump := func() {
			pumpCancel()
			if owned, ok := in.(sandbox.RunSupervisorOwnedInput); ok {
				_ = owned.Close()
			}
			<-pumpDone
		}
		defer stopPump()
		go func() {
			defer close(pumpDone)
			defer close(input)
			dec := json.NewDecoder(reader)
			for {
				var f sandbox.RunSupervisorFrame
				if dec.Decode(&f) != nil {
					return
				}
				select {
				case input <- f:
				case <-pumpCtx.Done():
					return
				}
			}
		}()
		var mu sync.Mutex
		send := func(f sandbox.RunSupervisorFrame) error {
			mu.Lock()
			defer mu.Unlock()
			return json.NewEncoder(out).Encode(f)
		}
		frame, err = sandbox.CallRunSupervisorFrames(ctx, *socket, req, input, supervisorFrameWriter{sandbox.RunSupervisorFrameStdout, send}, supervisorFrameWriter{sandbox.RunSupervisorFrameStderr, send})
		stopPump()
		if err != nil {
			return err
		}
		return send(frame)
	} else if *tty && req.Operation == sandbox.RunSupervisorLaunch {
		file, ok := in.(*os.File)
		if !ok || !term.IsTerminal(int(file.Fd())) {
			return errors.New("native terminal required (use --framed for remote PTY transport)")
		}
		fd := int(file.Fd())
		state, e := term.MakeRaw(fd)
		if e != nil {
			return e
		}
		defer term.Restore(fd, state)
		if w, h, e := term.GetSize(fd); e == nil && w > 0 && h > 0 {
			req.Rows = uint16(h)
			req.Cols = uint16(w)
		}
		input := make(chan sandbox.RunSupervisorFrame, 8)
		pumpCtx, pumpCancel := context.WithCancel(ctx)
		defer pumpCancel()
		reader, e := sandbox.RunSupervisorInput(pumpCtx, in)
		if e != nil {
			return e
		}
		var pumps sync.WaitGroup
		defer func() { pumpCancel(); pumps.Wait() }()
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		defer signal.Stop(winch)
		pumps.Add(2)
		go func() {
			defer pumps.Done()
			for {
				select {
				case <-winch:
					w, h, e := term.GetSize(fd)
					if e == nil && w > 0 && h > 0 {
						select {
						case input <- sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameResize, Rows: uint16(h), Cols: uint16(w)}:
						case <-pumpCtx.Done():
							return
						}
					}
				case <-pumpCtx.Done():
					return
				}
			}
		}()
		go func() {
			defer pumps.Done()
			b := make([]byte, 32<<10)
			for {
				n, e := reader.Read(b)
				if n > 0 {
					select {
					case input <- sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameStdin, Data: append([]byte(nil), b[:n]...)}:
					case <-pumpCtx.Done():
						return
					}
				}
				if e != nil {
					select {
					case input <- sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameEOF}:
					case <-pumpCtx.Done():
					}
					return
				}
			}
		}()
		frame, err = sandbox.CallRunSupervisorFrames(ctx, *socket, req, input, out, errOut)
		pumpCancel()
		pumps.Wait()
	} else {
		frame, err = sandbox.CallRunSupervisor(ctx, *socket, req, in, out, errOut)
	}
	if err != nil {
		return err
	}
	if args[0] == sandbox.RunSupervisorLaunch {
		if frame.ExitCode != 0 {
			return &RunSupervisorExitError{Code: frame.ExitCode}
		}
		return nil
	}
	return json.NewEncoder(out).Encode(frame)
}

type supervisorEnvironment []string

func (e *supervisorEnvironment) String() string { return "explicit workload environment" }
func (e *supervisorEnvironment) Set(v string) error {
	for i, c := range v {
		if c == '=' && i > 0 {
			*e = append(*e, v)
			return nil
		}
	}
	return errors.New("env must be KEY=VALUE")
}

// RunSupervisorExitError carries the genuine command status through testable CLI
// plumbing. The internal top-level handler exits only after terminal restoration.
type RunSupervisorExitError struct{ Code int }

func (e *RunSupervisorExitError) Error() string {
	return fmt.Sprintf("workload exited with status %d", e.Code)
}
func (e *RunSupervisorExitError) ExitCode() int { return e.Code }

type supervisorFrameWriter struct {
	kind sandbox.RunSupervisorFrameType
	send func(sandbox.RunSupervisorFrame) error
}

func (w supervisorFrameWriter) Write(p []byte) (int, error) {
	if err := w.send(sandbox.RunSupervisorFrame{Type: w.kind, Data: p}); err != nil {
		return 0, err
	}
	return len(p), nil
}

// runSupervisorPortRelay relays stdio to one loopback port. It is executed by
// the trusted outer binary only; it reads no environment and execs nothing.
func runSupervisorPortRelay(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("run-supervisor port-relay", flag.ContinueOnError)
	port := fs.Int("port", 0, "loopback port (1-65535)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(fs.Args()) != 0 {
		return errors.New("port-relay accepts no command")
	}
	return sandbox.RunSupervisorPortRelay(*port, in, out)
}

// runSupervisorServiceCommand starts, stops or reports the fixed session
// service. Callers cannot pass a command or environment to it.
func runSupervisorServiceCommand(ctx context.Context, op, socket, boot, service string, width, height int, extra bool, out, errOut io.Writer) error {
	if extra {
		return errors.New("session service accepts no command or environment")
	}
	if sandbox.SessionServiceID(service) != sandbox.SessionServiceBrowser {
		return errors.New("--service=browser required")
	}
	id, err := uuid.Parse(boot)
	if err != nil {
		return fmt.Errorf("boot-id: %w", err)
	}
	req := sandbox.RunSupervisorRequest{Operation: op, BootID: id, Service: sandbox.SessionServiceBrowser, Viewport: sandbox.Viewport{W: width, H: height}}
	frame, err := sandbox.CallRunSupervisor(ctx, socket, req, nil, nil, errOut)
	if err != nil {
		return err
	}
	if op == sandbox.RunSupervisorServiceStatus {
		_, err = fmt.Fprintln(out, frame.ServiceState)
		return err
	}
	return nil
}
