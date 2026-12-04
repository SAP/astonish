package baseconfig

import (
	"fmt"
)

// validEngines is the set of allowed browser engine values.
var validEngines = map[string]bool{
	"none":    true,
	"default": true,
}

// validArch is the set of allowed architecture values.
var validArch = map[string]bool{
	"amd64": true,
	"arm64": true,
}

// Validate checks the BaseConfig for correctness. Returns nil if valid.
func (c *BaseConfig) Validate() error {
	if c.Architecture != "" && !validArch[c.Architecture] {
		return fmt.Errorf("baseconfig: invalid architecture %q (expected amd64 or arm64)", c.Architecture)
	}

	if c.Browser.Engine != "" && !validEngines[c.Browser.Engine] {
		return fmt.Errorf("baseconfig: unsupported browser engine %q; set browser.engine to default or none and rebuild the base template", c.Browser.Engine)
	}

	// Unknown optional tool IDs are ignored at render time (removed catalog
	// entries, e.g. after a tool was deleted). No validation error here.

	return nil
}
