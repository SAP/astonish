package astonish

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/SAP/astonish/pkg/tui/backend"

	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/tui"
)

// codeFlags holds the parsed CLI flag values for `astonish code`.
type codeFlags struct {
	ThemeID       tui.CodeThemeID
	Provider      string
	Model         string
	Dir           string
	AutoApprove   bool
	Debug         bool
	Resume        string
	Workspace     backend.WorkspaceMode
	WorkspaceBase string
	WorkspaceCopy backend.WorkspaceCopyMode
}

// parseCodeFlags parses the argv slice into a codeFlags struct. The -m/--model
// flag accepts either a bare model name or a "provider:model" pin; the latter
// is split into Provider/Model.
func parseCodeFlags(args []string) (codeFlags, error) {
	codeCmd := flag.NewFlagSet("code", flag.ContinueOnError)
	workspace := codeCmd.String("workspace", "current", "current, independent or ask (checkout isolation, not a sandbox)")
	workspaceBase := codeCmd.String("workspace-base", "", "local Git ref for independent workspace")
	workspaceCopy := codeCmd.String("workspace-copy", "", "committed or current-work")

	themeID := codeCmd.String("theme", "", "Code palette for this launch: blue-gray, dark-orange (overrides saved /themes preference)")
	modelPin := codeCmd.String("model", "", "Model to use, as a bare model name or provider:model pin")
	dir := codeCmd.String("dir", "", "Working directory tools operate against (default: current directory)")
	autoApprove := codeCmd.Bool("auto-approve", false, "Auto-approve all tool executions")
	yolo := codeCmd.Bool("yolo", false, "Alias for --auto-approve")
	debugMode := codeCmd.Bool("debug", false, "Enable debug output")
	resumeSession := codeCmd.String("resume", "", "Resume an existing session by ID")

	codeCmd.StringVar(modelPin, "m", "", "Model or provider:model (short)")
	codeCmd.StringVar(dir, "C", "", "Working directory (short)")
	codeCmd.StringVar(resumeSession, "r", "", "Resume session (short)")

	if err := codeCmd.Parse(args); err != nil {
		return codeFlags{}, err
	}

	if _, err := tui.ResolveCodeTheme(tui.CodeThemeID(*themeID)); err != nil {
		return codeFlags{}, err
	}
	f := codeFlags{
		ThemeID:     tui.CodeThemeID(*themeID),
		Dir:         *dir,
		AutoApprove: *autoApprove || *yolo,
		Debug:       *debugMode,
		Resume:      *resumeSession,
		Workspace:   backend.WorkspaceMode(*workspace), WorkspaceBase: *workspaceBase, WorkspaceCopy: backend.WorkspaceCopyMode(*workspaceCopy),
	}

	// A -m value may be either "provider:model" or a bare model name.
	if *modelPin != "" {
		if provider, model, err := parseModelPin(*modelPin); err == nil {
			f.Provider = provider
			f.Model = model
		} else {
			f.Model = *modelPin
		}
	}

	if err := launcher.ValidateCodeWorkspaceOptions(f.Workspace, f.WorkspaceBase, f.WorkspaceCopy); err != nil {
		return codeFlags{}, err
	}
	return f, nil
}

// handleCodeCommand implements `astonish code`: a fully local, in-process
// coding tool. Unlike `astonish chat`, it never contacts a platform — the
// single binary runs the agent loop in-process and calls the compiled-in tools
// directly against the host filesystem in the working directory. The sandbox
// is forced off so tools execute with the user's own permissions.
func handleCodeCommand(args []string) error {
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		printCodeUsage()
		return nil
	}

	flags, err := parseCodeFlags(args)
	if err != nil {
		return err
	}

	cfg := &launcher.CodeConfig{
		ThemeID:     flags.ThemeID,
		Provider:    flags.Provider,
		Model:       flags.Model,
		WorkingDir:  flags.Dir,
		AutoApprove: flags.AutoApprove,
		DebugMode:   flags.Debug,
		SessionID:   flags.Resume,
		Workspace:   flags.Workspace, WorkspaceBase: flags.WorkspaceBase, WorkspaceCopy: flags.WorkspaceCopy,
	}
	err = launcher.RunCodeTUI(context.Background(), cfg)
	var handoff *backend.WorkspaceHandoffError
	if errors.As(err, &handoff) {
		return launcher.RunCodeWorkspaceHandoff(context.Background(), cfg, handoff.Request)
	}
	return err
}

func printCodeUsage() {
	fmt.Println("usage: astonish code [options]")
	fmt.Println("")
	fmt.Println("Run Astonish as a local coding tool. The binary runs the agent loop")
	fmt.Println("in-process and executes its built-in tools directly on your machine,")
	fmt.Println("in the working directory. No platform, daemon, or login required.")
	fmt.Println("")
	fmt.Println("Tools run unsandboxed with your own permissions. By default only")
	fmt.Println("the project directory is accessible, and tools that write or run")
	fmt.Println("commands ask for your authorization before executing — you can allow")
	fmt.Println("a single action, everything for the current step, or (for folders)")
	fmt.Println("grant access for the whole session. Use --auto-approve to skip all")
	fmt.Println("prompts and folder scoping.")
	fmt.Println("")
	fmt.Println("When logged in to a platform (astonish login <url>), press Ctrl+\\")
	fmt.Println("inside the TUI to switch to the platform chat panel. Code uses the")
	fmt.Println("blue-gray by default; /themes selects and remembers a palette. The")
	fmt.Println("header identifies which backend you're in.")
	fmt.Println("")
	fmt.Println("Inside the app, /rollback reverts both the conversation and any file")
	fmt.Println("changes back to an earlier message.")
	fmt.Println("")
	fmt.Println("options:")
	fmt.Println("  -m, --model         Model to use (bare name or provider:model pin)")
	fmt.Println("  -C, --dir           Working directory (default: current directory)")
	fmt.Println("  -r, --resume        Resume an existing session by ID")
	fmt.Println("  --auto-approve      Auto-approve all tool executions")
	fmt.Println("  --yolo              Alias for --auto-approve")
	fmt.Println("  --theme             blue-gray or dark-orange; overrides saved /themes choice")
	fmt.Println("  --workspace         current (default), independent or ask")
	fmt.Println("  --workspace-base    Local Git ref for independent checkout (default: HEAD)")
	fmt.Println("  --workspace-copy    committed (default) or current-work; independent/ask only")
	fmt.Println("  --debug             Enable debug output")
	fmt.Println("  -h, --help          Show this help message")
	fmt.Println("")
	fmt.Println("examples:")
	fmt.Println("  astonish code")
	fmt.Println("  astonish code --theme blue-gray")
	fmt.Println("  astonish code -m openai:gpt-4o")
	fmt.Println("  astonish code -C ./my-project --auto-approve")
	fmt.Println("  astonish code --resume <session-id>")
}
