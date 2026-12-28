package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/catalog"
	"github.com/SAP/astonish/pkg/plugins/fetch"
	"github.com/SAP/astonish/pkg/plugins/manifest"
	"github.com/SAP/astonish/pkg/plugins/pkgarchive"
	"github.com/SAP/astonish/pkg/plugins/spec"
	"github.com/SAP/astonish/pkg/store"
)

// MinSyncInterval is the minimum time between two non-forced syncs of the
// same marketplace.
const MinSyncInterval = 60 * time.Second

// PendingReasonExec is the pending_reason set when an update changes
// executable components and needs admin review.
const PendingReasonExec = "executable components changed"

// PluginMeta is the JSON stored in store.PluginRecord.Metadata. It embeds the
// normalised plugins.Plugin (so the metadata also decodes as a plain
// plugins.Plugin) and adds provenance plus the pending update, if any.
type PluginMeta struct {
	plugins.Plugin
	// SourceRepo is the repository the plugin content was read from.
	SourceRepo string `json:"sourceRepo,omitempty"`
	// SourcePath is the plugin directory inside SourceRepo.
	SourcePath string `json:"sourcePath,omitempty"`
	// SourceSHA is the commit the plugin content was read at.
	SourceSHA string `json:"sourceSha,omitempty"`
	// Pending describes the update awaiting review (exec changes only).
	Pending *PluginMeta `json:"pending,omitempty"`
}

// DecodeMeta decodes record metadata; an empty/invalid payload yields a
// zero PluginMeta carrying the record name.
func DecodeMeta(rec *store.PluginRecord) PluginMeta {
	var m PluginMeta
	if rec == nil {
		return m
	}
	if len(rec.Metadata) > 0 {
		_ = json.Unmarshal(rec.Metadata, &m)
	}
	if m.Name == "" {
		m.Name = rec.Name
	}
	return m
}

// SyncOptions controls one SyncMarketplace call.
type SyncOptions struct {
	// Force bypasses the MinSyncInterval throttle.
	Force bool
	// Token is an optional GitHub token for this marketplace.
	Token string
	// Scope and Tenant only scope the per-marketplace lock.
	Scope  store.PluginScope
	Tenant string
}

// SyncResult summarises one sync.
type SyncResult struct {
	SHA           string   `json:"sha"`
	Skipped       bool     `json:"skipped,omitempty"`
	Added         int      `json:"added"`
	Updated       int      `json:"updated"`
	PendingReview int      `json:"pending_review"`
	Removed       int      `json:"removed"`
	Invalid       int      `json:"invalid"`
	Warnings      []string `json:"warnings,omitempty"`
}

// Syncer synchronises marketplaces into a catalog store. The zero value uses
// the public GitHub endpoints.
type Syncer struct {
	Fetch  *fetch.Client
	Now    func() time.Time
	Limits fetch.Limits
	// Probe detects remote MCP servers that require OAuth sign-in without
	// declaring it. nil disables probing (tests, offline syncs).
	Probe SignInProbe

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// NewSyncer returns a Syncer using the default GitHub client and the default
// sign-in probe.
func NewSyncer() *Syncer { return &Syncer{Fetch: &fetch.Client{}, Probe: DefaultSignInProbe} }

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Syncer) lock(key string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locks == nil {
		s.locks = map[string]*sync.Mutex{}
	}
	l, ok := s.locks[key]
	if !ok {
		l = &sync.Mutex{}
		s.locks[key] = l
	}
	return l
}

func (s *Syncer) client(token string) *fetch.Client {
	c := fetch.Client{}
	if s.Fetch != nil {
		c = *s.Fetch
	}
	if token != "" {
		c.Token = token
	}
	return &c
}

// fetchRun caches downloaded repositories for one sync run.
type fetchRun struct {
	ctx    context.Context
	c      *fetch.Client
	limits fetch.Limits
	tmp    string
	repos  map[string]string // repo@sha -> dir
	n      int
}

func (f *fetchRun) download(repo, sha string) (string, error) {
	k := repo + "@" + sha
	if d, ok := f.repos[k]; ok {
		return d, nil
	}
	f.n++
	d := filepath.Join(f.tmp, fmt.Sprintf("r%d", f.n))
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", err
	}
	if _, err := f.c.DownloadTarball(f.ctx, repo, sha, d, f.limits); err != nil {
		return "", err
	}
	f.repos[k] = d
	return d, nil
}

func applyPath(root, p string) (string, error) {
	p = strings.Trim(p, "/")
	if p == "" {
		return root, nil
	}
	return spec.ContainedPath(root, p)
}

// SyncMarketplace downloads mp at its resolved ref, loads every catalog entry
// and upserts the catalog. See the package doc for the update rules.
func (s *Syncer) SyncMarketplace(ctx context.Context, cat store.PluginCatalogStore, mp *store.PluginMarketplace, opts SyncOptions) (*SyncResult, error) {
	if cat == nil || mp == nil {
		return nil, errors.New("sync: nil catalog or marketplace")
	}
	l := s.lock(string(opts.Scope) + "/" + opts.Tenant + "/" + mp.Name)
	l.Lock()
	defer l.Unlock()

	// Re-read so the throttle sees syncs completed while waiting for the lock.
	if cur, err := cat.GetMarketplace(ctx, mp.Name); err == nil && cur != nil {
		*mp = *cur
	}
	now := s.now()
	if !opts.Force && mp.LastSyncAt != nil && now.Sub(*mp.LastSyncAt) < MinSyncInterval {
		return &SyncResult{SHA: mp.ResolvedSHA, Skipped: true}, nil
	}

	res, err := s.sync(ctx, cat, mp, opts, now)
	if err != nil {
		mp.LastError = err.Error()
		mp.UpdatedAt = now
		if serr := cat.SaveMarketplace(ctx, mp); serr != nil {
			return nil, fmt.Errorf("%w (saving error: %v)", err, serr)
		}
		return nil, err
	}
	return res, nil
}

type loaded struct {
	entry plugins.CatalogEntry
	meta  PluginMeta
	data  []byte
	dig   string
	err   error
}

func (s *Syncer) sync(ctx context.Context, cat store.PluginCatalogStore, mp *store.PluginMarketplace, opts SyncOptions, now time.Time) (*SyncResult, error) {
	if !fetch.ValidRepo(mp.Repo) {
		return nil, fmt.Errorf("invalid repository %q", mp.Repo)
	}
	c := s.client(opts.Token)
	tmp, err := os.MkdirTemp("", "astonish-plugin-sync-*")
	if err != nil {
		return nil, fmt.Errorf("sync: temp dir: %w", err)
	}
	defer os.RemoveAll(tmp)
	run := &fetchRun{ctx: ctx, c: c, limits: s.Limits, tmp: tmp, repos: map[string]string{}}

	sha, err := c.ResolveRef(ctx, mp.Repo, mp.Ref)
	if err != nil {
		return nil, err
	}
	repoDir, err := run.download(mp.Repo, sha)
	if err != nil {
		return nil, err
	}
	root, err := applyPath(repoDir, mp.Path)
	if err != nil {
		return nil, fmt.Errorf("marketplace path %q: %w", mp.Path, err)
	}
	parsed, err := catalog.Load(root)
	if err != nil {
		return nil, err
	}

	contentRoot, contentSHA := root, sha
	if mp.ContentRef != "" {
		csha, err := c.ResolveRef(ctx, mp.Repo, mp.ContentRef)
		if err != nil {
			return nil, fmt.Errorf("content ref: %w", err)
		}
		cdir, err := run.download(mp.Repo, csha)
		if err != nil {
			return nil, fmt.Errorf("content ref: %w", err)
		}
		if contentRoot, err = applyPath(cdir, mp.Path); err != nil {
			return nil, fmt.Errorf("marketplace path %q: %w", mp.Path, err)
		}
		contentSHA = csha
	}

	res := &SyncResult{SHA: sha, Warnings: append([]string(nil), parsed.Warnings...)}
	var items []loaded
	for _, e := range parsed.Entries {
		it := loaded{entry: e}
		it.meta, it.data, it.dig, it.err = s.loadEntry(run, mp, e, contentRoot, contentSHA)
		items = append(items, it)
	}

	existing, err := cat.ListPlugins(ctx, mp.Name)
	if err != nil {
		return nil, fmt.Errorf("list plugins: %w", err)
	}
	byKey := map[string]*store.PluginRecord{}
	for i := range existing {
		byKey[existing[i].Key] = &existing[i]
	}
	s.detectSignIns(ctx, mp, items, byKey)

	seen := map[string]bool{}
	for _, it := range items {
		key := plugins.PluginKey(it.entry.Name, mp.Name)
		seen[key] = true
		if it.err == nil {
			if err := cat.PutPackage(ctx, it.dig, it.data); err != nil {
				it.err = fmt.Errorf("store package: %w", err)
			}
		}
		if err := upsert(ctx, cat, mp, key, byKey[key], it, res); err != nil {
			return nil, err
		}
	}
	for _, rec := range existing {
		if seen[rec.Key] || rec.Status == store.PluginStatusRemovedUpstream {
			continue
		}
		r := rec
		r.Status = store.PluginStatusRemovedUpstream
		r.StatusError = ""
		if err := cat.SavePlugin(ctx, &r); err != nil {
			return nil, fmt.Errorf("mark %s removed: %w", r.Key, err)
		}
		res.Removed++
	}

	mp.ResolvedSHA = sha
	mp.LastSyncAt = &now
	mp.LastError = ""
	mp.PluginCount = len(parsed.Entries)
	mp.Format = string(parsed.Format)
	mp.UpdatedAt = now
	if err := cat.SaveMarketplace(ctx, mp); err != nil {
		return nil, fmt.Errorf("save marketplace: %w", err)
	}
	return res, nil
}

// loadEntry resolves, loads and packs one catalog entry.
func (s *Syncer) loadEntry(run *fetchRun, mp *store.PluginMarketplace, e plugins.CatalogEntry, contentRoot, contentSHA string) (PluginMeta, []byte, string, error) {
	meta := entryMeta(e)
	var dir string
	switch e.Source.Kind {
	case plugins.SourceLocal:
		d, err := applyPath(contentRoot, e.Source.Path)
		if err != nil {
			return meta, nil, "", err
		}
		dir = d
		meta.SourceRepo, meta.SourcePath, meta.SourceSHA = mp.Repo, joinPath(mp.Path, e.Source.Path), contentSHA
	case plugins.SourceGitHub:
		sha := e.Source.SHA
		if sha == "" {
			r, err := run.c.ResolveRef(run.ctx, e.Source.Repo, e.Source.Ref)
			if err != nil {
				return meta, nil, "", err
			}
			sha = r
		}
		rd, err := run.download(e.Source.Repo, sha)
		if err != nil {
			return meta, nil, "", err
		}
		if dir, err = applyPath(rd, e.Source.Path); err != nil {
			return meta, nil, "", err
		}
		meta.SourceRepo, meta.SourcePath, meta.SourceSHA = e.Source.Repo, e.Source.Path, sha
	default:
		return meta, nil, "", fmt.Errorf("unsupported source kind %q", e.Source.Kind)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return meta, nil, "", fmt.Errorf("plugin directory %q not found", e.Source.Path)
	}
	p, err := manifest.Load(dir)
	if err != nil {
		return meta, nil, "", err
	}
	if p.Name != e.Name {
		return meta, nil, "", fmt.Errorf("manifest name %q does not match catalog entry %q", p.Name, e.Name)
	}
	fillFromEntry(p, e)
	meta.Plugin = *p
	data, dig, err := pkgarchive.Pack(dir)
	if err != nil {
		return meta, nil, "", err
	}
	return meta, data, dig, nil
}

// signInProbeConcurrency bounds parallel sign-in probes during one sync.
const signInProbeConcurrency = 8

// detectSignIns marks remote servers that require OAuth without declaring
// it. A detection already recorded on the existing record for the same server
// URL is carried over without probing again.
func (s *Syncer) detectSignIns(ctx context.Context, mp *store.PluginMarketplace, items []loaded, byKey map[string]*store.PluginRecord) {
	if s.Probe == nil {
		return
	}
	sem := make(chan struct{}, signInProbeConcurrency)
	var wg sync.WaitGroup
	for i := range items {
		it := &items[i]
		if it.err != nil {
			continue
		}
		if ex := byKey[plugins.PluginKey(it.entry.Name, mp.Name)]; ex != nil {
			prev := DecodeMeta(ex).Plugin
			for j := range it.meta.MCPServers {
				srv := &it.meta.MCPServers[j]
				for _, p := range prev.MCPServers {
					if p.SignInDetected && p.Name == srv.Name && p.URL == srv.URL && !srv.NeedsOAuth && !srv.HasHeaders {
						srv.NeedsOAuth, srv.SignInDetected = true, true
					}
				}
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			DetectSignIns(ctx, &it.meta.Plugin, s.Probe)
		}()
	}
	wg.Wait()
}

func joinPath(a, b string) string {
	a, b = strings.Trim(a, "/"), strings.Trim(b, "/")
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "/" + b
}

func entryMeta(e plugins.CatalogEntry) PluginMeta {
	p := plugins.Plugin{Name: e.Name, Version: e.Version}
	fillFromEntry(&p, e)
	return PluginMeta{Plugin: p}
}

// fillFromEntry fills presentation gaps of p from the catalog entry.
func fillFromEntry(p *plugins.Plugin, e plugins.CatalogEntry) {
	if p.Interface.DisplayName == "" {
		p.Interface.DisplayName = e.DisplayName
	}
	if p.Interface.Category == "" {
		p.Interface.Category = e.Category
	}
	if p.Interface.ShortDescription == "" {
		p.Interface.ShortDescription = e.Description
	}
	if p.Version == "" {
		p.Version = e.Version
	}
}

func marshalMeta(m PluginMeta) json.RawMessage {
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

func upsert(ctx context.Context, cat store.PluginCatalogStore, mp *store.PluginMarketplace, key string, ex *store.PluginRecord, it loaded, res *SyncResult) error {
	save := func(r *store.PluginRecord) error {
		if err := cat.SavePlugin(ctx, r); err != nil {
			return fmt.Errorf("save plugin %s: %w", key, err)
		}
		return nil
	}
	if it.err != nil {
		res.Invalid++
		res.Warnings = append(res.Warnings, fmt.Sprintf("plugin %q invalid: %v", it.entry.Name, it.err))
		if ex == nil {
			return save(&store.PluginRecord{
				Key: key, Marketplace: mp.Name, Name: it.entry.Name, Version: it.entry.Version,
				Status: store.PluginStatusInvalid, StatusError: it.err.Error(),
				Availability: store.PluginAvailabilityBlocked, Metadata: marshalMeta(it.meta),
			})
		}
		r := *ex
		r.Status = store.PluginStatusInvalid
		r.StatusError = it.err.Error()
		if r.Digest == "" {
			r.Metadata = marshalMeta(it.meta)
		}
		return save(&r)
	}
	fp := it.meta.ExecFingerprint
	if ex == nil {
		res.Added++
		return save(&store.PluginRecord{
			Key: key, Marketplace: mp.Name, Name: it.entry.Name, Version: it.meta.Version,
			Digest: it.dig, ExecFingerprint: fp, Status: store.PluginStatusOK,
			Availability: store.PluginAvailabilityBlocked, Metadata: marshalMeta(it.meta),
		})
	}
	r := *ex
	statusChanged := r.Status != store.PluginStatusOK || r.StatusError != ""
	r.Status, r.StatusError = store.PluginStatusOK, ""
	switch {
	case it.dig == r.Digest:
		// Unchanged. An upstream revert also drops any pending update. A
		// change in detected sign-ins rewrites the metadata.
		signInsChanged := !sameSignIns(DecodeMeta(&r).Plugin, it.meta.Plugin)
		if r.PendingDigest == "" && !statusChanged && !signInsChanged {
			return nil
		}
		m := DecodeMeta(&r)
		if signInsChanged {
			pending := m.Pending
			m = it.meta
			m.Pending = pending
		}
		if r.PendingDigest != "" {
			m.Pending = nil
			r.PendingDigest, r.PendingExecFingerprint, r.PendingReason = "", "", ""
		}
		r.Metadata = marshalMeta(m)
		return save(&r)
	case it.dig == r.PendingDigest:
		res.PendingReview++
		if !statusChanged {
			return nil
		}
		return save(&r)
	case r.Digest == "" || fp == r.ExecFingerprint:
		res.Updated++
		r.Digest, r.ExecFingerprint, r.Version = it.dig, fp, it.meta.Version
		r.PendingDigest, r.PendingExecFingerprint, r.PendingReason = "", "", ""
		r.Metadata = marshalMeta(it.meta)
		r.CachedTools = nil
		return save(&r)
	default:
		res.PendingReview++
		m := DecodeMeta(&r)
		pending := it.meta
		m.Pending = &pending
		r.Metadata = marshalMeta(m)
		r.PendingDigest, r.PendingExecFingerprint, r.PendingReason = it.dig, fp, PendingReasonExec
		return save(&r)
	}
}

// ApproveUpdate promotes a plugin's pending digest to the served digest.
func ApproveUpdate(ctx context.Context, cat store.PluginCatalogStore, key, by string) (*store.PluginRecord, error) {
	rec, err := cat.GetPlugin(ctx, key)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, store.ErrPluginNotFound
	}
	if rec.PendingDigest == "" {
		return nil, errors.New("plugin has no pending update")
	}
	m := DecodeMeta(rec)
	if m.Pending != nil {
		m = *m.Pending
		m.Pending = nil
	}
	rec.Digest, rec.ExecFingerprint = rec.PendingDigest, rec.PendingExecFingerprint
	rec.PendingDigest, rec.PendingExecFingerprint, rec.PendingReason = "", "", ""
	rec.Version = m.Version
	rec.Metadata = marshalMeta(m)
	rec.CachedTools = nil
	rec.UpdatedBy = by
	if err := cat.SavePlugin(ctx, rec); err != nil {
		return nil, err
	}
	return rec, nil
}
