// Package catalog detects and parses marketplace catalogs in the Codex,
// Copilot and Claude formats into a normalised list of entries. Repository
// supplied policy/installation/authentication fields are always discarded.
package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/spec"
)

// ErrNoCatalog is returned by Detect when no known catalog file exists.
var ErrNoCatalog = errors.New("no marketplace catalog found")

// Catalog is a parsed marketplace.
type Catalog struct {
	Format      plugins.CatalogFormat  `json:"format"`
	Name        string                 `json:"name"`
	DisplayName string                 `json:"displayName,omitempty"`
	Description string                 `json:"description,omitempty"`
	Entries     []plugins.CatalogEntry `json:"entries"`
	Warnings    []string               `json:"warnings,omitempty"`
}

// Detect returns the first catalog format present under root, trying Codex,
// then Copilot, then Claude.
func Detect(root string) (plugins.CatalogFormat, string, error) {
	for _, f := range []plugins.CatalogFormat{plugins.CatalogCodex, plugins.CatalogCopilot, plugins.CatalogClaude} {
		p, err := spec.ContainedPath(root, plugins.CatalogPath(f))
		if err != nil {
			continue
		}
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return f, p, nil
		}
	}
	return "", "", ErrNoCatalog
}

// Load detects and parses the catalog under root.
func Load(root string) (*Catalog, error) {
	f, p, err := Detect(root)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read catalog %s: %w", p, err)
	}
	return Parse(f, raw)
}

type rawEntry struct {
	Name        string          `json:"name"`
	Source      json.RawMessage `json:"source"`
	Category    string          `json:"category"`
	Version     string          `json:"version"`
	Description string          `json:"description"`
	Interface   struct {
		DisplayName      string `json:"displayName"`
		ShortDescription string `json:"shortDescription"`
		Category         string `json:"category"`
	} `json:"interface"`
}

type rawCatalog struct {
	Name      string `json:"name"`
	Interface struct {
		DisplayName string `json:"displayName"`
	} `json:"interface"`
	Metadata struct {
		Description string `json:"description"`
	} `json:"metadata"`
	Description string     `json:"description"`
	Plugins     []rawEntry `json:"plugins"`
}

type rawSource struct {
	Source string `json:"source"`
	Path   string `json:"path"`
	URL    string `json:"url"`
	Repo   string `json:"repo"`
	Ref    string `json:"ref"`
	SHA    string `json:"sha"`
}

// Parse parses raw catalog bytes in format f.
func Parse(f plugins.CatalogFormat, raw []byte) (*Catalog, error) {
	switch f {
	case plugins.CatalogCodex, plugins.CatalogCopilot, plugins.CatalogClaude:
	default:
		return nil, fmt.Errorf("unknown catalog format %q", f)
	}
	var rc rawCatalog
	if err := json.Unmarshal(raw, &rc); err != nil {
		return nil, fmt.Errorf("parse %s catalog: %w", f, err)
	}
	c := &Catalog{Format: f, Name: rc.Name, DisplayName: rc.Interface.DisplayName, Description: rc.Metadata.Description}
	if c.Description == "" {
		c.Description = rc.Description
	}
	seen := map[string]bool{}
	for i, re := range rc.Plugins {
		if !spec.ValidName(re.Name) {
			c.Warnings = append(c.Warnings, fmt.Sprintf("plugins[%d]: invalid name %q skipped", i, re.Name))
			continue
		}
		if seen[re.Name] {
			c.Warnings = append(c.Warnings, fmt.Sprintf("plugins[%d]: duplicate name %q skipped", i, re.Name))
			continue
		}
		src, err := parseSource(f, re.Source)
		if err != nil {
			c.Warnings = append(c.Warnings, fmt.Sprintf("plugin %q skipped: %v", re.Name, err))
			continue
		}
		seen[re.Name] = true
		e := plugins.CatalogEntry{
			Name:        re.Name,
			DisplayName: re.Interface.DisplayName,
			Category:    re.Category,
			Version:     re.Version,
			Description: re.Description,
			Source:      src,
		}
		if e.Category == "" {
			e.Category = re.Interface.Category
		}
		if e.Description == "" {
			e.Description = re.Interface.ShortDescription
		}
		c.Entries = append(c.Entries, e)
	}
	return c, nil
}

func parseSource(f plugins.CatalogFormat, raw json.RawMessage) (plugins.SourceRef, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return plugins.SourceRef{}, errors.New("missing source")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if f == plugins.CatalogCodex {
			return plugins.SourceRef{}, errors.New("codex source must be an object")
		}
		p, err := cleanRel(s)
		if err != nil {
			return plugins.SourceRef{}, err
		}
		return plugins.SourceRef{Kind: plugins.SourceLocal, Path: p}, nil
	}
	var rs rawSource
	if err := json.Unmarshal(raw, &rs); err != nil {
		return plugins.SourceRef{}, fmt.Errorf("invalid source: %w", err)
	}
	switch rs.Source {
	case "local":
		p, err := cleanRel(rs.Path)
		if err != nil {
			return plugins.SourceRef{}, err
		}
		return plugins.SourceRef{Kind: plugins.SourceLocal, Path: p}, nil
	case "github":
		if !repoRe.MatchString(rs.Repo) {
			return plugins.SourceRef{}, fmt.Errorf("invalid github repo %q", rs.Repo)
		}
		p, err := cleanRel(rs.Path)
		if err != nil {
			return plugins.SourceRef{}, err
		}
		return ghRef(rs.Repo, p, rs.Ref, rs.SHA)
	case "url", "git-subdir":
		repo, err := repoFromURL(rs.URL)
		if err != nil {
			return plugins.SourceRef{}, err
		}
		p := ""
		if rs.Source == "git-subdir" {
			if p, err = cleanRel(rs.Path); err != nil {
				return plugins.SourceRef{}, err
			}
		}
		return ghRef(repo, p, rs.Ref, rs.SHA)
	default:
		return plugins.SourceRef{}, fmt.Errorf("unsupported source type %q", rs.Source)
	}
}

var (
	repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	shaRe  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func ghRef(repo, p, ref, sha string) (plugins.SourceRef, error) {
	if sha != "" && !shaRe.MatchString(sha) {
		return plugins.SourceRef{}, fmt.Errorf("invalid sha %q", sha)
	}
	return plugins.SourceRef{Kind: plugins.SourceGitHub, Repo: repo, Path: p, Ref: ref, SHA: sha}, nil
}

func repoFromURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid source url %q: %w", raw, err)
	}
	if u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
		return "", fmt.Errorf("unsupported source url %q: only https://github.com repositories are allowed", raw)
	}
	repo := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if !repoRe.MatchString(repo) {
		return "", fmt.Errorf("unsupported source url %q: expected github.com/owner/repo", raw)
	}
	return repo, nil
}

// cleanRel normalises a relative path ("./x", "x/", "") and rejects absolute
// or escaping paths. "." and "" map to "".
func cleanRel(p string) (string, error) {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || filepath.IsAbs(p) || strings.Contains(p, `\`) {
		return "", fmt.Errorf("source path %q must be relative", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("source path %q must not contain '..'", p)
		}
	}
	c := path.Clean("/" + p)
	c = strings.TrimPrefix(c, "/")
	return c, nil
}
