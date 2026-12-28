package models

import (
	"fmt"
	"slices"
	"time"
)

// MCPTokenPrefix starts every personal MCP token, so it is not mistaken for
// an API key (sk_).
const MCPTokenPrefix = "smcp_"

// MCP permission groups. A token holds a set of them; the keys are stored as strings.
const (
	MCPPermRead = "read" // view stats, domains, templates, list counters, campaigns

	MCPPermCampaigns       = "campaigns"        // create and edit campaigns, no sending
	MCPPermPilot           = "pilot"            // pilot launch: a real send to at most 10 recipients
	MCPPermJobs            = "jobs"             // pause or cancel any send
	MCPPermLaunch          = "launch"           // full launches, resume, retry, A/B winner: real sends to whole lists
	MCPPermDeleteCampaigns = "delete_campaigns" // delete campaigns that the same user created through MCP

	MCPPermTemplates = "templates"  // edit templates and library blocks, upload images
	MCPPermTestEmail = "test_email" // test email of a template
	// test email to any address, not only the owner and panel users; implies test_email
	MCPPermSendTestAny     = "send_test_any"
	MCPPermDeleteTemplates = "delete_templates" // delete templates that the same user created through MCP
	MCPPermDeleteBlocks    = "delete_blocks"    // delete any library block, after a confirmation

	MCPPermPII         = "pii"               // see addresses in the send history, queue, sandbox and logs, not only counters
	MCPPermRecipView   = "recipients_view"   // see the recipients of the lists and their cards, with addresses
	MCPPermRecip       = "recipients"        // create and rename lists, add and edit recipients, CSV import
	MCPPermRecipRemove = "recipients_remove" // remove recipients from lists and unsubscribe them
	MCPPermDeleteLists = "delete_lists"      // delete recipient lists that the same user created through MCP

	MCPPermInfraView  = "infra_view"  // servers, blacklists, domain cards, DKIM keys (public part), sandbox
	MCPPermInfra      = "infra"       // MTA queue and dead letter queue
	MCPPermInfraWrite = "infra_write" // retry or delete one message of the MTA queue or DLQ, never purge
	MCPPermDomains    = "domains"     // create and set up domains, create DKIM keys, deploy domains to the servers
	MCPPermDNSPublish = "dns_publish" // publish SPF, DKIM and DMARC to the DNS provider: changes real zones

	MCPPermAudit     = "audit_log"        // audit log, read only (admins)
	MCPPermVariables = "global_variables" // global variables, read only (admins)
)

// legacyMCPPermissions maps the groups that were split to the groups that now
// cover the same tools. Tokens issued before the split keep the old keys in the
// database and are expanded when read; new tokens cannot be given an old key.
var legacyMCPPermissions = map[string][]string{
	"send_test":  {MCPPermPilot, MCPPermTestEmail},
	"delete":     {MCPPermDeleteCampaigns, MCPPermDeleteTemplates, MCPPermDeleteLists},
	"admin_read": {MCPPermAudit, MCPPermVariables},
}

// ExpandMCPPermissions replaces the old keys of a stored token with the
// current ones, without duplicates. Other keys are kept as they are.
func ExpandMCPPermissions(stored []string) []string {
	out := make([]string, 0, len(stored))
	for _, p := range stored {
		keys, old := legacyMCPPermissions[p]
		if !old {
			keys = []string{p}
		}
		for _, k := range keys {
			if !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	return out
}

// Sections the permission groups are shown in on the token form. They follow
// the sections of the panel menu.
const (
	MCPSectionGeneral   = "general"
	MCPSectionCampaigns = "campaigns"
	MCPSectionTemplates = "templates"
	MCPSectionAudience  = "audience"
	MCPSectionServers   = "servers"
	MCPSectionAdmin     = "admin"
)

// MCPPermissionDef describes one permission group.
type MCPPermissionDef struct {
	Key string
	// Section is where the form shows the group.
	Section string
	// MinRole is the lowest role that may hold the group: it is the role
	// that may do the same thing in the panel itself.
	MinRole UserRole
	// Always groups are part of every token and cannot be unchecked.
	Always bool
}

// MCPPermissions is the single place that maps permission groups to roles.
// The panel routes (internal/web/server) put only settings, users, API keys,
// tracking settings, global variables and the test-email page behind
// AdminOnly; everything these groups cover (templates, audience, campaigns,
// test sends, runs, recipient addresses, deletes, queue actions) is open to
// the "user" role, so those groups are available to both roles. audit_log
// and global_variables cover admin-only sections, so they need the admin
// role. Raise MinRole to RoleAdmin here when a group starts covering an
// admin-only section. Order is display order: by section, and inside a
// section from the harmless to the dangerous.
var MCPPermissions = []MCPPermissionDef{
	{Key: MCPPermRead, Section: MCPSectionGeneral, MinRole: RoleUser, Always: true},

	{Key: MCPPermCampaigns, Section: MCPSectionCampaigns, MinRole: RoleUser},
	{Key: MCPPermPilot, Section: MCPSectionCampaigns, MinRole: RoleUser},
	{Key: MCPPermJobs, Section: MCPSectionCampaigns, MinRole: RoleUser},
	{Key: MCPPermLaunch, Section: MCPSectionCampaigns, MinRole: RoleUser},
	{Key: MCPPermDeleteCampaigns, Section: MCPSectionCampaigns, MinRole: RoleUser},

	{Key: MCPPermTemplates, Section: MCPSectionTemplates, MinRole: RoleUser},
	{Key: MCPPermTestEmail, Section: MCPSectionTemplates, MinRole: RoleUser},
	{Key: MCPPermSendTestAny, Section: MCPSectionTemplates, MinRole: RoleUser},
	{Key: MCPPermDeleteTemplates, Section: MCPSectionTemplates, MinRole: RoleUser},
	{Key: MCPPermDeleteBlocks, Section: MCPSectionTemplates, MinRole: RoleUser},

	{Key: MCPPermPII, Section: MCPSectionAudience, MinRole: RoleUser},
	{Key: MCPPermRecipView, Section: MCPSectionAudience, MinRole: RoleUser},
	{Key: MCPPermRecip, Section: MCPSectionAudience, MinRole: RoleUser},
	{Key: MCPPermRecipRemove, Section: MCPSectionAudience, MinRole: RoleUser},
	{Key: MCPPermDeleteLists, Section: MCPSectionAudience, MinRole: RoleUser},

	{Key: MCPPermInfraView, Section: MCPSectionServers, MinRole: RoleUser},
	{Key: MCPPermInfra, Section: MCPSectionServers, MinRole: RoleUser},
	{Key: MCPPermInfraWrite, Section: MCPSectionServers, MinRole: RoleUser},
	{Key: MCPPermDomains, Section: MCPSectionServers, MinRole: RoleUser},
	{Key: MCPPermDNSPublish, Section: MCPSectionServers, MinRole: RoleUser},

	{Key: MCPPermAudit, Section: MCPSectionAdmin, MinRole: RoleAdmin},
	{Key: MCPPermVariables, Section: MCPSectionAdmin, MinRole: RoleAdmin},
}

func roleRank(r UserRole) int {
	switch r {
	case RoleAdmin:
		return 2
	case RoleUser:
		return 1
	}
	return 0 // unknown role holds nothing
}

// MCPPermissionDefByKey returns the definition of a group.
func MCPPermissionDefByKey(key string) (MCPPermissionDef, bool) {
	for _, d := range MCPPermissions {
		if d.Key == key {
			return d, true
		}
	}
	return MCPPermissionDef{}, false
}

// MCPPermissionAllowedForRole reports whether a user with the role may hold the group.
func MCPPermissionAllowedForRole(key string, role UserRole) bool {
	d, ok := MCPPermissionDefByKey(key)
	return ok && roleRank(role) >= roleRank(d.MinRole)
}

// MCPPermissionsForRole lists the groups a role may hold, in display order.
func MCPPermissionsForRole(role UserRole) []MCPPermissionDef {
	var out []MCPPermissionDef
	for _, d := range MCPPermissions {
		if roleRank(role) >= roleRank(d.MinRole) {
			out = append(out, d)
		}
	}
	return out
}

// MCPPermissionSection is a part of the token form with its groups.
type MCPPermissionSection struct {
	Key         string
	Permissions []MCPPermissionDef
}

// MCPPermissionSectionsForRole splits the groups a role may hold into the
// sections of the token form; empty sections are left out.
func MCPPermissionSectionsForRole(role UserRole) []MCPPermissionSection {
	var out []MCPPermissionSection
	for _, key := range []string{MCPSectionGeneral, MCPSectionCampaigns, MCPSectionTemplates, MCPSectionAudience, MCPSectionServers, MCPSectionAdmin} {
		sec := MCPPermissionSection{Key: key}
		for _, d := range MCPPermissionsForRole(role) {
			if d.Section == key {
				sec.Permissions = append(sec.Permissions, d)
			}
		}
		if len(sec.Permissions) > 0 {
			out = append(out, sec)
		}
	}
	return out
}

// NormalizeMCPPermissions validates keys, adds the always-on groups and
// test_email when send_test_any is given (the tool belongs to it), drops
// duplicates and returns the keys in display order. It does not look at roles.
func NormalizeMCPPermissions(perms []string) ([]string, error) {
	for _, p := range perms {
		if _, ok := MCPPermissionDefByKey(p); !ok {
			return nil, fmt.Errorf("unknown MCP permission %q", p)
		}
	}
	out := make([]string, 0, len(MCPPermissions))
	for _, d := range MCPPermissions {
		implied := d.Key == MCPPermTestEmail && slices.Contains(perms, MCPPermSendTestAny)
		if d.Always || implied || slices.Contains(perms, d.Key) {
			out = append(out, d.Key)
		}
	}
	return out, nil
}

// MCPPermissionsAllowedForRole is perms narrowed to the groups the role may hold.
func MCPPermissionsAllowedForRole(perms []string, role UserRole) []string {
	out := make([]string, 0, len(perms))
	for _, d := range MCPPermissions {
		if slices.Contains(perms, d.Key) && roleRank(role) >= roleRank(d.MinRole) {
			out = append(out, d.Key)
		}
	}
	return out
}

// MaxActiveMCPTokensPerUser caps the tokens (not revoked, not expired) one user may hold.
const MaxActiveMCPTokensPerUser = 10

// MCPTokenLifetimesDays are the lifetimes a user may choose. 0 means the token never expires.
var MCPTokenLifetimesDays = []int{7, 30, 90, 0}

// MCPToken is a personal token of a user for the MCP server.
type MCPToken struct {
	ID          string     `json:"id"`
	UserID      string     `json:"user_id"`
	Name        string     `json:"name"`
	Hash        string     `json:"-"`      // SHA256 of the token, never expose
	Prefix      string     `json:"prefix"` // first characters, for display
	Permissions []string   `json:"permissions"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"` // nil: never expires
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
}

// Revoked reports whether the token was revoked.
func (t *MCPToken) Revoked() bool { return t.RevokedAt != nil }

// Expired reports whether the token expired at now. A token without expiry never expires.
func (t *MCPToken) Expired(now time.Time) bool {
	return t.ExpiresAt != nil && !now.Before(*t.ExpiresAt)
}

// Active reports whether the token can be used at now (not revoked, not expired).
func (t *MCPToken) Active(now time.Time) bool { return !t.Revoked() && !t.Expired(now) }

// HasPermission reports whether the token itself holds the group (roles are not applied).
func (t *MCPToken) HasPermission(p string) bool { return slices.Contains(t.Permissions, p) }

// MCPTokenWithOwner is a token together with its owner, for the admin list.
type MCPTokenWithOwner struct {
	MCPToken
	OwnerEmail string
	OwnerName  string
}

// MCPTokenCreateResult is returned when a token is created. Token is shown only once.
type MCPTokenCreateResult struct {
	MCPToken
	Token string `json:"token"`
}

// MCPAuth is the result of checking a token: the token, its user and the
// permissions in effect (token permissions narrowed to the user's current role).
type MCPAuth struct {
	Token       *MCPToken
	User        *User
	Permissions []string
}

// Can reports whether the effective permissions include p.
func (a *MCPAuth) Can(p string) bool { return slices.Contains(a.Permissions, p) }
