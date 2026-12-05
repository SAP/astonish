package client

import (
	"fmt"
	"io"
	"strings"
)

// ssoDeviceInitResponse keeps the browser's user code separate from the secret
// device code used exclusively for polling. VerifyURL is a public session URL.
type ssoDeviceInitResponse struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	VerifyURL  string `json:"verify_url"`
	ExpiresIn  int    `json:"expires_in"`
	Interval   int    `json:"interval"`
}

// displayUserCode must succeed before opening the browser. Older servers without
// a user code cannot safely bind browser approval to the CLI the user started.
func (r ssoDeviceInitResponse) displayUserCode(w io.Writer) error {
	if strings.TrimSpace(r.UserCode) == "" {
		return fmt.Errorf("server did not return an SSO user code (ensure server version supports secure CLI SSO)")
	}
	if _, err := fmt.Fprintf(w, "Authorize only the CLI you started. Enter this code in your browser: %s\n", r.UserCode); err != nil {
		return fmt.Errorf("display SSO user code: %w", err)
	}
	return nil
}
