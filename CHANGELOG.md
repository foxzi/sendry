# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- sendry-web: MCP tools to change the infrastructure, with two new rights. "Domains and DKIM": `create_domain`, `update_domain` and `create_dkim_key` change only the panel, `deploy_domain` sends a domain with its key to the named servers and first refuses with a warning of what will change on each of them and a `confirm_code`; it warns when the DKIM record is not in DNS or holds another key. "Publish DNS": `preview_dns_publish` shows the current and the new SPF, DKIM and DMARC, `publish_dns` writes the agreed ones to the zone in namedot and refuses when anything changed since the preview. Deleting domains, keys and records stays in the panel. Tokens issued before do not get these rights
- sendry-web: MCP tools to look at the infrastructure, with the new right "View infrastructure": `list_servers` (state, version, IP addresses, queue and DLQ size, last blacklist check), `check_server_blacklists`, `get_domain` (settings and whether each server has them), `list_dkim_keys` (public part only), `list_sandbox_messages`. They change nothing on the servers
- sendry-web: MCP tools to work with recipients: `list_recipients` (a list with search, status and tag filters, or a search over all lists) and `get_recipient` (the card: lists, name, variables, tags, latest campaign messages) need the right to see addresses; `update_recipient` edits the name, variables and tags of an address, `update_recipient_list` renames a list; `remove_recipients` and `unsubscribe_recipients` (up to 100 addresses) need the new right "Remove and unsubscribe recipients". An address that got campaigns or is not active cannot be removed, and resubscribing stays in the panel
- sendry-web: MCP works with templates of the block builder. `get_template_sections` shows the container and the sections (outline first, HTML by section number), `update_template_section` changes one section by replacing fragments, `set_template_sections` inserts, removes and reorders them, `create_builder_template` makes a template from sections copied from other templates or library blocks, `list_blocks`, `get_block` and `list_media` show the library and the images, `preview_template` takes a draft made of sections. The template keeps its ID, the answer lists variables that appeared or disappeared
- sendry-web: MCP shows single sends as the Sends page does: `list_sends` searches by subject, by address (with the right to see addresses), dates, template, error type, opened and clicked; `get_send` shows one email with its opens and clicked links; `get_send_stats` counts sends and errors by type for a period
- sendry-web: MCP tool `create_block` (template rights) adds a block to the library: a copy of a template section or of another block, or own HTML, with edits. A name that is already taken is refused
- sendry-web: MCP tool `delete_block` with the new right "Delete library blocks": any block of the library, first refused with a warning and a `confirm_code`. Templates keep their copies; the deleted block is kept in the audit log
- sendry-web: MCP tools to upload images (template rights): `upload_media` downloads one from a public web address (never from the panel's own network), `create_upload_link` gives a one-time link for 10 minutes to send a file from the computer with `curl -T`. PNG, JPEG, GIF and WebP up to 10 MB, 60 per hour per user
- sendry-web: MCP tool `update_block` (template rights) edits a library block: fragments of its HTML, name, category and look. Existing templates keep their copies; the change goes to the audit log with the old and new value
- sendry-web: template versions keep the blocks and the container settings, and a version can be restored: "Restore" in the version history and the MCP tool `restore_template_version`. Versions of builder templates saved before this release, except the current one, have no blocks and cannot be restored
- sendry-web: in the preview of publishing DNS records every value can be edited by hand, the highlighting of added and removed terms follows the edits, and a record that is up to date can be edited too; a value with a mistake (a bad SPF term, no DMARC policy, no DKIM key) is refused and nothing is published. The recommended SPF comes in two forms to choose from: with `include:<spf_include>` or with the public IP addresses of the panel's MTA servers. The form with addresses replaces the include, unless the address of some server is unknown (offline, behind NAT, an old MTA version): then the include stays and the servers are named. The DNS check accepts either form
- sendry-web: the audit log tells what was changed: edits of campaigns (settings and template versions), templates, blocks, global variables, users, SMTP servers and the tracking address are recorded with the value before and after. The page shows the name of the object with a link to it, readable labels instead of raw JSON, a link to compare template versions, and the whole entry as JSON on click, where a changed field is two highlighted lines, the value before and after. Values of variables that look like secrets are not recorded, nor are the campaign variable values changed through MCP; for recipients only the names of the changed fields are. Entries made before this change keep what they had
- MTA API: `GET /api/v1/server` returns the hostname and the outgoing IPv4/IPv6 addresses, as the OS routes them. sendry-web shows them on the server list and the server page (asked once in 10 minutes), a private address is marked as behind NAT
- sendry-web: address card: clicking an email in a recipient list or in the recipients of a launch opens the address with its status, the other lists it is in and every campaign message sent to it with sent / opened / clicked and its events (the latest 50 per message, with the count of all). The name, tags and variables are edited in one form; an active address can be unsubscribed by hand (source `manual`) and an unsubscribed one resubscribed. Edits, unsubscribes and resubscribes go to the audit log
- sendry-web: segment a recipient list for one launch: on the "To" step of the launch form, up to 20 conditions joined by "all" or "any" on the date added, opens, clicks and received messages, tags, variables and the address. The number of matching active recipients is counted while editing, tags and variable names of the list are suggested. The segment is stored with the launch (`send_jobs.segment`), shown on the campaign and launch pages and kept when a scheduled launch is changed; a launch whose segment matches nobody is refused. Lists in the form scroll in their own box and get a search field when there are more than five
- sendry-web: the search on the Audience page also finds addresses in all lists, from three characters
- sendry-web: recipient API (permission `lists`): `GET /api/v1/lists/{id}/recipients/{email}` returns the record of the address; `POST /api/v1/lists/{id}/recipients/{email}/unsubscribe` unsubscribes it in that list; `POST .../resubscribe` undoes only an unsubscribe made through the API (`409 NOT_UNSUBSCRIBED_BY_API` for one made by the reader or by hand in the panel)
- sendry-web: publishing SPF, DKIM and DMARC to namedot from the domain page: when the domain's zone is in the configured namedot account, the DNS check shows the state of each record there and "Choose records and publish" opens a preview with the resulting values (added terms highlighted, removed ones struck through) and a tick per record. An existing SPF record is kept and only gets the missing recommended terms; a DKIM record is compared by its public key, and another key under the same selector or the domain's own DMARC policy is replaced only when ticked; several TXT records under the DKIM selector or several SPF records on the name are reported with a note on the page and left alone. A record that changed after the preview was opened is not published. The result is shown on the page and each change is logged with the old and new value
- sendry-web: the domain DNS check shows the domain's name servers (NS, from the parent zone for a subdomain without its own) and whether its zone is in the Cloudflare and namedot accounts set in the new `dns_providers` section of `web.yaml` (or `CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_API_EMAIL` + `CLOUDFLARE_API_KEY`, `NAMEDOT_API_URL`, `NAMEDOT_API_TOKEN`)
- sendry-web: recipient list API with the existing API keys: `GET /api/v1/lists` (lists with live counts), `POST /api/v1/lists/{id}/recipients` (up to 1000 addresses in one transaction; invalid ones reported, duplicates collapsed, existing active ones updated only with `update_existing`, unsubscribed addresses never reactivated), `DELETE /api/v1/lists/{id}/recipients/{email}` (not for unsubscribed ones); every change goes to the audit log
- sendry-web: template preheader (the preview line after the subject): supports variables, kept in versions, export/import and deployed templates, frozen with the subject at job start, inserted as a hidden block after `<body>`
- sendry-web: Copy button on the campaign page creates a campaign with the same settings and variants, named with a "(copy)" suffix; launches, schedule and stats are not copied
- sendry-web: "Add to panel" on a server domain page and list creates the panel domain from the server settings and records it as deployed there; without a matching DKIM key (same domain and selector) the domain is added with DKIM on and no key, and its card warns to link one

### Changed
- sendry-web: the page switch of the audit log stays at the bottom of the window while the table scrolls
- sendry-web: in the domain list the whole row opens the domain; the "View" button is gone
- sendry-web: the domain page is laid out anew: the top line says whether the servers work by the current settings and what to do if not, what is in DNS now (after the check) and the recommended records to copy are two separate blocks. The config hash is no longer shown
- sendry-web: the forms that create and edit a domain are laid out anew: who gets the emails is a choice of four explained modes, DKIM warns about a missing key and a key of another domain, and the save bar tells what to do next. The limits and the default sender carry a note that the mail server does not apply them yet
- sendry-web: the rights of an MCP token are grouped by the sections of the panel: General, Campaigns, Templates, Audience, Infrastructure, Administration. Three rights are split: deleting is separate for campaigns, templates and lists, the pilot launch is separate from test emails, the audit log from global variables. Tokens issued before keep the access they had
- sendry-web: MCP `update_template` changes the subject, preheader, name, folder and description of builder templates. A change of the content of a template that was ever sent through the API is refused first with a warning and a `confirm_code`, like one that reaches a scheduled launch
- sendry-web: the MCP request limit is 120 per minute instead of 60
- sendry-web: MCP job tools follow one rule: they work on any launch, as the panel does, and whatever sends mail, cancels a launch or changes a recipient list needs the person's explicit yes. `cancel_job` also cancels full and scheduled launches; the `summary_digest` and `expected_*` inputs of the launch and job tools are gone; `update_campaign` is no longer refused while a launch is scheduled and says which launches it affects. A launch or pilot is refused when the sender domain is not in the panel, and warns when it is not in production mode. Pilot warnings compare the email that was sent with the one to be sent
- sendry-web: adding an address that is already in the list (by hand, import or API) with an empty name, variables or tags keeps the stored ones instead of erasing them; a CSV import without those columns no longer wipes what was set on the address card
- sendry-web: an unsubscribed recipient cannot be deleted from the panel either (`409`), since an import would add the address back as active; deleting a recipient goes to the audit log
- sendry-web: the tag filter of a list matches the whole tag exactly instead of a substring
- sendry-web: the panel domain list and the DKIM key lists (panel page and the per-server page) show the newest first, by creation time, instead of by name; the domain and key selects in forms keep their order
- sendry-web: icon buttons in tables (campaigns, recipient lists, API keys) show their name at once on hover and on keyboard focus instead of the browser's delayed tooltip
- sendry-web: the explanation on the error page when a list, recipient or template cannot be deleted (campaigns were sent, the recipient is unsubscribed, variants use the template) is translated to the UI language instead of always being in English
- sendry-web: the Audience page shows the actions of a recipient list as icons (import, edit) and adds a delete icon; deleting asks for confirmation, as on the list page
- sendry-web: `dns-sync` adds the missing recommended terms to an existing SPF record instead of overwriting it, treats a DKIM record with the same public key as up to date and skips a DKIM selector that holds several TXT records
- sendry-web: the domain DNS check runs in the panel instead of on the first MTA in the list, so it works with all servers down; SPF, DKIM and DMARC records that differ from the recommended values (the ones `dns-sync` publishes) are warnings, not OK; an SPF record that has every recommended term and a DKIM record with the same public key count as matching
- sendry-web: domain deployment state is checked against the servers: each server domain list is fetched in one API call and cached for a minute; per server a domain is in sync, outdated, not on server, differing (with the differing settings), failed or not checked. Sync redeploys outdated, missing and differing domains. The domain list shows one icon with the number of servers, the domain card shows the state per server with "Check now"
- sendry-web: server domain pages are titled with the server name, use the same layout as the panel domain card and show whether the panel manages the domain
- sendry-web: static files are served with a content ETag and `Cache-Control: no-cache` (repeat loads get 304); the page is hidden until translation is applied, so non-English users no longer see an English flash; the UI language is remembered in a cookie
- sendry-web: errors on a page load (not found, admin only, failed action) show the panel's error page with the menu, a short explanation, Back and Go to overview; requests from scripts still get the plain text message
- sendry-web: the Russian UI says «Недоставленные (DLQ)» instead of «DLQ»
- sendry-web: a DKIM key is uploaded to a server only when a domain that uses it is deployed there. Creating a key no longer offers servers, and the key page has no Deploy buttons: instead of a per-server status (a panel record that was never checked against the server) it links to the domain, whose card shows the real state. The key lists lose the deployment column, and the button that removed a key from one server is gone; deleting a key still removes it from the servers. Before, uploading a key rewrote the domain on the server with only its mode and DKIM (rate limits, redirect and BCC were dropped) and switched signing to the new selector before its DNS record existed
- sendry-web: a DKIM key opened from a server page goes to the panel's key page, which lists every server with its deployment state; the separate per-server key page is removed (`/servers/{server}/dkim/{id}` redirects to `/dkim/{id}`)
- sendry-web: the button on a running launch page says "Stop run" and its confirmation explains that messages already handed to the server will still be delivered; a scheduled launch keeps "Cancel launch"
- sendry-web: the dashboard shows sent / total next to the progress bar of a launch; the activity charts draw straight lines between points instead of smoothed curves
- sendry-web: block page and block form: the appearance inputs (radius, padding, background) line up in one row, the details table has left-aligned labels

### Removed
- sendry-web: template deploy to MTA servers (the "Deployment Status" card on the template page, `POST /templates/{id}/deploy` and the `template_deployments` table). Campaigns and test emails render templates in the panel; the MTA templates API stays
- MTA API: `GET /api/v1/dns/check/{domain}`; domain records are checked by the panel. IP checks (`/api/v1/ip/check/{ip}`, `/api/v1/ip/dnsbls`) stay
- sendry-web: the per-server DNS check page (`/servers/{server}/dns-check`); the domain page has the same check
- sendry-web: the per-server IP check page (`/servers/{server}/ip-check`); the server page checks its own outgoing IPv4 in DNSBL with one button and keeps the last result with its time (`dnsbl_checks`)

### Security
- sendry-web: API keys have permissions: `send` (send email and check its status) and `lists` (recipient list API). A new key gets `send` by default, `lists` is off; a key cannot be saved without a permission; existing keys keep only `send` (old `template` and `status` values count as `send`). Before, any active key could read and change every recipient list. Requests outside the key's permissions get `403 PERMISSION_DENIED`
- MTA API: addresses in send and template-send requests must have one `@` and no spaces, brackets or quotes; a quoted local part like `"x> NOTIFY=SUCCESS"@example.com` was unquoted by `net/mail` and smuggled SMTP parameters into MAIL FROM / RCPT TO

### Fixed
- sendry-web: the DKIM selector of a domain is always that of its key and is no longer asked for in the domain form. It could differ, and then the panel published the key in DNS under a name the servers do not sign with
- sendry-web: the styles of the blocks (mobile layout and font sizes) are put in the `<head>` of the email instead of the body, where Gmail ignores them; identical ones are kept once. All builder templates are assembled again once at the first start after the update, each gets a new version
- MTA API, sendry-web SMTP servers: text and HTML of a message are sent in base64. Before, a line over 998 bytes was split by mail servers on the way, sometimes inside a non-Latin letter, and the whole email was shown as garbage. `MIME-Version`, `Content-Type` and `Content-Transfer-Encoding` given in `headers` are ignored, since the message has its own
- MTA API: `GET /api/v1/sandbox/messages/{id}` returns the decoded text and HTML of multipart, base64 and quoted-printable messages in `body` and `html` instead of the raw source
- sendry-web: variables that stand only in a condition (`{{if eq .PaymentState "paid"}}`, `{{if not .X}}`, `{{else if .Y}}`) are listed by MCP `get_template` and get a sample value in previews and test emails; the values a variable is compared with are listed too, and `preview_template` names the variables it filled with sample values
- sendry-web: the text version of a builder template no longer starts with `{{.Subject}}` and `96` from the head of the HTML; saved templates get it at the next save
- sendry-web: radio buttons in forms no longer stretch and wrap their labels, and have no oval on click
- sendry-web: MCP `preview_template` uses the global variables; list tools refuse an unknown status, kind or mode instead of returning an empty list
- sendry-web: a recipient with an empty or NULL status (older data) emptied the list table and failed the launch with 500; such recipients are active, and a startup migration writes the status down
- sendry-web: a launch form refused for the list, segment or servers came back without the pilot and the schedule time, so the next submit could send a scheduled launch at once
- sendry-web: a message of a cancelled launch that was never sent is shown as cancelled, not pending
- sendry-web: the column header of the DNS publishing table said "DNS Record" instead of "Record" (a duplicate translation key)
- sendry-web, namedot: a TXT value stored as several quoted strings (a long SPF or DKIM record) was read with the quotes between the strings as part of the value, so adding terms to such an SPF record wrote it back with literal quotes inside; the strings are now joined into one value
- sendry-web `dns-sync`: a domain without SPF but with another TXT record at the apex (e.g. `google-site-verification`) had that record overwritten with SPF; now SPF is added next to it. With namedot an update replaced every TXT value at the name and a create on a name that already had TXT values made a second RRSet; now only the one value changes
- sendry-web: the server key page offered to deploy a DKIM key to servers that already had it and did not list the current server
- sendry-web: DELETE `/api/v1/lists/{id}/recipients/{email}` missed an address with a literal `%` in the local part (the path was unescaped twice)
- sendry-web: the campaign test send rendered without the preheader; sample variables of the template page and test page include variables used only in the preheader
- sendry-web: syncing a domain added with "Add to panel" whose DKIM key the panel does not have no longer deploys it without DKIM (the MTA would stop signing); the deployment is marked failed until a key is linked
- MTA: a domain with DKIM enabled whose key file is missing or unreadable (for example the key was deleted through the API while the domain still pointed at it) no longer keeps the MTA from starting; the error is logged and mail for that domain is sent unsigned until the key is restored
- Domain rate limits deployed from the panel never reached the MTA: the MTA expected `MessagesPerHour` instead of the documented `rate_limit.messages_per_hour`. **Upgrade note**: until every MTA is upgraded the panel writes and reads both spellings, so it keeps working with 0.4.x–0.7.x MTAs

## [0.7.0] - 2026-10-26

### Added
- sendry-web: a scheduled launch can be changed: `POST /jobs/{id}/schedule` (same form as the send, only in status `scheduled`) updates the list, servers, strategy and time and rebuilds the items in one transaction; an empty time starts it now. The campaign page shows a card per scheduled launch (time in the browser's time zone) with Change and Cancel; `POST /jobs/{id}/cancel` accepts a `return` path under `/campaigns/`; the worker starts a scheduled job only if it is still scheduled and due

### Changed
- **Upgrade note (breaking, API)**, sendry-web: the per-API-key `track_opens`/`track_clicks` flags and the global opens/clicks defaults of Settings → Tracking (v0.6.0) are removed, the migration drops them. `POST /api/v1/send` and `/api/v1/send/template` track opens or clicks only when the request has `"track_opens": true` / `"track_clicks": true`; clients that relied on the key defaults silently stop being tracked. Before upgrading, find such keys with `SELECT id, name FROM api_keys WHERE track_opens = 1 OR track_clicks = 1`
- sendry-web: without a public address (`server.public_url` or Settings → Tracking) campaign jobs are no longer held: mail is sent without the unsubscribe link, `List-Unsubscribe` headers and open/click tracking (replaces the upgrade note above). The campaign, send and job pages warn about it, the worker logs a warning once per job. Gmail and Yahoo require one-click unsubscribe from bulk senders, so set the address before sending to large lists
- sendry-web: engagement rates (Open Rate, CTR, unsubscribe %) are counted over sent messages, handed over to the recipient's server; the "Delivered" row, which also counted messages still waiting in the MTA queue, is replaced by "Sent" and matches the run progress. The "Queued" and "Sent" statuses of a run have hints on what they mean
- sendry-web: campaigns are created, edited and sent on one page of rows (sender, content, variables, tracking, name); the old edit, variables and variants pages redirect to the campaign page, campaign tags are no longer shown or saved
- sendry-web: a campaign is sent from its own launch page `GET /campaigns/{id}/launch` instead of a separate send page or a dialog (`GET /campaigns/{id}/send` redirects there). The steps go To → When → Check, and the check step ends with one button naming the action ("Send to N recipients" / "Schedule for <date>"); after it you land on the campaign page, where the launch is listed. The new campaign page only builds the letter and ends with "Save" and "Save and send…" (the latter opens the launch page); `POST /campaigns` no longer starts a send. `GET /campaigns/{id}/launch?job={id}` opens a scheduled launch of the campaign with its list, servers and time filled in and posts to `POST /jobs/{id}/schedule`
- sendry-web: a sidebar replaces the top menu; pages are grouped by task (campaigns, templates, infrastructure, settings) with queue counters inline, the dashboard is an overview with recent launches, badges are soft tinted pills and data tables scroll inside their card
- sendry-web: filters, Clear and pagination on list pages reload only the list (`[data-partial]` region) and keep the URL in history, instead of reloading the page and jumping to the top

### Security
- sendry-web: template, block and builder previews render in sandboxed iframes, and block HTML on the builder canvas is stripped of scripts, event handlers and `javascript:` links: a template or block saved by any user ran its scripts in the panel of whoever opened it (an admin included)
- sendry-web: `/uploads/` is served with a sandbox CSP (an uploaded SVG could run scripts on the panel origin) and without directory listings
- sendry-web: state-changing requests of the panel are rejected unless the browser marks them same-origin (`Sec-Fetch-Site`, or `Origin` for older browsers); the `SameSite=Lax` session cookie alone let sibling subdomains post on behalf of a signed-in user
- sendry-web: every response carries `X-Frame-Options: SAMEORIGIN`, `X-Content-Type-Options: nosniff` and `Referrer-Policy: same-origin`
- sendry-web: test emails sent from the campaign page are written to the audit log

### Fixed
- sendry-web: a campaign can no longer be sent to a list with no active recipients (the empty run showed up as completed); such lists cannot be picked on the send step
- sendry-web: a launch form the server rejects (list emptied meanwhile, invalid time, pilot over 100) comes back as the launch page with the message and the choices kept, instead of a bare error; the pilot limit of 100 is checked on the server too
- sendry-web: the open tracking snapshot of a scheduled launch follows the campaign setting until it starts (changed on the campaign page or by editing the launch), so the open rate matches the pixel actually sent; editing a pilot launch shows its fixed pilot size in the summary
- sendry-web: the date in an automatic campaign name is the browser's, as shown on the page, not the server's
- sendry-web: searches ignore letter case in any alphabet ("демо" finds "Демо") and match `%` and `_` literally
- sendry-web: a search with no results says so instead of "no campaigns yet"; the campaign wizard and an open campaign row ask before leaving with unsaved input
- sendry-web: a completed run with failed emails is marked "completed with errors"; the readiness check, the tracking settings and the campaign banner agree on what happens without a proxying domain

## [0.6.0] - 2026-10-23

### Added
- sendry-web: open, click and unsubscribe tracking (the MTA is unchanged). Public endpoints `GET /t/o/{token}.gif`, `GET /t/c/{token}`, `GET /u/{token}`, `POST /u/{token}` (button and RFC 8058 one-click) with HMAC-signed tokens, no auth, bypassing `server.allowed_ips`
- sendry-web: Settings → Tracking (proxying domain, opens/clicks defaults), stored in the DB
- sendry-web: campaign options track opens, track clicks, add UTM tags; API key flags `track_opens`/`track_clicks` and the same request fields on `POST /api/v1/send` and `/api/v1/send/template`
- sendry-web: `List-Unsubscribe` / `List-Unsubscribe-Post` headers and `{{unsubscribe_url}}` variable for campaign mail, per-address-book unsubscribe (recipient status `unsubscribed` in the job's book only; `unsubscribes` is a per-(list, email) journal), unsubscribed addresses are visible in the address book with the status filter "Unsubscribed", unsubscribed recipients of the book skipped at job start and counted on the job
- sendry-web: job and campaign statistics (Open Rate, CTR, CTOR, unsubscribes), per-recipient open/click columns, click map with per-variant snapshots, machine event filtering (`is_machine`)
- Docs `docs/tracking.md` / `docs/tracking.ru.md` including an nginx example for a separate tracking domain

### Changed
- sendry-web: `server.trusted_proxies` defaults to loopback and private networks (`127.0.0.0/8`, `::1/128`, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`) so a proxy in front of a Docker container keeps working; set the list explicitly if untrusted hosts of a private network can reach the panel directly
- sendry-web: `sendry.multi_send.strategy` is validated at startup: `round_robin`, `weighted`, `first_healthy`; `weighted_round_robin` (the name the docs used) is accepted as a deprecated alias of `weighted` and now really uses `weights` (before it silently fell back to `round_robin`); `domain_affinity` is accepted but not implemented yet and falls back to `round_robin` with a warning; any other value is a config error
- `make build-web-linux` / `build-web-linux-arm64` build a static binary on `golang:1.24-alpine` (musl), the same way as the release workflow
- go.mod: `go-oidc`, `oauth2`, `go-sqlite3`, `x/term`, `client_model` listed as direct dependencies (`go mod tidy`)
- **Upgrade note**, sendry-web: campaign mail needs a public address for the unsubscribe link (`server.public_url` or Settings → Tracking → proxying domain). Without it new campaigns cannot be started, and jobs already running or scheduled hold their emails until it is set (the job page says so). Check `server.public_url` before upgrading
- **Upgrade note**, sendry-web: the database migration lower-cases recipient emails (ASCII letters) and merges addresses that differ only in case within one list into one recipient (an unsubscribed duplicate wins; name and variables of the removed duplicate are lost). Back up the database before upgrading
- sendry-web: foreign keys are enforced on every database connection. A recipient list, recipient, campaign variant or template that a campaign job used cannot be deleted any more (409 with an explanation); delete the campaign first, or set a recipient to unsubscribed
- sendry-web: retrying failed job items re-reads the template of a variant that has not sent anything yet, so a fixed template is used; variants that sent mail keep the template frozen at job start
- sendry-web: the open rate of a job uses the campaign's open tracking at job start, not the current setting
- sendry-web: resubscribing removes the address from the unsubscribe statistics of past jobs
- sendry-web: only success messages hide after 5 seconds; warnings and errors (`alert-danger` too) stay, and so does the one-time display of a new API key
- MTA: the `path` label of `sendry_api_requests_total` / `sendry_api_request_duration_seconds` is `unmatched` for requests that match no route (scanners added a series per probed URL, kept forever since counters are persisted)

### Fixed
- Security: sendry-web `server.allowed_ips` could be bypassed by sending a forged `X-Forwarded-For` / `X-Real-IP` header; the panel IP filter and the audit log IP now honour these headers only from `server.trusted_proxies`. The right-most untrusted `X-Forwarded-For` address wins and `X-Real-IP` is used only without `X-Forwarded-For`, since Caddy passes a client-supplied `X-Real-IP` through; the ansible Caddyfile and `docs/caddy-sendry-web.md` also overwrite `X-Real-IP`
- Security: MTA `api.allowed_ips` and `metrics.allowed_ips` could be bypassed with a forged `X-Forwarded-For` / `X-Real-IP` header from any address; these headers now count only from loopback (a reverse proxy on the same host)
- sendry-web: tracking events were lost under concurrent requests (`database is locked`): transactions now take the SQLite write lock at start (`_txlock=immediate`)
- sendry-web: RFC 8058 one-click unsubscribe with a `multipart/form-data` body answered success without unsubscribing
- sendry-web: unsubscribe links in mail already sent stopped working after the campaign was deleted or old job items were cleaned up; the token now names the recipient
- sendry-web: an invalid schedule time started the campaign immediately; it is now an error
- sendry-web: Outlook conditional comments (`<!--[if mso]>`) were removed from rendered templates, losing bulletproof buttons; they are kept now and their links tracked
- sendry-web: tracking left links that do not parse as a URL (`50%off`) untouched instead of turning them into a 404 redirect; an unquoted `href` ending in `/` lost the slash; `<a` inside attribute values, `<textarea>`, `<title>` and after `<!-->` was mistaken for a link
- sendry-web: a machine click no longer hides a human click from the same IP within 30 seconds; resume and retry keep the job's first start time
- sendry-web: missing translations on Settings → Tracking
- Metrics persistence: counters incremented by the MTA (messages, SMTP connections/auth, rate limits, API requests/errors) were never written to BoltDB, so they reset on restart despite `docs/metrics.md`; they are now persisted and restored
- `sendry_smtp_tls_connections_total` is now incremented when an SMTP session runs over TLS (STARTTLS or implicit TLS)
- sendry-web: expired sessions are purged from the database every hour; session expiry is compared in the same time zone as it is stored
- sendry-web: `weighted` strategy no longer panics when all weights are zero
- sendry-web: broken links on the API keys page (`/settings/domains` → `/domains`) and the domain form (`/settings/dkim/new` → `/dkim/new`)
- Docs: `POST /api/v1/dkim/upload` documented; `analytics.md` points to the tracking docs; `domains.<d>.tls`, `default_from`, `recipients_per_message` and `domain_affinity` marked as not implemented yet

### Removed
- sendry-web: unused htmx script (loaded from unpkg on every page), the timezone selector in Settings (it only affected elements that no page renders), unused route `POST /domains/import`, the unrouted `ServerDomains` handler with its `server_domains.html` template, dead builder JS and CSS
- Unused Go code: unreachable functions and types reported by `deadcode`/`staticcheck` (sendry-web MTA client methods for templates, sandbox, DKIM generate/verify and DNSBL list; `queue.DeliveryAttempt`; `api.NewServer`, `smtp.NewServer`, `metrics.NewServer`, etc.)

## [0.5.0] - 2026-10-21

### Added
- sendry-web: delivery error types (address not found, mailbox full, temporarily unavailable, domain unreachable, rejected, spam, blocked, technical, unknown) on the job page and Send History, each count links to the filtered item list (`?error_type=`)
- sendry-web: API sends are tracked until delivery: an accepted send is `queued`, the worker polls the MTA and moves it to sent or failed, keeping the last error while the MTA retries; Send History has a Queued card and an error type filter

### Fixed
- MTA: when the STARTTLS handshake fails (e.g. an MX with an expired certificate), the client reconnects to the same MX and delivers without TLS instead of deferring the message until the DLQ
- sendry-web: deferred/sending MTA statuses map to queued and keep the last error; queued items are polled round-robin instead of always the oldest 20, which stalled status updates behind deferred messages
- sendry-web: the footer shows the current year

## [0.4.22] - 2026-10-20

### Fixed
- MTA API: the SMTP envelope (MAIL FROM / RCPT TO) carries bare addresses only; `"Name <addr>"` from the panel campaigns was rejected by remote servers (555/501) and every campaign item failed. Display names in From/To/Cc and Subject are RFC 2047 encoded, `/api/v1/send/template` validates the from address

## [0.4.21] - 2026-10-20

### Added
- GitHub Actions workflow `Release (button)`: computes the next semver from the latest tag and tags HEAD of main (patch/minor/major)
- GitHub Actions workflow `Deploy`: rolls out a released version to production servers over SSH with Ansible (all/mta/panel)
- Ansible playbook `playbooks/upgrade.yml`: upgrades the deb package only, backs up the panel SQLite database, restarts active services and checks `/health`
- Production inventory `ansible/inventory/prod.yml` and docs `docs/deploy.md` / `docs/deploy.ru.md`

### Changed
- `release.yml` can be started on an existing tag via `workflow_dispatch` (used by `Release (button)`, since tags pushed with `GITHUB_TOKEN` do not trigger it)

### Fixed
- Package upgrades no longer leave `sendry` disabled at boot (the prerm script stopped and disabled the service on upgrade); `upgrade.yml` re-enables services that were enabled before
- MTA `/health` reports the real build version instead of the hardcoded `0.3.2`; the panel server page shows real status, version and uptime, the server list shows the version
- sendry-web: list tables stay inside their cards (API keys, templates), filter inputs no longer stretch to full width

## [0.4.20] - 2026-09-09

### Fixed
- API keys page: `.btn-warning`/`.btn-success` now use dark labels and domain badges a darker primary background to meet WCAG 4.5:1 contrast
- API keys page: domain disclosure button now exposes `aria-expanded` and a descriptive `aria-label` for screen readers

## [0.4.19] - 2026-07-13

### Fixed
- Email builder: `replaceTextVars` now supports dotted placeholder paths (e.g. `{{.User.Email}}`) and optional whitespace inside braces, so nested template variables are wrapped as styled placeholders in the preview instead of leaking raw template syntax
- Email builder: `enableInlineEdit` skips nodes whose ancestor is already `contenteditable`, preventing nested edit zones (e.g. `<a>` inside `<td>`) that broke source-index mapping in `saveInlineEdit`
- Email builder: initial `render()` is deferred until `DOMContentLoaded` in template/block views so `SendryPreview` helper is loaded before first use (avoids race with layout scripts)
- Email builder: `replaceHrefVars` now requires a whitespace boundary so it no longer rewrites `data-href` or `xlink:href` attributes

### Changed
- Extract duplicated dark-mode strip regex from email builder preview views into shared `preview-utils.js` helper

### Added
- Unit test `TestStripDarkModeCSS` covering wrapper removal, custom dark-mode preservation, and no-op cases

## [0.4.18] - 2026-05-12

### Added
- Documentation: `docs/analytics.md` and `docs/analytics.ru.md` describing why current telemetry is monitoring, not analytics, and proposing a dedicated `sendry-analytics` service with event log, open/click tracking, VERP bounce handler, and a SQLite-to-ClickHouse migration path
- Documentation: `docs/scaling.md` and `docs/scaling.ru.md` describing bottlenecks for large mailings and a staged plan to scale (batch API, webhook events, SMTP connection reuse, optional `sendry-dispatcher`, optional broker)
- API: `POST /api/v1/send/batch` accepts up to 1000 messages per request, validates each independently, and enqueues valid ones in a single BoltDB transaction (reduces write-lock contention on large mailings)
- Tests: batch API handler (accepted/rejected/mixed/empty/too-large)
- Queue: `BoltStorage.EnqueueBatch` atomically enqueues a slice of messages in one transaction
- Tests: `EnqueueBatch` happy/empty paths
- Ansible: `sendry_web_public_upload_url` renders `server.public_upload_url` in generated `web.yaml`
- Ansible: `sendry_caddy_uploads_enabled` adds a `/uploads/*` file server to the main panel site
- Ansible: `sendry_caddy_uploads_hosts` adds dedicated Caddy sites that serve `/uploads/*` only (supports custom scheme/port via verbatim address)
- Ansible: `caddy` system user is added to the sendry group when the web panel is enabled so it can read the uploads directory
- Tests: additional `dnssync` plan cases — DKIM skipped on empty `DNSRecord`, default selector `mail`, and quoted/whitespace-equivalent values treated as noop
- Unit test `TestStripDarkModeCSS` covering wrapper removal, custom dark-mode preservation, and no-op cases

### Changed
- Extract duplicated dark-mode strip regex from email builder preview views into shared `preview-utils.js` helper

### Fixed
- Email builder preview: `replaceHrefVars` now requires a whitespace boundary so it no longer rewrites `data-href` or `xlink:href` attributes
- Email builder preview: defer initial render until DOMContentLoaded so `SendryPreview` helper is loaded before use (avoids race with layout scripts)

## [0.4.17] - 2026-04-17

### Added
- Sendry Web CLI: `sendry-web dns-sync` command to compare current DNS with recommended SPF/DKIM/DMARC records and create/update them via DNS provider API
- DNS provider abstraction with Cloudflare implementation (token via `--token` or `CLOUDFLARE_API_TOKEN`)
- Cloudflare legacy Global API Key support via `--email`/`--token` (or `CLOUDFLARE_API_EMAIL`/`CLOUDFLARE_API_KEY`) with `--auth auto|token|global`
- Namedot DNS provider (github.com/foxzi/namedot) via `--provider namedot`, `--namedot-url`/`NAMEDOT_API_URL`, `--token`/`NAMEDOT_API_TOKEN`
- Sendry Web: `server.public_upload_url` config option to serve `/uploads/` links in outgoing email HTML from a dedicated host (e.g. CDN) separate from `public_url`; `/static/` continues to use `public_url`
- Tests: DNS sync plan/apply logic, SPF include handling, Cloudflare auth headers, Namedot zone/rrset operations, asset URL rewriting with separate upload host
- Documentation: `docs/dns-sync.md` and `docs/dns-sync.ru.md`
- Documentation: `docs/nginx-sendry-web.md`, `docs/nginx-sendry-web.ru.md`, `docs/caddy-sendry-web.md`, `docs/caddy-sendry-web.ru.md` with examples for single and separate-upload-domain setups

### Changed
- Documentation: `sendry-web.md` and `sendry-web.ru.md` describe `spf_include` global variable, link to `dns-sync` guide, and show both Cloudflare API Token and Global API Key examples
- Documentation: `README.md` and `docs/README.ru.md` link to Sendry Web and DNS sync guides
- Documentation: updated example versions to `0.4.17` in `README.md`, `docs/README.ru.md`, `docs/quickstart.md`, `docs/quickstart.ru.md`, `docs/docker.md`, and `docs/docker.ru.md`

## [0.4.15] - 2026-04-16

### Added
- Sendry Web: Recommended DNS SPF value in domain settings now supports global variable `spf_include` and renders `include:<value>` when configured
- Tests: SPF recommended DNS records in CentralDomainsView for both base value and value with `spf_include`

### Fixed
- Release workflow: add actions:write permission for workflow_dispatch trigger

## [0.4.14] - 2026-04-16

### Added
- CC and BCC address validation in template send endpoint
- Tests for CC/BCC functionality (envelope recipients, header presence, invalid addresses)

### Fixed
- Release workflow now explicitly triggers package publishing to avoid missed events
- Header injection vulnerability in template email builder (custom headers now sanitized)

## [0.4.13] - 2026-04-03

## [0.4.12] - 2026-03-04

### Added
- Sendry Web: Audit log now records all mutating actions: login, logout, user create/update/delete/password-change, template create/update/delete/deploy/import, campaign create/update/delete/send, global variable set/delete
- Sendry Web: LogAction helper in SettingsRepository extracts client IP automatically (X-Forwarded-For, X-Real-IP, RemoteAddr)
- Sendry Web: Audit log filter extended with Deploy, Send actions and User entity type
- Sendry Web: User management at /settings/users (create, edit, delete, change password)
- Sendry Web: Two user roles: admin and user; admins manage other users
- Sendry Web: AdminOnly middleware blocks non-admin access to /settings routes (returns 403)
- Sendry Web: Settings nav link hidden for non-admin users
- Sendry Web: First registered user auto-promoted to admin via migration
- Sendry Web: User role and ID stored in session context (extends Auth middleware)
- Sendry Web: Queue size badge in navbar with auto-refresh (polls every 30s)
- Sendry Web: NavStats API endpoint for navbar queue counter
- Sendry Web: i18n translations for queue badge (EN/RU)
- Tests: Middleware unit tests (GetUserEmail, GetAPIKeyFromContext, MethodOverride)
- Tests: Sendry client unit tests (Queue, DLQ, Purge operations, auth, errors)
- Sendry Web: Combined queue overview page at /queue with Queue and DLQ tabs
- Sendry Web: Queue overview fetches data from all servers in parallel
- Sendry Web: Per-server stats cards showing queue/DLQ counts
- Sendry Web: Search and column sorting on both Queue and DLQ tables
- Sendry Web: DLQ actions (Retry/Delete) directly from overview page

### Changed
- Sendry Web: Queue badge in navbar now links to /queue overview page instead of /servers

### Fixed
- Sendry Web: Deploy sends DKIM enabled with empty key_file when DKIM key is missing or unlinked
- Sendry MTA: Validate DKIM key_file is not empty when DKIM is enabled in domain create/update API

## [0.4.8] - 2026-03-02

### Added
- Sendry Web: Working View/Delete buttons for queue messages
- Sendry Web: Working Retry/Delete buttons for DLQ messages
- Sendry Web: Queue message detail page with full message info
- Sendry Web: Search/filter for queue and DLQ tables
- Sendry Web: Column sorting for queue and DLQ tables
- Sendry Web: Clear Queue / Clear DLQ buttons to purge all messages

### Fixed
- Sendry Web: Checkbox alignment - checkboxes now left-aligned instead of centered
- Sendry Web: Display actual user email in navbar instead of hardcoded value

## [0.4.7] - 2026-02-14

### Added
- GitHub Pages package repository (APT, YUM, APK) with automatic CI deployment
- Documentation: Package repository installation instructions (EN/RU)
- Ansible: Repository installation method (sendry_install_method: repository)
- Sendry Web: API key domain restrictions (limit which domains each key can send from)
- Sendry Web: API key editing (update name, domains, rate limits)
- Sendry Web: Domain selection UI in API key create/edit forms
- Scripts: test-api.sh for testing Sendry Web API (send, template, status commands)
- Sendry Web: Monitoring page with interactive charts (Chart.js)
- Sendry Web: Time series chart showing sent/failed/pending emails over time
- Sendry Web: Domain breakdown chart (top 10 sender domains by volume)
- Sendry Web: Period filter (24h, 7d, 30d) and domain filter for monitoring
- Sendry Web: API endpoints /monitoring/api/stats and /monitoring/api/servers

### Changed
- Ansible: Default install method changed from binary to repository

### Fixed
- Sendry MTA: Nil pointer dereference in domain API handlers when domainManager not initialized
- CI: Fix APT Release file format (missing file sizes, wrong paths)
- Sendry Web: Fix transparent modal background in API keys create/edit dialogs
- Sendry Web: Fix inconsistent fonts and row heights in API keys table
- Sendry Web: Fix stats widgets alignment on Send History page (now full width)

## [0.4.6] - 2026-02-14

### Added
- Sendry Web: Public API for email sending (POST /api/v1/send, POST /api/v1/send/template)
- Sendry Web: API key authentication system for public API
- Sendry Web: Email routing by sender domain with server selection
- Sendry Web: Round-robin and weighted load balancing between MTA servers
- Sendry Web: Failover support when primary server fails
- Sendry Web: Template integration for API sends
- Sendry Web: Send history with UI at /sends
- Sendry Web: API keys management at /settings/api-keys
- Sendry Web: GET /api/v1/send/{id}/status endpoint for tracking
- Sendry Web: API key rate limiting (per minute and per hour)
- Sendry Web: API key activation/deactivation toggle
- Sendry Web: IP filtering for entire panel (allowed_ips config option)
- Sendry Web: Add DNS Check section to domain view page
- Sendry Web: Add MTA server selection to sandbox test email page
- Sendry Web: Add test email sending to Settings page (/settings/test-email)
- Ansible: Add sendry_web_allowed_ips variable for web panel IP filtering
- Ansible: Add example inventory for panel + MTA cluster deployment
- Ansible: Add inventory README with deployment examples
- Ansible: Add documentation for managing many domains via web panel

### Fixed
- Ansible: Fix package download URL for DEB and RPM packages
- Sendry Web: Fix sandbox POST handler not registered
- Sendry Web: Fix DKIM deploy not updating domain configuration with KeyFile path
- Sendry Web: Fix domain deploy overwriting DKIM KeyFile with empty value
- Sendry Web: Fix Public API not finding servers (GetByDomain missing deployments)
- Sendry MTA: Fix DKIM signer not reloading when domain config updated via API
- Sendry MTA: Fix DKIM provider not available for domains added via API after startup
- Sendry MTA: Add persistence for domain configurations (domains.yaml)

## [0.4.5] - 2026-01-29

### Added
- Sendry MTA: IP filtering for API and SMTP (allowed_ips config option)
- Sendry Web: Central DKIM management at /dkim (list, create, view, delete, deploy)
- Sendry Web: Central Domain management at /domains (list, create, edit, view, delete)
- Sendry Web: Domain deployment tracking with config hash for change detection
- Sendry Web: Domain sync functionality to update outdated deployments
- Sendry Web: Domain import from server to central configuration
- Sendry Web: Navigation updated with Domains and DKIM menu items
- Ansible: sendry-web installation and configuration support
- Ansible: Caddy reverse proxy with automatic Let's Encrypt certificates
- Ansible: web-only deployment mode (sendry_mta_enabled: false)
- Ansible: API load balancer with health checks and IP whitelist
- Ansible: allowed_ips support for SMTP and API

### Changed
- Sendry Web: DKIM keys can now be managed centrally at /dkim
- Sendry Web: Domains can now be managed centrally at /domains
- Sendry Web: Per-server DKIM and domain pages remain for server-specific views
- Sendry Web: Moved Servers, Domains, DKIM to Settings page (Infrastructure section)
- Sendry Web: Simplified main navigation menu
- Sendry Web: Added unit tests for DomainRepository (23 tests)
- Sendry Web: Added unit tests for DKIMRepository (11 tests)
- Sendry Web: Added unit tests for Domain model (6 tests)
- Ansible: added ACME on_demand option support (v0.3.4 feature)
- Ansible: added recipient domain rate limiting support (v0.4.3 feature)
- Ansible: updated Molecule test version to 0.4.5

## [0.4.4] - 2026-01-27

### Fixed
- Security: HTTP header injection via Content-Disposition filename in template export, recipient export, and sandbox message download
- Security: Unbounded memory consumption in recipient CSV export (now uses streaming)

## [0.4.3] - 2026-01-27

### Added
- Sendry MTA: Recipient domain rate limiting (limit emails to gmail.com, mail.ru, etc.)
- Sendry MTA: DNS check API endpoint (GET /api/v1/dns/check/{domain})
- Sendry MTA: IP/DNSBL check API endpoint (GET /api/v1/ip/check/{ip})
- Sendry MTA: DNSBL list API endpoint (GET /api/v1/ip/dnsbls)
- Sendry Web: DNS Check page (check MX, SPF, DKIM, DMARC, MTA-STS records)
- Sendry Web: IP Check page (check IP against 15 DNSBL services)
- Sendry Web: Domain management UI (create, edit, view, delete domains per server)
- Sendry Web: Domain configuration with mode, DKIM, rate limits, redirect/bcc settings
- Sendry API Client: CreateDomain, UpdateDomain, DeleteDomain, GetDomain methods
- Tests: Comprehensive tests for dnscheck, ratelimit, queue processor packages

### Changed
- Sendry Web: DKIM management moved from Settings to Servers section
- Sendry Web: DKIM keys now accessible via /servers/{server}/dkim
- Sendry Web: Auto-deploy option when creating DKIM keys from server context
- Documentation: Added Sendry Web campaign guide to quickstart (EN/RU)

### Fixed
- Security: Input validation for domain names and DKIM selectors in DNS check API
- Security: Sanitized error messages in IP check API (no internal details exposure)
- Security: Path traversal protection in DKIM and TLS API handlers
- Security: Max limit (1000) for pagination in sandbox and templates API (prevents DoS)
- Security: Anti-relay protection - only configured domains allowed for sending
- Optimization: Pre-compiled regex for DKIM selector validation
- Optimization: Rate limiter cleans up expired counters from BoltDB (prevents db growth)
- Optimization: SMTP backend cleans up expired auth failure records (prevents memory leak)

## [0.4.2] - 2026-01-26

### Added
- Sendry MTA: DKIM key upload endpoint (POST /api/v1/dkim/upload)
- Sendry Web: DKIM key management (generate, store, deploy to servers)
- Sendry Web: DKIM deployment tracking per server
- Sendry Web: DKIM settings page with DNS record display
- Ansible: DKIM playbook for centralized key generation and deployment
- Ansible: Molecule tests for sendry role with multi-host DKIM key sync validation

### Fixed
- Ansible: duration format in defaults (7d -> 168h, 30d -> 720h for Go compatibility)
- Ansible: version fact handling when sendry_version is not 'latest'

## [0.4.1] - 2026-01-26

### Added
- Docker: universal Dockerfile with TARGET build arg for sendry and sendry-web
- Docker: CI image now includes both sendry and sendry-web binaries

### Changed
- Docker: Alpine base image updated to 3.23
- Docker: sendry-web now built statically with musl for Alpine compatibility
- Documentation: Docker Compose guide (EN/RU)
- Documentation: expanded variable substitution docs in sendry-web guide (EN/RU)
- Sendry Web: replaced GrapesJS with Quill + CodeMirror + Editor.js for template editing
- Sendry Web: three editor modes - Visual (Quill), Blocks (Editor.js), Code (CodeMirror)
- Sendry Web: editor preference saved in localStorage

### Fixed
- Sendry Web: template deploy now converts {{var}} to {{.var}} for Go template compatibility
- Config: duration format in example config (7d -> 168h, 30d -> 720h)

## [0.4.0] - 2026-01-25

### Added
- Sendry Web: web interface foundation (project structure, config, SQLite, routing)
- Sendry Web: UI with login, dashboard, embedded templates and CSS
- Sendry Web: template management (CRUD, versioning, deployment tracking)
- Sendry Web: recipient list management (CRUD, CSV import/export, filtering)
- Sendry Web: campaign management (CRUD, variants for A/B testing, variables)
- Sendry Web: job management (send jobs, status tracking, pause/resume/cancel, dry-run)
- Sendry Web: server monitoring (server list, queue, DLQ, domains, sandbox)
- Sendry Web: settings (global variables, users list, audit log)
- Sendry Web: monitoring dashboard with server status overview
- Sendry Web: Sendry API client for server communication
- Sendry Web: background worker for processing send jobs
- Sendry Web: GrapesJS visual HTML editor for email templates
- Sendry Web: template variable substitution (global, campaign, recipient vars)
- Sendry Web: template deployment to Sendry servers via API
- Sendry Web: template version diff view, import/export JSON, test email
- Sendry Web: scheduled jobs support (worker auto-starts jobs at scheduled time)
- Sendry Web: CLI cleanup command (jobs, audit logs, template versions)
- Sendry Web: status tracking for queued items via Sendry API
- Sendry Web: OIDC authentication (Authentik, Keycloak, etc.) with group filtering
- Sendry Web: dark/light theme toggle with localStorage persistence
- Sendry Web: localization support (English and Russian)
- Sendry Web: timezone configuration in settings
- Sendry Web: unit tests for auth, repository, and worker packages
- Packaging: include sendry-web in DEB/RPM/APK packages

## [0.3.4] - 2025-01-25

### Added
- Ansible role for automated deployment
- ACME on-demand mode: port 80 not opened permanently
- CLI commands: `sendry tls renew`, `sendry tls status`

## [0.3.3] - 2025-01-24

### Added
- Configurable auth brute force protection limits (max_failures, block_duration, failure_window)
- Configurable API HTTP server limits (max_header_bytes, read_timeout, write_timeout, idle_timeout)

### Changed
- Auth brute force limits moved from hardcoded constants to configuration
- API HTTP server limits moved from hardcoded values to configuration

## [0.3.2] - 2025-01-24

### Added
- Auth brute force protection (5 failures = 15 min block per IP)
- Email size limit validation (10 MB max)
- HTTP MaxHeaderBytes limit (1 MB)

### Changed
- Bounce message IDs now use UUID instead of predictable suffix
- Queue storage logging now uses structured slog

### Fixed
- SMTP QUIT command errors now logged

## [0.3.1] - 2025-01-24

### Fixed
- Header injection vulnerability via CRLF in custom headers
- JSON encoding errors now logged instead of silently ignored
- SMTP error code parsing using regex instead of substring matching
- Silent recipient filtering now returns error if no valid recipients
- ACME certificate failures now fatal if no valid certificates exist

## [0.3.0] - 2025-01-24

### Added
- Rate limiting tests and documentation
- Dead Letter Queue (DLQ) configuration with max_age and max_count
- Delivered messages retention policy with automatic cleanup
- HTTP API documentation (EN/RU)
- Tests for bounce, domain, smtp, and email packages
- Shared email utility package for domain extraction

### Changed
- API version bumped to 0.3.0
- Refactored extractDomain functions to use shared email package

### Fixed
- Race condition in sandbox sender error simulation
- Silent error handling in rate limiter persistence
- Silent error handling for corrupted messages in queue
- Email address validation in API send handler
- Type assertions cleanup in DLQ handlers
- HTML extraction in sandbox CLI (was TODO)

## [0.2.0] - 2024-01-24

### Added
- Prometheus metrics with persistence
- Metrics server with IP filtering
- Metrics documentation

### Fixed
- Dynamic test certificate generation

## [0.1.1] - 2024-01-23

### Added
- Email templates feature with variables and layouts
- Header rules for email header manipulation
- HTTPS support for API server
- ACME HTTP challenge server on port 80
- Configuration wizard (`sendry init`)
- IP blacklist check command (`sendry dns ip-check`)
- DKIM CLI commands (`sendry dkim generate`, `sendry dkim dns-record`)
- Quickstart documentation (EN/RU)
- Templates documentation (EN/RU)
- Header rules documentation (EN/RU)

### Changed
- License changed to GPL-3.0
- Documentation included in packages
- Removed PTR check from dns check command

### Fixed
- TLS certificate validation at startup
- Release workflow artifact handling

## [0.1.0] - 2024-01-20

### Added
- Initial release
- SMTP server (ports 25, 587) with AUTH support
- SMTPS server (port 465) with implicit TLS
- STARTTLS support
- Let's Encrypt (ACME) automatic certificate management
- DKIM signing for outgoing emails
- HTTP API for sending emails
- Persistent queue with BoltDB
- Retry logic with exponential backoff
- Multi-domain support with modes: production, sandbox, redirect, bcc
- Rate limiting (per domain, sender, IP, API key)
- Bounce handling
- Graceful shutdown
- Structured JSON logging
- CI/CD workflows for testing and releases
- DEB/RPM/APK packaging
- Docker images

[Unreleased]: https://github.com/foxzi/sendry/compare/v0.7.0...HEAD
[0.7.0]: https://github.com/foxzi/sendry/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/foxzi/sendry/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/foxzi/sendry/compare/v0.4.22...v0.5.0
[0.4.22]: https://github.com/foxzi/sendry/compare/v0.4.21...v0.4.22
[0.4.21]: https://github.com/foxzi/sendry/compare/v0.4.20...v0.4.21
[0.4.15]: https://github.com/foxzi/sendry/compare/v0.4.14...v0.4.15
[0.4.14]: https://github.com/foxzi/sendry/compare/v0.4.13...v0.4.14
[0.4.4]: https://github.com/foxzi/sendry/compare/v0.4.3...v0.4.4
[0.4.3]: https://github.com/foxzi/sendry/compare/v0.4.2...v0.4.3
[0.4.2]: https://github.com/foxzi/sendry/compare/v0.4.1...v0.4.2
[0.4.1]: https://github.com/foxzi/sendry/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/foxzi/sendry/compare/v0.3.4...v0.4.0
[0.3.4]: https://github.com/foxzi/sendry/compare/v0.3.3...v0.3.4
[0.3.3]: https://github.com/foxzi/sendry/compare/v0.3.2...v0.3.3
[0.3.2]: https://github.com/foxzi/sendry/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/foxzi/sendry/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/foxzi/sendry/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/foxzi/sendry/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/foxzi/sendry/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/foxzi/sendry/releases/tag/v0.1.0
