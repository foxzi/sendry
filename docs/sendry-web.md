# Sendry Web

Web interface for managing Sendry email servers.

## Features

- Template management with versioning
- Recipient list management with CSV/JSON import
- Campaign management with A/B testing support
- Send job management with pause/resume/cancel
- Multi-server support with load balancing strategies
- Server monitoring (queue, DLQ, domains, sandbox)
- OIDC authentication (Authentik, Keycloak, etc.)

## Installation

Sendry Web is included in the sendry package. After installation:

```bash
# Start the service
sudo systemctl enable sendry-web
sudo systemctl start sendry-web
```

## Configuration

Configuration file: `/etc/sendry/web.yaml`

### Basic Configuration

```yaml
server:
  listen_addr: ":8088"
  allowed_ips: []        # IPs/CIDRs allowed to open the panel; empty = all
  # trusted_proxies:     # proxies whose X-Real-IP / X-Forwarded-For are believed
  #   - "127.0.0.0/8"    # default: loopback + private networks
  tls:
    enabled: false
    cert_file: "/etc/sendry/certs/web.crt"
    key_file: "/etc/sendry/certs/web.key"

database:
  path: "/var/lib/sendry-web/app.db"
  sends_max_age_days: 365   # send history, days; 0 = keep forever

logging:
  level: info    # debug, info, warn, error
  format: json   # json, text
```

The client IP for `allowed_ips`, the audit log, API sends and tracking events is taken from `X-Real-IP` / `X-Forwarded-For` only when the direct peer is listed in `trusted_proxies`; otherwise the TCP peer address is used, so these headers cannot be forged to bypass `allowed_ips`. Default when the option is omitted: `127.0.0.0/8`, `::1/128`, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`. An empty list `[]` trusts nobody. See [tracking.md](tracking.md#reader-ip-and-trusted-proxies).

### Authentication

Sendry Web supports two authentication methods:

#### Local Authentication

```yaml
auth:
  local_enabled: true
  session_secret: "your-secret-key-at-least-32-chars"
  session_ttl: 24h
```

Create local users via CLI:

```bash
sendry-web user create --email admin@example.com --password secretpassword
```

#### OIDC Authentication

```yaml
auth:
  local_enabled: false  # can be true for fallback
  session_secret: "your-secret-key-at-least-32-chars"
  session_ttl: 24h

  oidc:
    enabled: true
    provider: "Authentik"  # display name on login page
    client_id: "sendry-web"
    client_secret: "your-client-secret"
    issuer_url: "https://auth.example.com/application/o/sendry-web/"
    redirect_url: "https://panel.example.com/auth/callback"
    scopes:
      - openid
      - profile
      - email
    allowed_groups:  # optional, empty = allow all authenticated users
      - "sendry-admins"
```

### Sendry Servers

Configure connections to Sendry MTA servers:

```yaml
sendry:
  servers:
    - name: "mta-prod-1"
      base_url: "https://mta-1.example.com"
      api_key: "your-api-key"
      env: "prod"
    - name: "mta-stage"
      base_url: "https://mta-stage.example.com"
      api_key: "your-api-key"
      env: "stage"

  multi_send:
    strategy: weighted  # round_robin (default), weighted, first_healthy, domain_affinity
    weights:
      mta-prod-1: 3
      mta-stage: 1
    domain_affinity:    # not implemented yet: the domain_affinity strategy works as round_robin
      "example.com": "mta-prod-1"
    failover:
      enabled: true
      max_retries: 2
```

Strategies: `round_robin` sends to servers in turn, `weighted` follows `weights`, `first_healthy` always uses the first server in the list. `domain_affinity` is not implemented yet: the value is accepted but works as `round_robin` (a warning is logged at startup). The old name `weighted_round_robin` is a deprecated alias of `weighted`. An unknown value is a configuration error.

### Delivery rules

The page Infrastructure → Delivery rules (admins only) sets through which servers mail goes and when it is sent again through another one. The rules of a domain are also shown on its page. They are kept in the panel database and work at once, without a restart.

A rule is for a sender domain (or any) and recipient domains (or all) and is of one of two kinds:

- **Chooses the server** — this mail goes through the chosen servers, for example `icloud.com, me.com, mac.com` → `mx2`. A sender domain or recipient domains must be given, a rule for all mail is refused.
- **Sends again after an error** — after the chosen errors the email is sent once more through another server.

If several rules of a kind fit an email, a rule for its sender domain wins, then a rule for its recipient domain. Rules of different kinds work together. Only one rule of a kind can be for the same sender and recipient domain.

Preferred servers:

- They apply to mail sent through the API and to campaigns. A campaign uses the servers chosen at its launch; the server of each email is picked when the launch is started or scheduled.
- Several servers take turns by the `multi_send` strategy (by its own strategy in a campaign).
- This is a preference. When the sender domain is deployed to none of the servers, the email goes as usual. When a server does not take the email and `failover` is on, the panel tries the other servers of the domain.
- `prefer_server` of an API request wins over a rule. Test emails do not use the rules.
- A recipient domain is matched as a whole, subdomains are listed separately.

Sending again:

- Works for emails sent through the API to one recipient (no CC or BCC) from a domain in the `production` mode. Campaigns are not sent again.
- It starts when the server finally gives up. After a temporary error the server first uses up its own attempts, which can take hours.
- A wrong address and a full mailbox are not among the errors to choose: another server does not help there.
- Each server the domain is deployed to tries once. The page of the email lists the failed attempts.
- For this the panel keeps the ready text of such emails in its database until the delivery is over, for each server 3 days at most. An email accepted before the rule was created is not kept and not sent again.
- If a server got the email but its answer was lost, the email is not sent further: it may have been delivered.
- The failed copy stays in the DLQ of its server. Do not retry it there if the email was delivered through another server, the recipient would get it twice.
- The server that failed still sends its bounce message to the sender address.

## CLI Commands

### Server Management

```bash
# Start server
sendry-web serve -c /etc/sendry/web.yaml

# Validate configuration
sendry-web config validate -c /etc/sendry/web.yaml
```

### User Management

```bash
# Create user
sendry-web user create --email admin@example.com --password secret

# List users
sendry-web user list

# Delete user
sendry-web user delete admin@example.com

# Reset password
sendry-web user reset-password admin@example.com
```

### Database Management

```bash
# Run migrations
sendry-web migrate

# Cleanup old data
sendry-web cleanup --days 30              # clean job items older than 30 days
sendry-web cleanup --days 90 --dry-run    # preview what would be deleted
```

## Web Interface

### Templates

- Create and edit email templates in the block builder
- Version history with diff comparison
- Restoring an earlier version from the version history (saved as a new version)
- Preview with variable substitution

Library blocks are starting points. A block added to an email is copied into the
template, and from then on the two are independent: editing the text, links or HTML of
the block in the email does not change the library, and editing the library block does
not change existing emails.

In the builder:

- clicking a link or an image in the email selects it and opens a small inspector under
  it: the address for a link (its text is edited right in the email); address, upload,
  media library, alt text and the image's link for an image. "Also the other links of
  this block with this address" changes all of them at once. Esc or a click elsewhere
  closes it;
- the "✎ Content" button of a block shows all its images, links and texts as fields;
  "Collapse" hides them. A copy of a block (`❐`) opens with these fields right away —
  that is how the next product card is made;
- the `</>` button of a block opens its HTML;
- the Links tab lists all links of the email grouped by address; changing an address
  changes every link that has it. The address may be a variable: `{{.ProductURL}}`.

### Recipients

- Create recipient lists
- Import from CSV or JSON
- Export to CSV
- Per-recipient variables for personalization
- Status tracking (active, unsubscribed, bounced)
- Address card (click an email in a list or in the recipients of a run): status, other lists with the address, every campaign message to it with opens, clicks and events (the latest 50 events of a message are listed, the count is of all); edit the name, tags and variables; unsubscribe by hand or resubscribe. These actions are written to the audit log
- The search on the Audience page finds lists by name and, from three characters, addresses in all lists

### Campaigns

- Create campaigns with sender settings
- Campaign-level variables
- A/B testing with multiple variants
- Weight-based traffic distribution

### Jobs

- Create send jobs from campaigns
- Schedule for future delivery
- Dry-run mode (test on first N recipients before full send)
- Real-time progress monitoring
- Pause, resume, cancel operations
- Retry failed items
- Delivery errors by type ("Delivery Errors" block on the job page)

#### Delivery error types

The type is not stored: the panel derives it from the MTA error text on every page load
(`internal/web/stats/errors.go`): address does not exist, mailbox full, temporarily unavailable,
domain unreachable, rejected by server, rejected as spam, blocked, temporary technical error
(TLS, timeouts, rate limits, panel/API errors), unknown. **Failed** counts final failures,
**Retrying** counts messages the MTA is still retrying (`deferred`) with their last error.
Each count links to the item list filtered by type (`/jobs/{id}/items?status=…&error_type=…`).

### Send History

Emails sent via the panel API. `queued` means accepted by the MTA, delivery not confirmed yet (including
`deferred` with the last error); `sent` means delivered; `failed` means delivery failed or the MTA could
not be reached. The worker updates `queued` sends by polling the MTA, like job items. Before this change `sent`
meant "accepted by the MTA"; old records are not re-checked. The API response still returns
`"status": "sent"` meaning "accepted". Delivery Errors block and the error type filter work as on the job page.

Sends older than `database.sends_max_age_days` (365 by default, 0 = never) are deleted once a day together with their
opens and clicks. Links in those emails keep working. Campaign mail is not affected.

### Monitoring

- Dashboard with server status overview
- Queue and DLQ management
- Domain configuration view
- Sandbox message inspection

### Tracking and unsubscribes

The panel tracks opens and clicks and accepts unsubscribes. The public paths `/t/o/`, `/t/c/`, `/u/` need no authentication and bypass `server.allowed_ips`.

- Settings: **Settings → Tracking** (proxying domain, defaults).
- Campaign form: "Track opens", "Track clicks", "Add UTM tags".
- Unsubscribed addresses are visible in the address book with the status filter "Unsubscribed". An unsubscribe applies only to the book the campaign was sent to.
- Job page: statistics (Open Rate, CTR, CTOR, unsubscribes) and a "Click map" tab.

Details: [Tracking](tracking.md).

### Panel API

Panel port (8088 by default), API key authentication (`Authorization: Bearer <key>` or `X-API-Key`).

```
POST   /api/v1/send                               # permission: send
POST   /api/v1/send/template                      # permission: send
GET    /api/v1/send/{id}/status                   # permission: send
GET    /api/v1/lists                              # permission: lists
POST   /api/v1/lists/{id}/recipients              # permission: lists
DELETE /api/v1/lists/{id}/recipients/{email}      # permission: lists
GET    /api/v1/lists/{id}/recipients/{email}      # permission: lists
POST   /api/v1/lists/{id}/recipients/{email}/unsubscribe   # permission: lists
POST   /api/v1/lists/{id}/recipients/{email}/resubscribe   # permission: lists
```

Each key has permissions, set in Settings → API keys:

| Permission | Allows |
|------------|--------|
| `send` | Sending email (plain and by template) and checking its status. On by default for a new key |
| `lists` | Reading recipient lists and recipients, adding, removing, unsubscribing and resubscribing recipients. Off by default |

`POST .../unsubscribe` marks the address as unsubscribed in that list only: it stays in the list, campaigns skip it. The answer is `{"email": "...", "status": "unsubscribed", "changed": true}`; a repeated call returns `"changed": false`. `404` if the address is not in the list, `409` (`RECIPIENT_NOT_ACTIVE`) if it has another status such as bounced.

`POST .../resubscribe` makes an unsubscribed address active again and answers `{"email": "...", "status": "active", "changed": true}`; for an address that is already active `"changed": false`. It undoes only an unsubscribe made through the API. If the reader unsubscribed themselves (the link in a message, the button of the mail client) or a panel user unsubscribed the address by hand, the answer is `409` (`NOT_UNSUBSCRIBED_BY_API`): such a subscription is returned only by a person on the address card. `409` (`RECIPIENT_NOT_UNSUBSCRIBED`) for another status such as bounced, `404` if the address is not in the list.

`GET /api/v1/lists/{id}/recipients/{email}` returns the record of the address in the list:

```json
{
  "email": "user@example.com",
  "name": "Ann",
  "status": "unsubscribed",
  "variables": {"city": "Moscow"},
  "tags": ["vip"],
  "created_at": "2026-01-04T00:00:00Z",
  "unsubscribed_at": "2026-02-01T10:00:00Z",
  "unsubscribed_by": "link"
}
```

`unsubscribed_at` and `unsubscribed_by` (`link`, `one_click`, `manual`, `api`) are present only for an unsubscribed address.

A key needs at least one permission. A request outside the key's permissions gets `403` with `"code": "PERMISSION_DENIED"`. Keys created before permissions existed have only `send` (the old values `template` and `status` count as `send`).

Besides the usual message fields (`from`, `to`, `subject`, `html`, `template_id`, `data`, and others), send requests accept optional fields:

| Field | Type | Description |
|-------|------|-------------|
| `from_name` | string | Sender display name shown next to the address. Any characters, encoded automatically. `from` itself must be a bare address |
| `track_opens` | boolean | Insert the open pixel. Default `false` |
| `track_clicks` | boolean | Rewrite links to tracking links. Default `false` |

There is no unsubscribe for API mail. Details and an example: [Tracking](tracking.md).

## Variable Substitution

Templates support dynamic variable substitution using the `{{variable_name}}` syntax.

### Variable Priority

Variables are merged at send time with the following priority (highest to lowest):

1. **Recipient variables** — individual data for each recipient from the list
2. **Campaign variables** — shared values for all recipients in a campaign
3. **Global variables** — server-wide defaults configured in Settings

If the same variable is defined at multiple levels, the higher priority value is used.

### Built-in Variables

The following variables are automatically available:

| Variable | Description |
|----------|-------------|
| `{{email}}` | Recipient's email address |
| `{{name}}` | Recipient's name (if specified in the list) |

### Variables (JSON) Field in Template Editor

When editing a template, the **Variables (JSON)** field serves two purposes:

1. **Documentation** — describes what variables the template expects
2. **Test values** — used when sending test emails via "Test Email" button

Example:

```json
{
  "company_name": "Acme Corp",
  "unsubscribe_link": "https://example.com/unsubscribe",
  "promo_code": "SUMMER2024",
  "order_id": "12345"
}
```

This field does not affect production email sending — it's for documentation and testing only.

### Usage Examples

Template HTML:

```html
<p>Hello, {{name}}!</p>
<p>Your order #{{order_id}} has been shipped.</p>
<p>Use promo code <b>{{promo_code}}</b> for your next purchase.</p>
<p>Contact us at {{support_email}}</p>
<p><a href="{{unsubscribe_link}}">Unsubscribe</a></p>
```

### Global Variables

Configure global variables in **Settings → Global Variables**. These are available in all templates and can be overridden by campaign or recipient variables.

Common use cases:
- Company name and contact info
- Support email addresses
- Social media links
- Unsubscribe URLs
- Legal disclaimers

#### `spf_include`

Special global variable used by **Domains → Recommended records** and by the [`dns-sync` command](dns-sync.md).

- Key: `spf_include`
- Value: SPF domain of your upstream provider without `include:` or `v=spf1`, for example `_spf.mailgun.org` or `spf.sendgrid.net`.

When set, the recommended SPF value becomes `v=spf1 a mx include:<value> ~all`. When not set, it falls back to `v=spf1 a mx ~all`.

## DNS Sync

Sendry Web can compare a domain's current DNS records with the recommended SPF, DKIM and DMARC values and, if needed, create or update them through a DNS provider.

Supported providers: Cloudflare (API Token or legacy Global API Key), Namedot.

```bash
# Plan only (API Token)
sendry-web dns-sync --config /etc/sendry/web.yaml \
  --domain example.com \
  --token "$CLOUDFLARE_API_TOKEN"

# Apply changes (API Token)
sendry-web dns-sync --config /etc/sendry/web.yaml \
  --domain example.com --apply \
  --token "$CLOUDFLARE_API_TOKEN"

# Apply changes with legacy Global API Key
sendry-web dns-sync --config /etc/sendry/web.yaml \
  --domain example.com --apply \
  --email "$CLOUDFLARE_API_EMAIL" \
  --token "$CLOUDFLARE_API_KEY"
```

See the full [DNS Sync guide](dns-sync.md) for flags, output format, and authentication options.

## Security

- Session-based authentication with configurable TTL
- CSRF protection for state parameter in OIDC flow
- Secure cookie settings (HttpOnly, Secure, SameSite)
- Group-based access control with OIDC
- Two roles: `admin` and `user`. The Infrastructure section (servers, queue, domains, DKIM, monitoring), the Administration section and the matching MCP token permissions are for admins only
- API key encryption in database (planned)

## Troubleshooting

### OIDC Login Issues

1. Verify `issuer_url` is accessible from server
2. Check `redirect_url` matches OIDC provider configuration
3. Ensure `client_id` and `client_secret` are correct
4. Check logs for detailed error messages

### Database Issues

```bash
# Check database file permissions
ls -la /var/lib/sendry-web/app.db

# Run migrations manually
sendry-web migrate -c /etc/sendry/web.yaml
```

### Connection to Sendry Servers

1. Verify `base_url` is accessible
2. Check API key is valid
3. Ensure TLS certificates are trusted
