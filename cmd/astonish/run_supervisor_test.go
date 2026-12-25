package astonish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
)

func TestRunSupervisorCommandValidation(t *testing.T) {
	cases := [][]string{{}, {"unknown"}, {"open"}, {"serve", "--incarnation", "bad"}, {"launch", "--env", "bad"}}
	for _, args := range cases {
		var out, stderr bytes.Buffer
		if err := runSupervisorCommand(context.Background(), args, nil, &out, &stderr); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
func TestRunSupervisorPublicMountCommandValidation(t *testing.T) {
	for _, args := range [][]string{
		{"mount-public"},
		{"mount-public", "--source=/astonish/shared-files", "--target=/sandbox/rootfs/workspace"},
		{"mount-public", "--uid=4294967296"},
		{"mount-public", "--gid=4294967296"},
		{"mount-public", "--", "unexpected"},
		{"hello", "--source=/astonish/session-workspace"},
	} {
		var out, stderr bytes.Buffer
		if err := runSupervisorCommand(context.Background(), args, nil, &out, &stderr); err == nil {
			t.Fatalf("accepted public mount arguments %v", args)
		}
	}
}

func TestRunSupervisorEnvironment(t *testing.T) {
	var env supervisorEnvironment
	if err := env.Set("KEY=value with spaces"); err != nil {
		t.Fatal(err)
	}
	if len(env) != 1 || env[0] != "KEY=value with spaces" {
		t.Fatal(env)
	}
	if err := env.Set("=bad"); err == nil {
		t.Fatal("empty key accepted")
	}
}
func TestRunSupervisorCommandHelloMissingSocket(t *testing.T) {
	var out, stderr bytes.Buffer
	err := runSupervisorCommand(context.Background(), []string{"hello", "--socket", "/nonexistent/astonish/control.sock"}, nil, &out, &stderr)
	if err == nil || out.Len() != 0 {
		t.Fatalf("missing service falsely certified: %q %v", out.String(), err)
	}
	if strings.Contains(stderr.String(), "update") {
		t.Fatal("protocol channel contaminated")
	}
}

func TestRunSupervisorExitAndFrameOutput(t *testing.T) {
	err := error(&RunSupervisorExitError{Code: 37})
	var status interface{ ExitCode() int }
	if !errors.As(err, &status) || status.ExitCode() != 37 {
		t.Fatal("exit status lost")
	}
	var out bytes.Buffer
	writer := supervisorFrameWriter{kind: sandbox.RunSupervisorFrameStdout, send: func(f sandbox.RunSupervisorFrame) error { return json.NewEncoder(&out).Encode(f) }}
	if n, err := writer.Write([]byte("unchanged output")); err != nil || n != 16 {
		t.Fatalf("%d %v", n, err)
	}
	var frame sandbox.RunSupervisorFrame
	if err := json.Unmarshal(out.Bytes(), &frame); err != nil || string(frame.Data) != "unchanged output" || frame.Type != sandbox.RunSupervisorFrameStdout {
		t.Fatalf("%+v %v", frame, err)
	}
}
