package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-rod/rod/lib/input"
)

func init() { register("upload", uploadStage) }

// uploadScript: the Employee only replies (the stage is about files).
var uploadScript = json.RawMessage(`[
  {"op":"reply","text":"Hi! Send me the files and I will look at them."},
  {"op":"wait"}
]`)

func smokeZip(files map[string]string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := zw.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := f.Write([]byte(body)); err != nil {
			return nil, err
		}
	}
	err := zw.Close()
	return buf.Bytes(), err
}

// smokeZipBomb is a small zip with one file of n zero bytes.
func smokeZipBomb(n int64) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("zeros.bin")
	if err != nil {
		return nil, err
	}
	chunk := make([]byte, 1<<20)
	for written := int64(0); written < n; written += int64(len(chunk)) {
		if _, err := f.Write(chunk); err != nil {
			return nil, err
		}
	}
	err = zw.Close()
	return buf.Bytes(), err
}

// upload posts a raw file to the Bot upload endpoint.
func (h *harness) upload(id, name string, data []byte, contentType string) (int, map[string]any, error) {
	if err := h.ensureLogin(); err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest(http.MethodPost, h.base+"/api/studio/bots/"+id+"/files/upload?name="+url.QueryEscape(name), bytes.NewReader(data))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	resp, err := h.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, nil
}

// botFile reads a workspace file of the Bot as text.
func (h *harness) botFile(id, rel string) (string, error) {
	code, data, err := h.request(http.MethodGet, "/api/studio/bots/"+id+"/files/content?path="+url.QueryEscape(rel), nil)
	if err != nil || code != http.StatusOK {
		return "", fmt.Errorf("read %s: HTTP %d %s %v", rel, code, data, err)
	}
	return string(data), nil
}

// uploadStage proves files reach the Bot's computer and stay in its files:
// a plain file and a zip (extracted next to it) through the API, the same
// name twice (kept, renamed), and an attachment from the Bot composer in the
// browser that the Employee message names by path and the Files tab shows.
func uploadStage(h *harness) error {
	b, err := h.createBot("Files "+randToken(), "I will send you some files", uploadScript)
	if err != nil {
		return h.fail("create", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("computer-starts", err)
	}

	// A plain file.
	code, res, err := h.upload(b.ID, "notes.txt", []byte("hello from the user"), "text/plain")
	if err != nil || code != http.StatusOK || res["relPath"] != "uploads/notes.txt" {
		return h.fail("upload-file", fmt.Errorf("HTTP %d %v %v", code, res, err))
	}
	if got, err := h.botFile(b.ID, "uploads/notes.txt"); err != nil || got != "hello from the user" {
		return h.fail("upload-file", fmt.Errorf("content %q %v", got, err))
	}
	h.pass("upload-file-in-workspace")

	// The same name again keeps the first file.
	code, res, err = h.upload(b.ID, "notes.txt", []byte("second"), "text/plain")
	if err != nil || code != http.StatusOK || res["relPath"] != "uploads/notes (2).txt" {
		return h.fail("upload-same-name", fmt.Errorf("HTTP %d %v %v", code, res, err))
	}
	if got, _ := h.botFile(b.ID, "uploads/notes.txt"); got != "hello from the user" {
		return h.fail("upload-same-name", fmt.Errorf("first file changed: %q", got))
	}
	h.pass("upload-same-name-kept")

	// A zip is stored and extracted.
	zipData, err := smokeZip(map[string]string{"report/summary.md": "# Q3\nrevenue up", "data.csv": "a,b\n1,2\n"})
	if err != nil {
		return h.fail("upload-zip", err)
	}
	code, res, err = h.upload(b.ID, "q3.zip", zipData, "application/zip")
	if err != nil || code != http.StatusOK || res["relPath"] != "uploads/q3.zip" || res["extractedRelPath"] != "uploads/q3" || res["extractedFiles"] != float64(2) {
		return h.fail("upload-zip", fmt.Errorf("HTTP %d %v %v", code, res, err))
	}
	if got, err := h.botFile(b.ID, "uploads/q3/report/summary.md"); err != nil || !strings.Contains(got, "revenue up") {
		return h.fail("upload-zip", fmt.Errorf("extracted content %q %v", got, err))
	}
	h.pass("upload-zip-extracted")

	// A zip carrying a skill installs it as a Bot skill: skills/<name>/.
	skillZip, err := smokeZip(map[string]string{
		"kit/my-workflow/SKILL.md":           "---\nname: my-workflow\ndescription: smoke skill\n---\n# My workflow\n",
		"kit/my-workflow/references/rule.md": "rule one",
	})
	if err != nil {
		return h.fail("upload-skill", err)
	}
	code, res, err = h.upload(b.ID, "kit.zip", skillZip, "application/zip")
	installed, _ := res["skills"].([]any)
	if err != nil || code != http.StatusOK || len(installed) != 1 || installed[0] != "skills/my-workflow" {
		return h.fail("upload-skill", fmt.Errorf("HTTP %d %v %v", code, res, err))
	}
	if got, err := h.botFile(b.ID, "skills/my-workflow/references/rule.md"); err != nil || got != "rule one" {
		return h.fail("upload-skill", fmt.Errorf("installed skill file %q %v", got, err))
	}
	h.pass("upload-zip-installs-bot-skill")

	// Downloads return the exact bytes as an attachment; a binary file is
	// refused by the text preview (the UI downloads it instead).
	if code, body, err := h.request(http.MethodGet, "/api/studio/bots/"+b.ID+"/files/download?path="+url.QueryEscape("uploads/q3.zip"), nil); err != nil || code != http.StatusOK || !bytes.Equal(body, zipData) {
		return h.fail("download-file", fmt.Errorf("HTTP %d, %d bytes (want %d) %v", code, len(body), len(zipData), err))
	}
	if code, _, _ := h.request(http.MethodGet, "/api/studio/bots/"+b.ID+"/files/content?path="+url.QueryEscape("uploads/q3.zip"), nil); code != http.StatusUnsupportedMediaType {
		return h.fail("binary-preview-refused", fmt.Errorf("HTTP %d, want 415", code))
	}
	h.pass("download-exact-bytes-binary-preview-refused")

	// A zip bomb (about 1 MB that unpacks to 1.2 GB) is stored packed.
	bomb, err := smokeZipBomb(1200 << 20)
	if err != nil {
		return h.fail("upload-zip-bomb", err)
	}
	code, res, err = h.upload(b.ID, "bomb.zip", bomb, "application/zip")
	reason, _ := res["extractError"].(string)
	if err != nil || code != http.StatusOK || res["relPath"] != "uploads/bomb.zip" || res["extractedTo"] != nil || !strings.Contains(reason, "unpacks to more than") {
		return h.fail("upload-zip-bomb", fmt.Errorf("HTTP %d %v %v", code, res, err))
	}
	if code, _, _ := h.request(http.MethodGet, "/api/studio/bots/"+b.ID+"/files?path="+url.QueryEscape("uploads/bomb"), nil); code == http.StatusOK {
		if listing, _ := h.botFile(b.ID, "uploads/bomb/zeros.bin"); listing != "" {
			return h.fail("upload-zip-bomb", fmt.Errorf("the bomb was extracted"))
		}
	}
	h.pass("upload-zip-bomb-kept-packed")

	// Survives a pause and resume of the Bot's computer.
	if code, data, err := h.request(http.MethodPost, "/api/studio/bots/"+b.ID+"/pause", nil); err != nil || code != http.StatusOK {
		return h.fail("upload-retained", fmt.Errorf("pause HTTP %d %s %v", code, data, err))
	}
	if code, data, err := h.request(http.MethodPost, "/api/studio/bots/"+b.ID+"/resume", nil); err != nil || code != http.StatusOK {
		return h.fail("upload-retained", fmt.Errorf("resume HTTP %d %s %v", code, data, err))
	}
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("upload-retained", err)
	}
	if got, err := h.botFile(b.ID, "uploads/q3/data.csv"); err != nil || !strings.Contains(got, "1,2") {
		return h.fail("upload-retained", fmt.Errorf("after resume %q %v", got, err))
	}
	h.pass("upload-retained-after-pause")

	// The composer in the browser: attach a zip, send, and the message
	// carries the path; the Files tab lists the uploads folder.
	page, closeFn, err := h.uiBrowser("#/bots/personal/" + url.PathEscape(b.ID))
	if err != nil {
		return h.fail("browser", fmt.Errorf("browser stages need Chrome: %w", err))
	}
	defer closeFn()
	if _, err := waitJS(page, 90*time.Second, `(()=>document.body.innerText.includes('Send me the files')&&document.querySelector('[data-testid="bot-file-input"]')?'ok':'')()`); err != nil {
		return h.fail("composer-attach", fmt.Errorf("%w; page=%q", err, bodyText(page, 800)))
	}
	dir, err := os.MkdirTemp("", "bot-upload-smoke-")
	if err != nil {
		return h.fail("composer-attach", err)
	}
	defer os.RemoveAll(dir)
	local := filepath.Join(dir, "browser-pack.zip")
	browserZip, _ := smokeZip(map[string]string{"inside.txt": "from the browser"})
	if err := os.WriteFile(local, browserZip, 0o600); err != nil {
		return h.fail("composer-attach", err)
	}
	el, err := page.Element(`[data-testid="bot-file-input"]`)
	if err != nil {
		return h.fail("composer-attach", err)
	}
	if err := el.SetFiles([]string{local}); err != nil {
		return h.fail("composer-attach", err)
	}
	if _, err := waitJS(page, 10*time.Second, `(()=>{const l=document.querySelector('[aria-label="Attached files"]');return l&&l.innerText.includes('browser-pack.zip')?'ok':''})()`); err != nil {
		return h.fail("composer-attach", err)
	}
	h.pass("composer-attach-chip")
	box, err := page.Element(`textarea[aria-label^="Message "]`)
	if err != nil {
		return h.fail("composer-send", err)
	}
	if err := box.Input("please unpack this"); err != nil {
		return h.fail("composer-send", err)
	}
	if err := page.Keyboard.Press(input.Enter); err != nil {
		return h.fail("composer-send", err)
	}
	sent := `(()=>{const t=document.body.innerText;return t.includes('please unpack this')&&/uploads\/browser-pack\.zip \(zip extracted to [^)]*uploads\/browser-pack, 1 files\)/.test(t)&&!document.querySelector('[aria-label="Attached files"]')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, sent); err != nil {
		return h.fail("composer-send", fmt.Errorf("%w; page=%q", err, bodyText(page, 1500)))
	}
	if got, err := h.botFile(b.ID, "uploads/browser-pack/inside.txt"); err != nil || got != "from the browser" {
		return h.fail("composer-send", fmt.Errorf("in the Bot's computer %q %v", got, err))
	}
	h.pass("composer-send-message-names-path")
	files := `(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Bot panel"] [role="tab"]')].find(x=>x.textContent.trim().startsWith('Files'));if(!t)return '';t.click();const p=document.querySelector('[role="tabpanel"][aria-label="Files"]');return p&&/uploads/.test(p.innerText)?'ok':''})()`
	if _, err := waitJS(page, 30*time.Second, files); err != nil {
		return h.fail("files-tab-uploads", fmt.Errorf("%w; page=%q", err, bodyText(page, 1500)))
	}
	h.pass("files-tab-uploads")

	// Clicking a zip in the Files tab downloads it (no binary text dump).
	wait := page.Browser().WaitDownload(dir)
	openDir := `(()=>{const p=document.querySelector('[role="tabpanel"][aria-label="Files"]');const b=p&&[...p.querySelectorAll('button')].find(x=>x.textContent.trim().startsWith('uploads'));if(!b)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 20*time.Second, openDir); err != nil {
		return h.fail("files-tab-binary-downloads", err)
	}
	clickZip := `(()=>{const p=document.querySelector('[role="tabpanel"][aria-label="Files"]');const b=p&&[...p.querySelectorAll('button')].find(x=>x.textContent.trim().startsWith('q3.zip'));if(!b)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 20*time.Second, clickZip); err != nil {
		return h.fail("files-tab-binary-downloads", fmt.Errorf("%w; page=%q", err, bodyText(page, 1500)))
	}
	info := wait()
	got, err := os.ReadFile(filepath.Join(dir, info.GUID))
	if err != nil || !bytes.Equal(got, zipData) {
		return h.fail("files-tab-binary-downloads", fmt.Errorf("downloaded %d bytes (want %d) %v", len(got), len(zipData), err))
	}
	if txt, _ := waitJS(page, 2*time.Second, `(()=>document.body.innerText.includes('PK')?'dump':'')()`); txt != "" {
		return h.fail("files-tab-binary-downloads", fmt.Errorf("the zip bytes were shown as text"))
	}
	h.pass("files-tab-binary-downloads")
	return nil
}
