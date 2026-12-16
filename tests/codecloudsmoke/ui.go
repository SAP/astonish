package main

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// The ui stage proves the served Studio bundle ships the Code home and the
// Code Cloud chat app wiring. It follows the entry scripts referenced by
// index.html and every JS chunk they import (static and lazy) until both
// markers are found.
func init() { register("ui", uiStage) }

const uiMaxAssets = 400

var (
	uiScriptSrc = regexp.MustCompile(`(?:src|href)="(/assets/[A-Za-z0-9_.\-]+\.js)"`)
	// Chunk references inside built JS: "./x.js", "/assets/x.js" or the
	// preload helper's "assets/x.js".
	uiChunkRef = regexp.MustCompile(`["'](?:\./|/assets/|assets/)([A-Za-z0-9_.\-]+\.js)["']`)
)

func uiStage(h *harness) error {
	code, body, err := h.request(http.MethodGet, "/", nil)
	if err != nil {
		return h.fail("index", err)
	}
	if code != http.StatusOK || !strings.Contains(strings.ToLower(string(body)), "<!doctype html") {
		return h.fail("index", fmt.Errorf("GET / returned HTTP %d (want 200 HTML)", code))
	}
	h.pass("index")

	queue := []string{}
	seen := map[string]bool{}
	for _, m := range uiScriptSrc.FindAllStringSubmatch(string(body), -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			queue = append(queue, m[1])
		}
	}
	if len(queue) == 0 {
		return h.fail("assets", fmt.Errorf("index.html references no /assets/*.js"))
	}

	markers := map[string]string{
		"What should we build?": "",
		"astonish_cloud":        "",
	}
	missing := func() []string {
		var out []string
		for m, where := range markers {
			if where == "" {
				out = append(out, m)
			}
		}
		return out
	}

	fetched := 0
	for len(queue) > 0 && fetched < uiMaxAssets && len(missing()) > 0 {
		path := queue[0]
		queue = queue[1:]
		fetched++
		status, js, err := h.request(http.MethodGet, path, nil)
		if err != nil {
			return h.fail("assets", fmt.Errorf("GET %s: %w", path, err))
		}
		if status != http.StatusOK {
			return h.fail("assets", fmt.Errorf("GET %s: HTTP %d", path, status))
		}
		text := string(js)
		for m, where := range markers {
			if where == "" && strings.Contains(text, m) {
				markers[m] = path
			}
		}
		for _, ref := range uiChunkRef.FindAllStringSubmatch(text, -1) {
			p := "/assets/" + ref[1]
			if !seen[p] {
				seen[p] = true
				queue = append(queue, p)
			}
		}
	}
	if miss := missing(); len(miss) > 0 {
		return h.fail("bundle", fmt.Errorf("markers %q not found in %d fetched JS assets", miss, fetched))
	}
	h.pass(fmt.Sprintf("bundle (Code home in %s, %s in %s; %d assets scanned)",
		markers["What should we build?"], "astonish_cloud", markers["astonish_cloud"], fetched))
	return nil
}
