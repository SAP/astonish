package docker

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"testing"
	"time"
)

// Wait runs in the background. Output must stay readable after the process
// exits: exec.Cmd's own pipes would be closed by Wait and the reader would
// fail with "file already closed" (flaky CI failure on main, run 49709953851).
func TestExecStreamOutputReadableAfterProcessExit(t *testing.T) {
	for _, separate := range []bool{false, true} {
		var stderr bytes.Buffer
		var sink io.Writer
		if separate {
			sink = &stderr
		}
		cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", "printf out; printf err >&2")
		stream, err := newExecStream(context.Background(), cmd, sink, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Wait(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		got, err := io.ReadAll(stream)
		if err != nil {
			t.Fatalf("separate=%v: read after exit: %v", separate, err)
		}
		want := "outerr"
		if separate {
			want = "out"
		}
		if string(got) != want || (separate && stderr.String() != "err") {
			t.Fatalf("separate=%v: stdout=%q stderr=%q", separate, got, stderr.String())
		}
		if err := stream.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
