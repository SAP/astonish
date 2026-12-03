//go:build !linux

package sandbox

import (
	"errors"
	"io"
	"os"
)

// RunBotHomeAdmissionCheck is unavailable outside the Linux sandbox runtime.
func RunBotHomeAdmissionCheck(selected, owner string, output io.Writer) error {
	return ErrBotHomeUnsupported
}

func RunBotHomeAdmission(mode BotHomeAdmissionMode, input *os.File, output io.Writer) error {
	return errors.New("compiled Bot Home admission requires Linux")
}
