package astonish

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/config"
	"github.com/charmbracelet/huh"
)

// handleBrowserSetup configures an installed Chromium/Chrome executable or a
// remote CDP browser. Browser installation is a prerequisite, not a runtime step.
func handleBrowserSetup() error {
	cfg, err := config.LoadAppConfig()
	if err != nil {
		cfg = &config.AppConfig{
			Providers: make(map[string]config.ProviderConfig),
		}
	}

	// Build description with current status
	currentEngine := detectCurrentEngine(cfg)
	desc := browserStatusDescription(currentEngine, cfg)

	// Step 1: Select browser engine
	var engine string
	engineOptions := []huh.Option[string]{
		huh.NewOption("Default (installed Chromium/Chrome)", "default"),
		huh.NewOption("Custom Chrome/Chromium path", "custom"),
		huh.NewOption("Connect to your browser (Chrome on your machine)", "remote"),
	}

	clearScreen()
	err = huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Select browser engine").
				Description(desc).
				Options(engineOptions...).
				Value(&engine),
		),
	).Run()
	if err != nil {
		return err
	}

	switch engine {
	case "default":
		return configureBrowserDefault(cfg)
	case "custom":
		return configureBrowserCustom(cfg)
	case "remote":
		return configureBrowserRemote(cfg)
	default:
		return fmt.Errorf("unknown engine: %s", engine)
	}
}

// browserStatusDescription returns the current browser config as a description string.
func browserStatusDescription(engine string, cfg *config.AppConfig) string {
	switch engine {
	case "default":
		return "Currently using: Installed Chromium/Chrome (headed by default)"
	case "remote":
		return fmt.Sprintf("Currently using: Remote browser at %s", cfg.Browser.RemoteCDPURL)
	case "custom":
		return fmt.Sprintf("Currently using: Custom Chrome at %s", cfg.Browser.ChromePath)
	default:
		return "Choose which browser to use for web automation"
	}
}

// detectCurrentEngine determines which browser engine is currently configured.
func detectCurrentEngine(cfg *config.AppConfig) string {
	if cfg.Browser.RemoteCDPURL != "" {
		return "remote"
	}
	if cfg.Browser.ChromePath == "" {
		return "default"
	}
	return "custom"
}

// configureBrowserDefault validates installed Chromium/Chrome before saving.
func configureBrowserDefault(cfg *config.AppConfig) error {
	bin, err := browser.ResolveExecutable("")
	if err != nil {
		return err
	}
	if _, err := exec.Command(bin, "--version").CombinedOutput(); err != nil {
		return fmt.Errorf("installed browser failed to run; check Chromium or Chrome dependencies: %w", err)
	}
	cfg.Browser.ChromePath = ""
	cfg.Browser.RemoteCDPURL = ""
	if err := config.SaveAppConfig(cfg); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	printBrowserSuccess("Browser set to installed Chromium/Chrome (headed by default). No browser downloads are performed.")
	return nil
}

// configureBrowserCustom lets the user specify a custom Chrome/Chromium binary path.
func configureBrowserCustom(cfg *config.AppConfig) error {
	var chromePath string
	currentPath := cfg.Browser.ChromePath

	clearScreen()
	err := huh.NewForm(
		huh.NewGroup(
			huh.NewInput().
				Title("Chrome/Chromium binary path").
				Description("Enter the full path to the Chrome or Chromium binary").
				Placeholder("/usr/bin/google-chrome").
				Value(&chromePath),
		),
	).Run()
	if err != nil {
		return err
	}

	if chromePath == "" {
		if currentPath != "" {
			fmt.Println("  No path entered. Keeping current configuration.")
			return nil
		}
		fmt.Println("  No path entered. Using default Chromium.")
		return configureBrowserDefault(cfg)
	}

	// Expand ~ if present
	if strings.HasPrefix(chromePath, "~/") {
		home, _ := os.UserHomeDir()
		if home != "" {
			chromePath = filepath.Join(home, chromePath[2:])
		}
	}

	// Verify the configured executable without falling back to another browser.
	chromePath, err = browser.ResolveExecutable(chromePath)
	if err != nil {
		return err
	}

	verOut, err := exec.Command(chromePath, "--version").CombinedOutput()
	if err != nil {
		printBrowserError(fmt.Sprintf("Binary failed to run: %v", err))
		return fmt.Errorf("chrome binary failed: %w", err)
	}
	version := strings.TrimSpace(string(verOut))
	fmt.Printf("  Verified: %s\n", version)
	fmt.Println()

	cfg.Browser.ChromePath = chromePath
	cfg.Browser.RemoteCDPURL = ""

	if err := config.SaveAppConfig(cfg); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	printBrowserSuccess(fmt.Sprintf("Browser configured with custom path!\n  Binary: %s\n  Version: %s", chromePath, version))
	return nil
}

// configureBrowserRemote connects Astonish to a Chrome instance running on the
// user's machine (or anywhere on the network). The user launches Chrome with
// --remote-debugging-port and Astonish auto-discovers the CDP WebSocket URL.
func configureBrowserRemote(cfg *config.AppConfig) error {
	// Ask for host
	var host string
	clearScreen()
	err := huh.NewForm(
		huh.NewGroup(
			huh.NewInput().
				Title("Your machine's IP address or hostname").
				Description("Launch Chrome with --remote-debugging-port=9222, then enter its IP here.\nThe host must be reachable from this server.").
				Placeholder("192.168.1.100").
				Value(&host),
		),
	).Run()
	if err != nil {
		return err
	}
	if host == "" {
		printBrowserError("IP address or hostname is required")
		return fmt.Errorf("no host provided")
	}
	host = strings.TrimSpace(host)

	// Ask for port
	var portStr string
	clearScreen()
	err = huh.NewForm(
		huh.NewGroup(
			huh.NewInput().
				Title("Remote debugging port").
				Description("The port Chrome is listening on (default: 9222)").
				Placeholder("9222").
				Value(&portStr),
		),
	).Run()
	if err != nil {
		return err
	}
	if portStr == "" {
		portStr = "9222"
	}
	portStr = strings.TrimSpace(portStr)

	endpoint := fmt.Sprintf("%s:%s", host, portStr)
	clearScreen()
	runSpinner(fmt.Sprintf("Connecting to %s...", endpoint))

	// Probe the endpoint and auto-discover the WebSocket URL
	wsURL, browserVersion, err := discoverCDPEndpoint(endpoint)
	if err != nil {
		fmt.Println()
		printBrowserError(fmt.Sprintf(
			"Could not connect to Chrome at %s\n\n"+
				"  Make sure:\n"+
				"  1. Chrome is running with --remote-debugging-port=%s\n"+
				"  2. The port is reachable from this server (check firewall)\n"+
				"  3. If on different networks, use an SSH tunnel:\n"+
				"     ssh -L %s:localhost:%s your-server\n\n"+
				"  Error: %v",
			endpoint, portStr, portStr, portStr, err))
		return fmt.Errorf("connection failed: %w", err)
	}

	printBrowserCheck(true, "Connected", browserVersion)

	// Save config
	cfg.Browser.RemoteCDPURL = wsURL
	// Clear local browser fields since we're using a remote browser
	cfg.Browser.ChromePath = ""

	if err := config.SaveAppConfig(cfg); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	printBrowserSuccess(fmt.Sprintf(
		"Browser configured to connect to your Chrome!\n"+
			"  Remote: %s\n"+
			"  Browser: %s\n\n"+
			"  Remember to launch Chrome with --remote-debugging-port=%s\n"+
			"  before starting Astonish.",
		endpoint, browserVersion, portStr))
	return nil
}

// discoverCDPEndpoint probes a Chrome remote debugging endpoint and returns
// the WebSocket URL and browser version. It queries /json/version which Chrome
// exposes on the debugging port.
func discoverCDPEndpoint(endpoint string) (wsURL string, version string, err error) {
	client := &http.Client{Timeout: 5 * time.Second}

	url := fmt.Sprintf("http://%s/json/version", endpoint)
	resp, err := client.Get(url)
	if err != nil {
		return "", "", fmt.Errorf("HTTP request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("unexpected status %d from %s", resp.StatusCode, url)
	}

	var result struct {
		Browser              string `json:"Browser"`
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}

	decoder := json.NewDecoder(resp.Body)
	if err := decoder.Decode(&result); err != nil {
		return "", "", fmt.Errorf("failed to parse response: %w", err)
	}

	if result.WebSocketDebuggerURL == "" {
		return "", "", fmt.Errorf("no webSocketDebuggerUrl in response from %s", url)
	}

	// The WebSocket URL from Chrome points to localhost. We need to rewrite
	// the host to the user-provided endpoint so Astonish can reach it.
	wsURL = result.WebSocketDebuggerURL
	wsURL = strings.Replace(wsURL, "localhost:", endpoint+":", 1)
	wsURL = strings.Replace(wsURL, "127.0.0.1:", endpoint+":", 1)
	// Handle case where port is already in the endpoint
	if !strings.Contains(wsURL, endpoint) {
		// Replace just the host portion, keeping the path
		parts := strings.SplitN(wsURL, "/devtools/", 2)
		if len(parts) == 2 {
			wsURL = fmt.Sprintf("ws://%s/devtools/%s", endpoint, parts[1])
		}
	}

	return wsURL, result.Browser, nil
}

// printBrowserCheck prints a dependency check result line.
func printBrowserCheck(ok bool, name, detail string) {
	checkStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true) // green
	failStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Bold(true) // red

	if ok {
		msg := fmt.Sprintf("  %s %s", checkStyle.Render("[ok]"), name)
		if detail != "" {
			msg += fmt.Sprintf(" (%s)", detail)
		}
		fmt.Println(msg)
	} else {
		fmt.Printf("  %s %s\n", failStyle.Render("[missing]"), name)
	}
}

// printBrowserSuccess prints a styled success message for browser configuration.
func printBrowserSuccess(msg string) {
	style := lipgloss.NewStyle().
		Foreground(lipgloss.Color("42")).
		Bold(true).
		Padding(1, 2).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("42"))

	fmt.Println(style.Render(msg))
}

// printBrowserError prints a styled error message for browser configuration.
func printBrowserError(msg string) {
	style := lipgloss.NewStyle().
		Foreground(lipgloss.Color("196")).
		Bold(true).
		Padding(0, 2)

	fmt.Println(style.Render("Error: " + msg))
}
