//go:build darwin

package engine

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSaveDownloadQuarantine(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the quarantine attribute is macOS-only")
	}
	t.Setenv(downloadsEnv, t.TempDir())
	e := startEngine(t)
	resp := saveDownloadReq(t, e, "q.pdf", "%PDF-1.4", auth())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var got struct{ Path string }
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	n, err := unix.Getxattr(got.Path, quarantineXattr, buf)
	if err != nil {
		t.Fatalf("getxattr: %v", err)
	}
	v := string(buf[:n])
	if !strings.HasPrefix(v, "0081;") || !strings.Contains(v, ";Astonish;") {
		t.Fatalf("quarantine value %q", v)
	}
}
