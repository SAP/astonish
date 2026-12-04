package browser

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ResolveExecutable returns an installed Chromium or Chrome executable. It never
// downloads a browser. A configured path is authoritative: invalid paths fail
// rather than silently selecting a different browser.
func ResolveExecutable(configured string) (string, error) {
	return resolveExecutable(configured, runtime.GOOS, exec.LookPath, os.UserHomeDir)
}

func resolveExecutable(configured, goos string, lookPath func(string) (string, error), homeDir func() (string, error)) (string, error) {
	validate := func(candidate string) (string, error) {
		path, err := lookPath(candidate)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() || (goos != "windows" && info.Mode().Perm()&0111 == 0) {
			return "", fmt.Errorf("not an executable file")
		}
		return filepath.Abs(path)
	}
	if configured != "" {
		if strings.HasPrefix(configured, "~/") {
			home, err := homeDir()
			if err != nil {
				return "", fmt.Errorf("cannot resolve browser path; set browser.chrome_path to an installed Chromium or Chrome executable: %w", err)
			}
			configured = filepath.Join(home, configured[2:])
		}
		path, err := validate(configured)
		if err != nil {
			return "", fmt.Errorf("configured browser executable is unavailable; install Chromium or Chrome and set browser.chrome_path to its executable, or clear it for installed-browser discovery: %w", err)
		}
		return path, nil
	}
	candidates := []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "chrome"}
	home, _ := homeDir()
	switch goos {
	case "darwin":
		for _, base := range []string{"/Applications", filepath.Join(home, "Applications")} {
			candidates = append(candidates, filepath.Join(base, "Chromium.app/Contents/MacOS/Chromium"), filepath.Join(base, "Google Chrome.app/Contents/MacOS/Google Chrome"))
		}
	case "windows":
		candidates = []string{"chromium.exe", "chrome.exe"}
		for _, base := range []string{os.Getenv("PROGRAMFILES"), os.Getenv("PROGRAMFILES(X86)"), os.Getenv("LOCALAPPDATA")} {
			if base != "" {
				candidates = append(candidates, filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"), filepath.Join(base, "Chromium", "Application", "chrome.exe"))
			}
		}
	}
	for _, candidate := range candidates {
		if path, err := validate(candidate); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("no installed Chromium or Chrome executable found; install Chromium or Chrome and add it to PATH or set browser.chrome_path (Astonish does not download browsers)")
}
