package main

import (
	"fmt"
	"net/http"
	"strings"
)

// The ui-projects stage proves the served Studio bundle ships the Code
// Projects UI: the Publish to GitHub entry point, the publish pipeline, the
// #/code/p/:projectId route, the Environment versions card, the
// Get started setup steps, the header Save as environment and the Import repository page.
// Like the ui stage it follows index.html's
// entry scripts and every JS chunk they import until all markers are found.
func init() { register("ui-projects", uiProjectsStage) }

var uiProjectsMarkers = []string{
	"Publish to GitHub",
	"Prove in a fresh container",
	"code/p/",
	"Environment versions",
	"Get started",
	"Set up the environment",
	"Save as environment",
	"header-save-env",
	"Not needed for this repo",
	"Paused after ",
}

func uiProjectsStage(h *harness) error {
	code, body, err := h.request(http.MethodGet, "/", nil)
	if err != nil {
		return h.fail("projects-index", err)
	}
	if code != http.StatusOK || !strings.Contains(strings.ToLower(string(body)), "<!doctype html") {
		return h.fail("projects-index", fmt.Errorf("GET / returned HTTP %d (want 200 HTML)", code))
	}

	queue := []string{}
	seen := map[string]bool{}
	for _, m := range uiScriptSrc.FindAllStringSubmatch(string(body), -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			queue = append(queue, m[1])
		}
	}
	if len(queue) == 0 {
		return h.fail("projects-assets", fmt.Errorf("index.html references no /assets/*.js"))
	}

	found := map[string]string{}
	missing := func() []string {
		var out []string
		for _, m := range uiProjectsMarkers {
			if found[m] == "" {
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
			return h.fail("projects-assets", fmt.Errorf("GET %s: %w", path, err))
		}
		if status != http.StatusOK {
			return h.fail("projects-assets", fmt.Errorf("GET %s: HTTP %d", path, status))
		}
		text := string(js)
		for _, m := range uiProjectsMarkers {
			if found[m] == "" && strings.Contains(text, m) {
				found[m] = path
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
		return h.fail("projects-bundle", fmt.Errorf("markers %q not found in %d fetched JS assets", miss, fetched))
	}
	parts := make([]string, 0, len(uiProjectsMarkers))
	for _, m := range uiProjectsMarkers {
		parts = append(parts, fmt.Sprintf("%q in %s", m, found[m]))
	}
	h.pass(fmt.Sprintf("projects bundle (%s; %d assets scanned)", strings.Join(parts, ", "), fetched))
	return nil
}
