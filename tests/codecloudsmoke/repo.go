package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
)

// fakeGitHubPulls counts the pull requests the fake GitHub has for a repo.
func fakeGitHubPulls(cloneURL string) (int, error) {
	token, err := fakeGitHubToken()
	if err != nil {
		return 0, err
	}
	owner, name := "codecloud-tester", strings.TrimSuffix(cloneURL[strings.LastIndex(cloneURL, "/")+1:], ".git")
	req, _ := http.NewRequest(http.MethodGet, fakeGitHubURL()+"/repos/"+owner+"/"+name+"/pulls?state=all", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var pulls []map[string]any
	if err := json.Unmarshal(data, &pulls); err != nil {
		return 0, fmt.Errorf("pulls: HTTP %d %s", resp.StatusCode, data)
	}
	return len(pulls), nil
}

// repoUntouched checks the remote got no branch, commit or pull request.
func (h *harness) repoUntouched(cloneURL, refsBefore, mainBefore string) error {
	after, err := exec.Command("git", "ls-remote", cloneURL).Output()
	if err != nil {
		return err
	}
	if strings.Contains(string(after), "refs/heads/astonish/") {
		return fmt.Errorf("setup branch pushed: %s", after)
	}
	if refsBefore != "" && string(after) != refsBefore {
		return fmt.Errorf("remote refs changed:\n%s\nwas:\n%s", after, refsBefore)
	}
	if mainBefore != "" && !strings.Contains(string(after), mainBefore) {
		return fmt.Errorf("main moved: %s (was %s)", after, mainBefore)
	}
	n, err := fakeGitHubPulls(cloneURL)
	if err != nil {
		return err
	}
	if n != 0 {
		return fmt.Errorf("%d pull request(s) opened", n)
	}
	return nil
}

// serveMakefile is a workspace Makefile whose `serve` target serves the
// workspace page on previewPort (python3, else BusyBox httpd).
func serveMakefile() string {
	port := fmt.Sprint(previewPort)
	return "serve: ## Serve the page\n" +
		"\tif command -v python3 >/dev/null 2>&1; then exec python3 -m http.server " + port + " --bind 0.0.0.0; else exec busybox httpd -f -p 0.0.0.0:" + port + " -h .; fi\n"
}

// writeMakefileCmd writes the serve Makefile into the workspace and makes
// sure make is installed (the sandbox @base may not ship it).
func writeMakefileCmd() string {
	return "cd /root/workspace && " + printfFileCmd(serveMakefile(), "Makefile") + " && " +
		"(command -v make >/dev/null || (apt-get update -qq && apt-get install -y -qq make) >/tmp/cc-make.log 2>&1) && command -v make >/dev/null"
}

// printfFileCmd writes content to path through the terminal. Tabs and
// newlines are sent as \t / \n escapes: a literal tab typed into the PTY
// would trigger shell completion instead of reaching the file.
func printfFileCmd(content, path string) string {
	esc := strings.NewReplacer("\\", "\\\\", "\t", "\\t", "\n", "\\n").Replace(content)
	return "printf '%b' " + shellSingle(esc) + " > " + path
}

// runServeTarget starts the Makefile's serve target through the API.
func (h *harness) runServeTarget(sid string) error {
	code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+sid+"/make/targets/serve/run", nil)
	if err != nil || code != http.StatusAccepted {
		return fmt.Errorf("run serve: HTTP %d %s %v", code, data, err)
	}
	return nil
}

// serveLog is the serve target's log (for failure messages).
func (h *harness) serveLog(sid string) string {
	_, data, _ := h.request(http.MethodGet, "/api/code/sessions/"+sid+"/services/mk-serve/logs", nil)
	_, list, _ := h.request(http.MethodGet, "/api/code/sessions/"+sid+"/services", nil)
	return fmt.Sprintf("serve log: %.800s services: %.600s", data, list)
}
