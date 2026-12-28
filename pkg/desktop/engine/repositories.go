package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Repository is a local folder the user added to the desktop app.
type Repository struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Branch  string    `json:"branch"`
	Remote  string    `json:"remote"`
	IsGit   bool      `json:"isGit"`
	Missing bool      `json:"missing"`
	AddedAt time.Time `json:"addedAt"`
}

// Repository store errors.
var (
	ErrInvalidPath  = errors.New("path must be an absolute path to an existing folder")
	ErrDuplicate    = errors.New("already added")
	ErrRepoNotFound = errors.New("repository not found")
)

type storedRepository struct {
	ID      string    `json:"id"`
	Path    string    `json:"path"`
	AddedAt time.Time `json:"addedAt"`
}

type repositoriesFile struct {
	Version      int                `json:"version"`
	Repositories []storedRepository `json:"repositories"`
}

// RepositoryStore persists the list in <configDir>/desktop/repositories.json.
type RepositoryStore struct {
	path string
	mu   sync.Mutex
}

// NewRepositoryStore returns a store rooted in configDir.
func NewRepositoryStore(configDir string) *RepositoryStore {
	return &RepositoryStore{path: filepath.Join(configDir, "desktop", "repositories.json")}
}

// Path returns the JSON file location.
func (s *RepositoryStore) Path() string { return s.path }

func canonicalPath(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	return clean
}

func repositoryID(canonical string) string {
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])[:12]
}

func (s *RepositoryStore) load() (repositoriesFile, error) {
	f := repositoriesFile{Version: 1}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, fmt.Errorf("read repositories: %w", err)
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, fmt.Errorf("parse repositories: %w", err)
	}
	if f.Version == 0 {
		f.Version = 1
	}
	return f, nil
}

func (s *RepositoryStore) save(f repositoriesFile) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create desktop dir: %w", err)
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".repositories-*.json")
	if err != nil {
		return fmt.Errorf("write repositories: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write repositories: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

// List returns the stored repositories enriched with live folder/git state.
func (s *RepositoryStore) List(ctx context.Context) ([]Repository, error) {
	s.mu.Lock()
	f, err := s.load()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := enrichAll(ctx, f.Repositories)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

// Add validates path and stores it. On a duplicate it returns the existing
// repository together with ErrDuplicate.
func (s *RepositoryStore) Add(ctx context.Context, path string) (Repository, error) {
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) {
		return Repository{}, ErrInvalidPath
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return Repository{}, ErrInvalidPath
	}
	canonical := canonicalPath(path)
	id := repositoryID(canonical)

	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return Repository{}, err
	}
	for _, r := range f.Repositories {
		if r.ID == id {
			return enrich(ctx, r), ErrDuplicate
		}
	}
	stored := storedRepository{ID: id, Path: canonical, AddedAt: time.Now().UTC()}
	f.Repositories = append(f.Repositories, stored)
	if err := s.save(f); err != nil {
		return Repository{}, err
	}
	return enrich(ctx, stored), nil
}

// Remove deletes the entry. The folder on disk is never touched.
func (s *RepositoryStore) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return err
	}
	kept := f.Repositories[:0]
	found := false
	for _, r := range f.Repositories {
		if r.ID == id {
			found = true
			continue
		}
		kept = append(kept, r)
	}
	if !found {
		return ErrRepoNotFound
	}
	f.Repositories = kept
	return s.save(f)
}

func enrich(ctx context.Context, r storedRepository) Repository {
	repo := Repository{ID: r.ID, Name: filepath.Base(r.Path), Path: r.Path, AddedAt: r.AddedAt}
	info, err := os.Stat(r.Path)
	if err != nil || !info.IsDir() {
		repo.Missing = true
		return repo
	}
	if _, err := os.Stat(filepath.Join(r.Path, ".git")); err == nil {
		repo.IsGit = true
	}
	if repo.IsGit {
		repo.Branch = gitBranch(ctx, r.Path)
		repo.Remote = gitOutput(ctx, r.Path, "remote", "get-url", "origin")
	}
	return repo
}

// gitTimeout bounds each git call so a slow or network-mounted repository
// cannot block the list.
const gitTimeout = 2 * time.Second

// gitBranch mirrors gitutil.DetectBranch with a timeout: empty for detached
// HEAD or on error.
func gitBranch(ctx context.Context, dir string) string {
	b := gitOutput(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if b == "HEAD" {
		return ""
	}
	return b
}

func gitOutput(ctx context.Context, dir string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// enrichAll enriches entries with bounded parallelism, keeping order.
func enrichAll(ctx context.Context, stored []storedRepository) []Repository {
	out := make([]Repository, len(stored))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, r := range stored {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, r storedRepository) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i] = enrich(ctx, r)
		}(i, r)
	}
	wg.Wait()
	return out
}
