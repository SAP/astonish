package process

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// DefaultPackID is the pack used when neither the request nor the project
// names one.
const DefaultPackID = "software-dev"

//go:embed builtin/*.yaml builtin/*.script.json
var builtinFS embed.FS

// BuiltinScript returns the scripted-Orchestrator test script shipped for
// a built-in pack (used only when test routes are enabled).
func BuiltinScript(id string) ([]byte, bool) {
	data, err := builtinFS.ReadFile("builtin/" + id + ".script.json")
	return data, err == nil
}

// PackInfo describes an available pack.
type PackInfo struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Version     string      `json:"version"`
	Description string      `json:"description,omitempty"`
	Digest      string      `json:"digest"`
	Tracks      []TrackSpec `json:"tracks"`
}

// PackSource resolves pack ids. Built-in packs are one source; later
// phases chain store-backed sources in front of it.
type PackSource interface {
	Pack(ctx context.Context, id string) (*Pack, error)
	List(ctx context.Context) ([]PackInfo, error)
}

// ErrUnknownPack is wrapped by sources for an id they do not have.
var ErrUnknownPack = fmt.Errorf("process: unknown pack")

// BuiltinSource serves the packs embedded in the binary.
type BuiltinSource struct{}

// Pack returns a fresh parsed copy of a built-in pack.
func (BuiltinSource) Pack(_ context.Context, id string) (*Pack, error) { return Builtin(id) }

// List lists the built-in packs.
func (BuiltinSource) List(context.Context) ([]PackInfo, error) {
	var out []PackInfo
	for _, id := range BuiltinIDs() {
		p, err := Builtin(id)
		if err != nil {
			return nil, err
		}
		out = append(out, InfoOf(p))
	}
	return out, nil
}

// InfoOf summarises a pack.
func InfoOf(p *Pack) PackInfo {
	return PackInfo{ID: p.ID, Name: p.Name, Version: p.Version, Description: p.Description, Digest: p.Digest(), Tracks: append([]TrackSpec(nil), p.Tracks...)}
}

// ChainSource asks each source in order; the first that has the id wins.
type ChainSource []PackSource

// Pack resolves id from the first source that knows it.
func (c ChainSource) Pack(ctx context.Context, id string) (*Pack, error) {
	var last error
	for _, s := range c {
		p, err := s.Pack(ctx, id)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, ErrUnknownPack) {
			// A failing source must not silently fall back to another
			// source's pack of the same id.
			return nil, err
		}
		last = err
	}
	if last == nil {
		last = fmt.Errorf("%w %q", ErrUnknownPack, id)
	}
	return nil, last
}

// List merges the sources' packs; earlier sources shadow later ones.
func (c ChainSource) List(ctx context.Context) ([]PackInfo, error) {
	seen := map[string]bool{}
	var out []PackInfo
	for _, s := range c {
		infos, err := s.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, in := range infos {
			if !seen[in.ID] {
				seen[in.ID] = true
				out = append(out, in)
			}
		}
	}
	return out, nil
}

// Builtin returns a fresh parsed copy of a built-in pack.
func Builtin(id string) (*Pack, error) {
	data, err := builtinFS.ReadFile("builtin/" + id + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("%w %q", ErrUnknownPack, id)
	}
	return ParsePack(data)
}

// BuiltinIDs lists the embedded packs.
func BuiltinIDs() []string {
	entries, _ := builtinFS.ReadDir("builtin")
	var ids []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".yaml") {
			ids = append(ids, strings.TrimSuffix(e.Name(), ".yaml"))
		}
	}
	sort.Strings(ids)
	return ids
}

// DeliverySource serves only the packs of Inner whose delivery mode is in
// Allow (for example a Code Cloud adapter that can only open pull requests).
type DeliverySource struct {
	Inner PackSource
	Allow []Delivery
}

func (s DeliverySource) allowed(d Delivery) bool {
	for _, a := range s.Allow {
		if a == d {
			return true
		}
	}
	return false
}

// Pack resolves id; a pack with another delivery mode is unknown here.
func (s DeliverySource) Pack(ctx context.Context, id string) (*Pack, error) {
	p, err := s.Inner.Pack(ctx, id)
	if err != nil {
		return nil, err
	}
	if !s.allowed(p.DeliveryMode()) {
		return nil, fmt.Errorf("%w %q (delivery %s is not supported here)", ErrUnknownPack, id, p.DeliveryMode())
	}
	return p, nil
}

// List lists the allowed packs.
func (s DeliverySource) List(ctx context.Context) ([]PackInfo, error) {
	infos, err := s.Inner.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []PackInfo
	for _, in := range infos {
		p, err := s.Inner.Pack(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		if s.allowed(p.DeliveryMode()) {
			out = append(out, in)
		}
	}
	return out, nil
}
