package astonish

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/desktop/engine"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/version"
)

// stringSliceFlag is a repeatable string flag.
type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

type desktopEngineFlags struct {
	DevOrigins []string
	ConfigBase string
}

func parseDesktopEngineFlags(args []string) (desktopEngineFlags, error) {
	fs := flag.NewFlagSet("desktop-engine", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var origins stringSliceFlag
	fs.Var(&origins, "dev-origin", "additional allowed Origin (debug builds only)")
	base := fs.String("config-base", "", "override the config base directory (tests)")
	if err := fs.Parse(args); err != nil {
		return desktopEngineFlags{}, err
	}
	if fs.NArg() > 0 {
		return desktopEngineFlags{}, fmt.Errorf("desktop-engine: unexpected arguments: %v", fs.Args())
	}
	return desktopEngineFlags{DevOrigins: origins, ConfigBase: *base}, nil
}

// handleDesktopEngineCommand runs the local engine supervised by the Astonish
// desktop app. It is ungated (like `code`) and local-first: it contacts an
// Astonish platform only after the user signs in from the app, and keeps that
// sign-in in the macOS Keychain (an encrypted file under --config-base, so
// tests never touch the Keychain). Stdout carries exactly one protocol line,
// so all logging goes to <configDir>/logs/desktop-engine.log.
func handleDesktopEngineCommand(args []string) error {
	flags, err := parseDesktopEngineFlags(args)
	if err != nil {
		return err
	}
	if flags.ConfigBase != "" {
		// The base-less config helpers (MCP config, skills, credential and
		// session paths) must resolve the same folder as the session children.
		if err := os.Setenv("XDG_CONFIG_HOME", flags.ConfigBase); err != nil {
			return err
		}
	}
	configDir, err := config.ConfigDirFromBase(flags.ConfigBase)
	if err != nil {
		return err
	}
	logDir := filepath.Join(configDir, "logs")
	if err := os.MkdirAll(logDir, 0o700); err == nil {
		if f, err := os.OpenFile(filepath.Join(logDir, "desktop-engine.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			defer f.Close()
			log.SetOutput(f)
		} else {
			log.SetOutput(os.Stderr)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	settings := launcher.NewDesktopSettings(flags.ConfigBase, engine.LoginEnvFunc)
	var secrets engine.PlatformSecrets = engine.KeychainSecrets{Service: engine.PlatformKeychainService}
	if flags.ConfigBase != "" {
		secrets = &engine.FileSecrets{Path: filepath.Join(configDir, "desktop", "platform-secrets.enc")}
	}
	return engine.Run(ctx, engine.Options{
		Stdin:      os.Stdin,
		Stdout:     os.Stdout,
		DevOrigins: flags.DevOrigins,
		ConfigBase: flags.ConfigBase,
		Version:    version.GetVersion(),
		Sessions:   launcher.NewDesktopSessionStore(),
		Settings:   settings,
		Extensions: settings,

		PlatformSecrets: secrets,
	})
}
