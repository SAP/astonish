package process

import (
	"fmt"
	"strconv"
	"strings"
)

// LibraryInfo is the Process Studio metadata of a team library pack. The
// server sets it (from the stored pack and the caller); a client never
// chooses who created a pack or where it came from.
type LibraryInfo struct {
	// ForkedFrom is "<id>@<version>" of the pack this one was copied from.
	ForkedFrom string `yaml:"forked_from,omitempty" json:"forkedFrom,omitempty"`
	CreatedBy  string `yaml:"created_by,omitempty" json:"createdBy,omitempty"`
	UpdatedBy  string `yaml:"updated_by,omitempty" json:"updatedBy,omitempty"`
}

// ForkPack copies src as a new pack id (a one-time copy: later changes to
// src do not reach it). The copy starts at version 1.0.0 and records its
// origin.
func ForkPack(src *Pack, id, name, description string) (*Pack, error) {
	p := src.Clone()
	p.ID = strings.TrimSpace(id)
	p.Name = strings.TrimSpace(name)
	if p.Name == "" {
		p.Name = src.Name + " (copy)"
	}
	p.Description = strings.TrimSpace(description)
	if p.Description == "" {
		p.Description = "Forked from " + src.Name
	}
	p.Version = "1.0.0"
	p.Library = &LibraryInfo{ForkedFrom: src.ID + "@" + src.Version}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

// BumpVersion returns the next patch version: a.b.c → a.b.(c+1), a.b →
// a.b.1, "" → 1.0.0, anything else gets ".1" appended.
func BumpVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "1.0.0"
	}
	parts := strings.Split(v, ".")
	for _, part := range parts {
		if _, err := strconv.Atoi(part); err != nil {
			return v + ".1"
		}
	}
	switch len(parts) {
	case 3:
		n, _ := strconv.Atoi(parts[2])
		return fmt.Sprintf("%s.%s.%d", parts[0], parts[1], n+1)
	case 2:
		return v + ".1"
	}
	return v + ".1"
}

// ContentDigest is the digest of the pack without its version and library
// metadata: it changes only when the process itself changed.
func ContentDigest(p *Pack) string {
	c := p.Clone()
	c.Version = ""
	c.Library = nil
	return c.Digest()
}
