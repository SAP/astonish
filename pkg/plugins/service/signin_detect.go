package service

import (
	"context"
	"time"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/oauthclient"
	"github.com/SAP/astonish/pkg/store"
)

// SignInProbe reports whether the remote MCP server at url demands OAuth
// sign-in. An error means "unknown" and leaves the server unchanged.
type SignInProbe func(ctx context.Context, url string) (bool, error)

// signInProbeTimeout bounds one probe so a slow server cannot stall a sync.
const signInProbeTimeout = 8 * time.Second

// DefaultSignInProbe sends an unauthenticated MCP initialize through the
// SSRF-guarded OAuth HTTP client (https only, no private addresses) and
// reports a 401 Bearer challenge.
func DefaultSignInProbe(ctx context.Context, url string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, signInProbeTimeout)
	defer cancel()
	return oauthclient.RequiresSignIn(ctx, oauthclient.NewHTTPClient(false), url)
}

// DetectSignIns probes p's remote MCP servers that neither declare OAuth nor
// other headers and marks the ones answering with a Bearer challenge as
// needing sign-in (NeedsOAuth + SignInDetected). Servers already marked are
// not probed again. It reports whether any server changed. A nil probe is a
// no-op.
func DetectSignIns(ctx context.Context, p *plugins.Plugin, probe SignInProbe) bool {
	if p == nil || probe == nil {
		return false
	}
	changed := false
	for i := range p.MCPServers {
		s := &p.MCPServers[i]
		if s.NeedsOAuth || s.HasHeaders || s.URL == "" {
			continue
		}
		if s.Transport != plugins.TransportStreamableHTTP && s.Transport != plugins.TransportSSE {
			continue
		}
		need, err := probe(ctx, s.URL)
		if err != nil || !need {
			continue
		}
		s.NeedsOAuth, s.SignInDetected = true, true
		changed = true
	}
	return changed
}

// detectedSignIns returns the names of p's servers with a detected sign-in.
func detectedSignIns(p plugins.Plugin) map[string]bool {
	out := map[string]bool{}
	for _, s := range p.MCPServers {
		if s.SignInDetected {
			out[s.Name] = true
		}
	}
	return out
}

func sameSignIns(a, b plugins.Plugin) bool {
	x, y := detectedSignIns(a), detectedSignIns(b)
	if len(x) != len(y) {
		return false
	}
	for k := range x {
		if !y[k] {
			return false
		}
	}
	return true
}

// RefreshSignIns probes the record's remote servers (see DetectSignIns) and
// persists newly detected sign-ins on the catalog record. It returns the
// (possibly updated) plugin metadata. Used when a user enables a plugin so a
// server that started requiring OAuth after the last sync is handled at once.
func RefreshSignIns(ctx context.Context, cat store.PluginCatalogStore, rec *store.PluginRecord, probe SignInProbe) (PluginMeta, bool, error) {
	m := DecodeMeta(rec)
	if cat == nil || rec == nil || !DetectSignIns(ctx, &m.Plugin, probe) {
		return m, false, nil
	}
	r := *rec
	r.Metadata = marshalMeta(m)
	if err := cat.SavePlugin(ctx, &r); err != nil {
		return m, false, err
	}
	*rec = r
	return m, true, nil
}
