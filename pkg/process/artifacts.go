package process

import (
	"errors"
	"path"
	"strconv"
	"strings"
)

const maxSlugLen = 48

// Slug turns a request title into a feature folder name.
func Slug(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			dash = false
		default:
			if b.Len() > 0 && !dash {
				b.WriteByte('-')
				dash = true
			}
		}
		if b.Len() >= maxSlugLen {
			break
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > maxSlugLen {
		s = strings.Trim(s[:maxSlugLen], "-")
	}
	if s == "" {
		return "feature"
	}
	return s
}

// UniqueSlug returns base, or base-2, base-3, … for the first not taken.
func UniqueSlug(base string, taken func(string) bool) string {
	if taken == nil || !taken(base) {
		return base
	}
	for i := 2; i < 1000; i++ {
		c := base + "-" + strconv.Itoa(i)
		if !taken(c) {
			return c
		}
	}
	return base + "-x"
}

// FeatureDir returns the workspace-relative folder of a feature.
func FeatureDir(base, feature string) (string, error) {
	if strings.TrimSpace(base) == "" || strings.TrimSpace(feature) == "" {
		return "", errors.New("process: empty artifact base or feature")
	}
	if strings.HasPrefix(base, "/") || strings.Contains(feature, "/") {
		return "", errors.New("process: artifact path must be relative")
	}
	for _, part := range strings.Split(base+"/"+feature, "/") {
		if part == ".." {
			return "", errors.New("process: artifact path must not contain ..")
		}
	}
	return path.Clean(base + "/" + feature), nil
}

// Branch is the git branch a project session works on for a feature.
func Branch(feature string) string { return "astonish/" + feature }
