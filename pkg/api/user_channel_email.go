package api

import (
	"context"
	"net/mail"
	"strings"

	"github.com/SAP/astonish/pkg/store"
)

// channelLinkEmail only selects a destination for a verification challenge. It
// does not create or verify a link; proof still requires the one-time code.
func channelLinkEmail(ctx context.Context, backend store.PlatformBackend, userID, supplied string) (string, error) {
	address := supplied
	if strings.TrimSpace(address) == "" {
		if backend == nil || userID == "" {
			return "", store.ErrSessionFileForbidden
		}
		user, err := backend.Users().GetByID(ctx, userID)
		if err != nil {
			return "", err
		}
		if user == nil || user.ID != userID || user.Status != "active" {
			return "", store.ErrSessionFileForbidden
		}
		address = user.Email
	}
	address = canonicalEmailAddress(address)
	if address == "" {
		return "", store.ErrSessionFileInvalid
	}
	return address, nil
}

// canonicalEmailAddress returns a lower-cased bare address, or "" when raw is
// not exactly one address without a display name or header-breaking bytes.
func canonicalEmailAddress(raw string) string {
	if strings.ContainsAny(raw, "\r\n\x00") {
		return ""
	}
	address := strings.ToLower(strings.TrimSpace(raw))
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Name != "" || parsed.Address != address {
		return ""
	}
	return address
}
