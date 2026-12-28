package handlers

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/foxzi/sendry/internal/web/drift"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// Domain drift: compare what the panel deployed with what each MTA reports.
//
// The panel records a deployment (status and config hash) when it pushes a
// domain, but used to never look at the server again, so a domain deleted or
// edited directly on an MTA still showed "Deployed". Each server's domain list
// is fetched with one API call, whatever the number of domains, and cached for
// serverDomainsTTL. Changes the panel itself makes on a server drop that
// server's entry, so the next page shows the result right away.

const (
	serverDomainsTTL     = time.Minute
	serverDomainsTimeout = 3 * time.Second
)

// Deployment states shown for a domain on a server, see package drift.
const (
	stateSynced      = drift.Synced
	stateOutdated    = drift.Outdated
	stateFailed      = drift.Failed
	stateMissing     = drift.Missing
	stateDiffers     = drift.Differs
	stateUnknown     = drift.Unknown
	stateNotDeployed = drift.NotDeployed
)

// deploymentState is a domain's state on one server.
type deploymentState = drift.State

type serverDomainsEntry struct {
	domains   map[string]*sendry.Domain
	err       error
	fetchedAt time.Time
}

type serverDomainsCache struct {
	mu      sync.Mutex
	entries map[string]serverDomainsEntry
}

func newServerDomainsCache() *serverDomainsCache {
	return &serverDomainsCache{entries: make(map[string]serverDomainsEntry)}
}

func (c *serverDomainsCache) invalidate(server string) {
	c.mu.Lock()
	delete(c.entries, server)
	c.mu.Unlock()
}

// ForgetServerDomains drops what the pages remember of a server's domains,
// after they were changed there outside the handlers.
func (h *Handlers) ForgetServerDomains(server string) { h.serverDomainsCache.invalidate(server) }

func (c *serverDomainsCache) store(server string, list []*sendry.Domain) {
	c.mu.Lock()
	c.entries[server] = newServerDomainsEntry(list, nil)
	c.mu.Unlock()
}

func newServerDomainsEntry(list []*sendry.Domain, err error) serverDomainsEntry {
	e := serverDomainsEntry{err: err, fetchedAt: time.Now()}
	if err == nil {
		e.domains = make(map[string]*sendry.Domain, len(list))
		for _, d := range list {
			e.domains[d.Domain] = d
		}
	}
	return e
}

// serverDomains returns each server's domain list, from the cache when it is
// fresh. Stale servers are asked in parallel; a failure is cached too, so an
// unreachable server does not slow down every page for the whole TTL.
func (h *Handlers) serverDomains(ctx context.Context, servers []string, refresh bool) map[string]serverDomainsEntry {
	out := make(map[string]serverDomainsEntry, len(servers))
	var stale []string
	c := h.serverDomainsCache
	c.mu.Lock()
	for _, s := range servers {
		if _, seen := out[s]; seen || slices.Contains(stale, s) {
			continue
		}
		if e, ok := c.entries[s]; ok && !refresh && time.Since(e.fetchedAt) < serverDomainsTTL {
			out[s] = e
		} else {
			stale = append(stale, s)
		}
	}
	c.mu.Unlock()
	if len(stale) == 0 {
		return out
	}

	ctx, cancel := context.WithTimeout(ctx, serverDomainsTimeout)
	defer cancel()
	results := make([]serverDomainsEntry, len(stale))
	var wg sync.WaitGroup
	for i, s := range stale {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = h.fetchServerDomains(ctx, s)
		}()
	}
	wg.Wait()

	c.mu.Lock()
	for i, s := range stale {
		c.entries[s] = results[i]
		out[s] = results[i]
	}
	c.mu.Unlock()
	return out
}

func (h *Handlers) fetchServerDomains(ctx context.Context, server string) serverDomainsEntry {
	client, err := h.sendry.GetClient(server)
	if err != nil {
		return newServerDomainsEntry(nil, err)
	}
	resp, err := client.ListDomains(ctx)
	if err != nil {
		h.logger.Warn("failed to list server domains", "server", server, "error", err)
		return newServerDomainsEntry(nil, err)
	}
	return newServerDomainsEntry(resp.Domains, nil)
}

// deploymentStates computes the domain's state on every server it was
// deployed to, keyed by server name.
func (h *Handlers) deploymentStates(d *models.Domain, snap map[string]serverDomainsEntry) map[string]deploymentState {
	states := make(map[string]deploymentState, len(d.Deployments))
	key := sync.OnceValue(func() *models.DKIMKey {
		if d.DKIMKey != nil || d.DKIMKeyID == "" {
			return d.DKIMKey
		}
		k, _ := h.dkim.GetByID(d.DKIMKeyID)
		return k
	})
	for _, dep := range d.Deployments {
		e, checked := snap[dep.ServerName]
		st := drift.Compare(d, dep, key, drift.Answer{Asked: checked, Domain: e.domains[d.Domain], Err: e.err})
		st.CheckedAt = e.fetchedAt
		states[dep.ServerName] = st
	}
	return states
}

func deployedServers(d *models.Domain) []string {
	servers := make([]string, 0, len(d.Deployments))
	for _, dep := range d.Deployments {
		servers = append(servers, dep.ServerName)
	}
	return servers
}

// driftSummary is one badge per domain in the domain list, however many
// servers it is on: Synced of Total servers match the panel. Badge (colour)
// and Label (i18n key) name the worst server's state, so the badge says why
// the domain is not in sync, not only that it is not.
type driftSummary struct {
	Synced, Total int
	Badge         string
	Label         string
	Servers       []serverState // per server, by name, for the hover details
	NotDeployed   []string      // panel servers the domain is not deployed to
}

type serverState struct {
	Name  string
	State deploymentState
}

// driftRank orders states from fine to worst; ties keep the first seen.
var driftRank = map[string]struct {
	rank         int
	badge, label string
}{
	stateSynced:   {0, "success", "infra.sum.synced"},
	stateUnknown:  {1, "draft", "infra.sum.unknown"},
	stateOutdated: {2, "warning", "infra.sum.outdated"},
	stateDiffers:  {3, "failed", "infra.sum.drifted"},
	stateMissing:  {3, "failed", "infra.sum.drifted"},
	stateFailed:   {4, "failed", "infra.sum.failed"},
}

// summarizeStates builds the list badge. allServers are the servers the
// panel knows; those without a deployment are listed apart and do not count.
func summarizeStates(states map[string]deploymentState, allServers ...string) driftSummary {
	sum := driftSummary{Total: len(states)}
	worst := driftRank[stateSynced]
	for _, s := range states {
		if s.Status == stateSynced {
			sum.Synced++
		}
		if r, ok := driftRank[s.Status]; ok && r.rank > worst.rank {
			worst = r
		}
	}
	sum.Badge, sum.Label = worst.badge, worst.label
	for name, st := range states {
		sum.Servers = append(sum.Servers, serverState{Name: name, State: st})
	}
	slices.SortFunc(sum.Servers, func(a, b serverState) int { return strings.Compare(a.Name, b.Name) })
	for _, name := range allServers {
		if _, ok := states[name]; !ok {
			sum.NotDeployed = append(sum.NotDeployed, name)
		}
	}
	slices.Sort(sum.NotDeployed)
	return sum
}
