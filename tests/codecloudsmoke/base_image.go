package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func init() { register("base-image", baseImageStage) }

// baseImageStage proves the sandbox image carries the default @base tools:
// with fresh layers (ASTONISH_CC_SANDBOX_DIR), seeding @base is the only
// setup step, the admin base configuration reports the default config as
// provided by the image, configuring it saves without a build, and a new
// session has git, node, ripgrep, Chromium and KasmVNC.
func baseImageStage(h *harness) error {
	dir := os.Getenv("ASTONISH_CC_SANDBOX_DIR")
	if dir == "" {
		h.skip("all", "ASTONISH_CC_SANDBOX_DIR not set (needs fresh sandbox layers)")
		return nil
	}
	start := time.Now()
	if _, err := os.Stat(dir + "/layers/@base/rootfs/etc/astonish-base-image.json"); err != nil {
		body, err := h.sse(http.MethodPost, "/api/sandbox/init", map[string]any{}, 15*time.Minute)
		if err != nil {
			return h.fail("seed-base-from-image", err)
		}
		if !strings.Contains(body, "event: done") {
			return h.fail("seed-base-from-image", fmt.Errorf("init stream: %.2000s", body))
		}
	}
	if _, err := os.Stat(dir + "/layers/@base/rootfs/etc/astonish-base-image.json"); err != nil {
		return h.fail("seed-base-from-image", fmt.Errorf("seeded @base has no image marker: %v", err))
	}
	h.pass(fmt.Sprintf("seed-base-from-image (%s)", time.Since(start).Round(time.Second)))

	code, data, err := h.request(http.MethodGet, "/api/platform/admin/sandbox/base", nil)
	if err != nil || code != http.StatusOK {
		return h.fail("admin-reports-image-provided", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var summary struct {
		ImageProvided bool   `json:"image_provided"`
		LayerID       string `json:"layer_id"`
	}
	_ = json.Unmarshal(data, &summary)
	if !summary.ImageProvided {
		return h.fail("admin-reports-image-provided", fmt.Errorf("summary: %s", data))
	}
	h.pass("admin-reports-image-provided")

	t0 := time.Now()
	body, err := h.sse(http.MethodPost, "/api/platform/admin/sandbox/base/configure", map[string]any{
		"core": true, "optional_tools": []string{}, "browser": map[string]string{"engine": "default"},
	}, 2*time.Minute)
	if err != nil || !strings.Contains(body, `"image_provided":true`) || strings.Contains(body, "Running step") {
		return h.fail("default-config-saved-without-build", fmt.Errorf("%v: %.2000s", err, body))
	}
	h.pass(fmt.Sprintf("default-config-saved-without-build (%s)", time.Since(t0).Round(time.Second)))

	s, err := h.createSession("base image tools")
	if err != nil {
		return h.fail("session-has-default-tools", err)
	}
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("session-has-default-tools", err)
	}
	out, err := h.termExec(s.ID, "git --version && node --version && rg --version | head -1 && chromium --version && command -v Xkasmvnc && uv --version 2>/dev/null || ~/.local/bin/uv --version; echo TOOLS-$((40+2))", "TOOLS-42", 60*time.Second)
	if err != nil {
		return h.fail("session-has-default-tools", err)
	}
	for _, want := range []string{"git version", "v22.", "ripgrep", "Chromium", "Xkasmvnc", "uv "} {
		if !strings.Contains(out, want) {
			return h.fail("session-has-default-tools", fmt.Errorf("missing %q in %q", want, out))
		}
	}
	h.pass("session-has-default-tools")
	return nil
}

// sse sends a request and reads a text/event-stream body until a done or
// error event, or the timeout.
func (h *harness) sse(method, path string, body any, timeout time.Duration) (string, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(method, h.base+path, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if h.token != "" {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	client := &http.Client{Timeout: timeout, Jar: h.client.Jar, Transport: h.client.Transport}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	if resp.StatusCode != http.StatusOK {
		for sc.Scan() {
			out.WriteString(sc.Text() + "\n")
		}
		return out.String(), fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	last := ""
	for sc.Scan() {
		line := sc.Text()
		out.WriteString(line + "\n")
		if strings.HasPrefix(line, "event: ") {
			last = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
		}
		if strings.HasPrefix(line, "data: ") && (last == "done" || last == "error") {
			break
		}
	}
	return out.String(), nil
}
