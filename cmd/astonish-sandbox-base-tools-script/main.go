// Command astonish-sandbox-base-tools-script emits
// docker/sandbox-base/astonish-base-tools.sh: the default @base tools
// (baseconfig.ImageConfig rendered for amd64 and arm64), installed into the
// astonish-sandbox-base image so seeding @base needs no build.
//
// Usage: make sandbox-base-tools
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/SAP/astonish/pkg/sandbox/baseconfig"
)

func main() {
	if err := run(os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "astonish-sandbox-base-tools-script: %v\n", err)
		os.Exit(1)
	}
}

func run(w io.Writer) error {
	script, err := baseconfig.ImageInstallScript()
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, script)
	return err
}
