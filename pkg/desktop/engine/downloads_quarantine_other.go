//go:build !darwin

package engine

// markQuarantined is a no-op outside macOS, which has no quarantine attribute.
func markQuarantined(string) error { return nil }
