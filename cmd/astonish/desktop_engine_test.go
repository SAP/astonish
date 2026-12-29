package astonish

import (
	"reflect"
	"testing"
)

func TestParseDesktopEngineFlags(t *testing.T) {
	f, err := parseDesktopEngineFlags([]string{"--dev-origin=http://localhost:1420", "--dev-origin", "http://localhost:5173", "--config-base", "/tmp/x"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.DevOrigins, []string{"http://localhost:1420", "http://localhost:5173"}) {
		t.Fatalf("dev origins = %v", f.DevOrigins)
	}
	if f.ConfigBase != "/tmp/x" {
		t.Fatalf("config base = %q", f.ConfigBase)
	}
}

func TestParseDesktopEngineFlagsDefaultsAndErrors(t *testing.T) {
	f, err := parseDesktopEngineFlags(nil)
	if err != nil || len(f.DevOrigins) != 0 || f.ConfigBase != "" {
		t.Fatalf("defaults = %+v, %v", f, err)
	}
	if _, err := parseDesktopEngineFlags([]string{"--unknown"}); err == nil {
		t.Fatal("expected error for unknown flag")
	}
	if _, err := parseDesktopEngineFlags([]string{"extra"}); err == nil {
		t.Fatal("expected error for positional argument")
	}
}
