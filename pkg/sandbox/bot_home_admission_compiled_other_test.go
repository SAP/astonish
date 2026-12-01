//go:build !linux

package sandbox

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

func TestCompiledAdmissionUnsupported(t *testing.T) {
	var out bytes.Buffer
	if err := RunBotHomeAdmissionCheck("selected", "owner", &out); !errors.Is(err, ErrBotHomeUnsupported) || out.Len() != 0 {
		t.Fatal("non-Linux existing check did not fail closed", err)
	}
	if err := RunBotHomeAdmission(BotHomeAdmissionWait, os.Stdin, &out); err == nil || out.Len() != 0 {
		t.Fatal("non-Linux admission did not fail closed", err)
	}
}
