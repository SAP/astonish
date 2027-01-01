//go:build pty

package astonish

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

// TestBotCLIProcess is the subprocess entry point of the PTY acceptance tests:
// they re-exec the test binary with -test.run=^TestBotCLIProcess$ -- <args>.
func TestBotCLIProcess(t *testing.T) {
	if os.Getenv("ASTONISH_BOT_CLI_CHILD") != "1" {
		return
	}
	for i, a := range os.Args {
		if a == "--" {
			os.Args = append([]string{"astonish"}, os.Args[i+1:]...)
			break
		}
	}
	if err := Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// botPTYTerminal answers the terminal startup queries a PTY leaves
// unanswered (colors, cursor position, DA1), in wire order, keeping partial
// escape sequences across reads.
type botPTYTerminal struct {
	pending string
}

func (term *botPTYTerminal) respond(w io.Writer, output []byte) error {
	queries := []struct{ request, response string }{
		{"\x1b]10;?\x1b\\", "\x1b]10;rgb:ffff/ffff/ffff\x1b\\"},
		{"\x1b]11;?\x1b\\", "\x1b]11;rgb:0000/0000/0000\x1b\\"},
		{"\x1b]10;?\a", "\x1b]10;rgb:ffff/ffff/ffff\a"},
		{"\x1b]11;?\a", "\x1b]11;rgb:0000/0000/0000\a"},
		{"\x1b[6n", "\x1b[1;1R"},
		{"\x1b[c", "\x1b[?1;2c"},
		{"\x1b[0c", "\x1b[?1;2c"},
	}
	term.pending += string(output)
	for len(term.pending) > 0 {
		partial, matched := false, false
		for _, q := range queries {
			if strings.HasPrefix(term.pending, q.request) {
				if _, err := io.WriteString(w, q.response); err != nil {
					return err
				}
				term.pending = term.pending[len(q.request):]
				matched = true
				break
			}
			partial = partial || strings.HasPrefix(q.request, term.pending)
		}
		if matched {
			continue
		}
		if partial {
			break
		}
		term.pending = term.pending[1:]
	}
	return nil
}
