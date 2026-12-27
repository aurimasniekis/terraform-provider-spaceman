# Changelog

All notable changes to this provider are documented here. The format is based on
[Keep a Changelog 1.1.0](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added
- `spaceman_node_slot_reservation`: keeps worker slots of a node for a space (SpaceMan ADR-0131, the CLI's
  `spaceman node reserve-slots`), imported as `<node_id>/<space_id>`. **Needs SpaceMan 0.1.34 or later**; an older one is
  reported as such.

### Changed
- `spaceman_webhook_source` and `spaceman_webhook_grant` refuse at plan time what SpaceMan refuses for its size:
  `gitlab_url` and `path` over 500 characters, over 200 `allowed_projects` and over 100 `allowed_addresses`.

### Fixed
- An API token grant narrowed to `inquiry:*` permissions is now checked at plan time (role and domain), as other
  permissions are.
- The "Some subscriptions did not move to the new version" warning of `spaceman_event_template` no longer implies that
  somebody else has to move a subscription whose `template_version_id` the same apply updates.
- `spaceman_node`: an update no longer fails with a conflict when only the node's version moved since the refresh, as a
  change of a slot reservation in the same apply does.
- The GitHub release of a version carries its changelog section again; releases up to 0.1.14 were published without a text.

### Upgrading
- From 0.1.14 or earlier to 0.1.15 or later: `include_confidential` turned on for a subscription outside Terraform
  (possible with SpaceMan 0.1.34) is turned off by the first apply unless the configuration sets it to `true`; the plan
  shows `true -> false`.

## [0.1.15] - 2026-12-27

Feature release, released alongside SpaceMan 0.1.34. It adds `spaceman_space_inquiry_settings`, `spaceman_webhook_source`
and `spaceman_webhook_grant`; without a `signing_token_wo` a webhook source's secret is kept in the state, so protect the
state backend. These resources and `include_confidential` need SpaceMan 0.1.34 or later, and
`worker_stop_after_handback_minutes` needs SpaceMan 0.1.25 or later when set; a configuration that does not use them keeps
working against an older SpaceMan. It is built with Go 1.27.5 and `golang.org/x/net` v0.64.0, which carry security fixes.

### Added
- `spaceman_space_inquiry_settings`: a space's read-only inquiries (SpaceMan ADR-0130). **Needs SpaceMan 0.1.34 or
  later**; an older one is reported as such. Terraform owns all of the settings, off by default, and destroy restores
  the defaults. Turning inquiries on needs an account confirmed by an installation administrator in SpaceMan, which
  Terraform does not do.
- `spaceman_webhook_source` and `spaceman_webhook_grant`: GitLab webhook sources and the projects a space receives from
  them (SpaceMan ADR-0129). **Need SpaceMan 0.1.34 or later**; an older one is reported as such. A signing
  token given in the write-only `signing_token_wo` never reaches the state; without it SpaceMan generates the secret,
  which the provider keeps in the state as the sensitive `secret`. Raise `signing_token_wo_version` to rotate.
- `spaceman_event_subscription.include_confidential` (default `false`): accept a GitLab webhook source's confidential
  issues and comments. Set by installation administrators only. With `follow = "latest"`, SpaceMan does not move a
  subscription to a newly published template version while this is on. **Needs SpaceMan 0.1.34 or later** when on; a
  configuration without it keeps working against an older SpaceMan.
- `spaceman_space_limits.worker_stop_after_handback_minutes` (0-1440; SpaceMan's default 5; 0: never): how long a finished
  worker run may sit idle before SpaceMan stops it (SpaceMan ADR-0120). **Needs SpaceMan 0.1.25 or later** when set; a
  configuration without it keeps working against an older SpaceMan.

### Changed
- Built with Go 1.27.5 (was 1.27.4) and `golang.org/x/net` v0.64.0 (was v0.62.0), which fix GO-2026-7038,
  GO-2026-7049, GO-2026-7051 and GO-2026-7052.

### Fixed
- `spaceman_event_fleet_scope_grant`: changing `reason` no longer fails with "Provider produced inconsistent result after
  apply". An update now plans `granted_at` and `granted_by` as known after apply, which is right for any SpaceMan: before
  0.1.34 it rewrites both on every write of the grant, and 0.1.34 keeps who gave the grant first, and when. A grant made
  before that upgrade holds its last write.

## [0.1.14] - 2026-12-04

Feature release, released alongside SpaceMan 0.1.23. It adds the `spaceman_api_token` resource: its secret is kept in the
state, so protect the state backend. `grants[].permissions` needs SpaceMan 0.1.23 or later when set; a configuration that
does not set it keeps working against an older SpaceMan.

### Added
- `spaceman_api_token`: issues a SpaceMan API token for an external service (SpaceMan ADR-0116, which reverses
  "Terraform does not manage API tokens"). The secret is the sensitive, computed `token`, set only when the token is
  created and kept in the state, so the state backend must be protected. Grants are role grants checked at plan time
  against the provider's user and token (ADR-0019); the root token and a token issued by a token are refused.
  A change of `name`, `grants`, `expires_in_days` or `rotation` replaces the token (works with
  `create_before_destroy`); destroy revokes it; a token revoked or expired outside Terraform is created again. Import
  takes the token ID and adopts no secret. Works with any SpaceMan that has `parent_token_id` on tokens (0.1.0 or later).
- `spaceman_api_token.grants[].permissions`: an optional set of 1-32 permission names (for example `inbox:write`,
  `inbox:read_own`, `queue:read_own`) that narrows a grant to some permissions of its role (SpaceMan ADR-0117). **Needs
  SpaceMan 0.1.23 or later** when set; a grant without it is the whole role and works as before. SpaceMan echoes the list
  sorted and without duplicates, so order never shows as drift; a change replaces the token. The plan-time check mirrors
  SpaceMan's: each permission must be held by the grant's role, effective in its domain, and covered by the provider user's
  and the provider token's grants. A permission unknown until apply skips that check; SpaceMan 0.1.23 and later also
  enforce it.

### Fixed
- `spaceman_api_token`: destroying the resource refuses the provider's own token, as import and refresh already did.

## [0.1.13] - 2026-11-21

Needs SpaceMan 0.1.17 or later for the items below (SpaceMan ADR-0106). Configurations that do not use them keep working
against an older SpaceMan: `ingest_own_scope` is sent only when it is `fleet` (or when leaving it).

### Added
- `spaceman_event_subscription.ingest_own_scope` (`space` by default, or `fleet`): with `ingest_own`, ingest the run
  dialog events of every space instead of only the subscription's own. SpaceMan refuses `fleet` (403) unless the space
  holds a fleet-scope grant, and filters other spaces' events again after a revocation.
- `spaceman_space_limits.worktree_retention_days` (0-36500; 0, the default, means never pruned): days after the owning task
  was done or cancelled before a worktree SpaceMan created may be pruned. Changing it needs `retention:write`. SpaceMan's daily
  retention pass prunes the worktrees that are due (SpaceMan 0.1.17, ADR-0107). A configuration without it keeps working
  against an older SpaceMan.
- `spaceman_space_limits.worktree_cleanup_message_days` (0-365; 0, the default, sends no message, so it is opt-in; 7 sends
  it weekly): days between the messages that ask the space's control to tidy its repositories. It is sent only when the
  space has a finished worktree and removes nothing itself. Changing it needs the space's configuration write permission,
  not `retention:write`. A configuration without it keeps working against an older SpaceMan.
- `spaceman_event_fleet_scope_grant`: the grant itself (`PUT`/`DELETE /event-fleet-scope-grants/{space_id}`). It is
  installation administration, so the provider's token must be operator-level (`system:write`); a grant on an archived
  space (412) and a token that lacks the permission each get a clear diagnostic.

## [0.1.12] - 2026-11-21

Needs SpaceMan 0.1.16 or later for `ingest_own` (SpaceMan ADR-0104).

### Added
- `spaceman_event_subscription.ingest_own` (default `false`): ingest this SpaceMan's own run dialog events
  (`evt.spaceman.fleet.run.dialog_detected` or `dialog_cleared`) on a subscription. SpaceMan accepts it only when the
  subscription's subject is exactly one of those two, and ingests only own events for the subscription's space at
  automation depth 0 (SpaceMan ADR-0104). Needs SpaceMan 0.1.16 or later; the provider has its own client, so nothing
  else changes.

### Fixed
- `spaceman_event_subscription.start`: an update that changes `start` (for example a subject change) works again. It
  now sends `replay` and `generation`, which SpaceMan requires; before, SpaceMan refused such an update with a 422.

## [0.1.11] - 2026-11-18

Needs SpaceMan 0.1.11 or later for the items below (SpaceMan ADR-0095); an older SpaceMan answers the prompt and skill PATCH with a clear error, and `spaceman_space_role.description` against one earlier than 0.1.11 fails with its 422 plus a hint.

### Changed
- `spaceman_space_role.name`: changing it renames the role in place (`POST /spaces/{id}/roles/{name}/rename`) instead of
  destroying and creating it; `id` follows the new name. Live references in the space follow the rename in central:
  schedules, knowledge bases, dreams, human permissions, the human policy successor, MCP grants and role pools update
  in place and keep their ids; nothing that references the role is revoked or removed before the rename, so a rename
  refused because the role has live work leaves them as they were. A rename refused with a conflict shows the reason
  and what to do. A rename made outside Terraform shows as an in-place `name` change back to the configured value, but
  only when it happened after the role was last read: a name reused by a new role is not followed to an old rename, and when the name was renamed away more than once since, the earliest of those renames is followed. Needs SpaceMan 0.1.11 or later: an older SpaceMan fails the rename with a clear error and never falls back to
  delete and create.
- `spaceman_mcp_grant.role` and `spaceman_space_role_pool.role` no longer force a replacement. A grant whose role was
  rewritten by a rename is left alone; a grant pointed at another role is added for the new role and then the old one revoked, so the role is never without a grant. A pool is written under
  the new role name and the old name's pool is removed if it is still there. `id` is known after apply when `role` changes. Swapping the roles of two pool resources in one apply can remove the other's pool: do it in two applies. If the old grant can't be revoked after the new one was added, the new grant is still saved in state and the error names the old grant to revoke; a grant for the role that already exists is adopted.
- `spaceman_space_role.name` is validated like the pool's `role` (lower case, digits and `-`).
- The schedule, knowledge base, dream, human permission and human policy updates read the object's current version when
  a role reference changes, since a role rename bumps their version in central.
- `spaceman_prompt`: `name` and `description` are changed in place (`PATCH /prompts/{id}`) instead of being refused. A
  change of only these publishes no version and leaves `latest_version` unchanged in the plan; `body`, `extends` and
  `notes` still publish. `slug` and `kind` stay fixed.
- `spaceman_role_template.description`: documented that changing it creates no prompt version.
- `spaceman_skill`: `name` and `description` are changed in place (`PATCH /skills/{id}`) instead of being refused. A
  change of only these publishes no version and leaves `latest_version`, `latest_version_id` and `sha256` unchanged in
  the plan; `files` and `notes` still publish. `slug` stays fixed.

### Added
- `spaceman_space_role.description`: what the role is for in this space (default `""`, which uses the template's
  description), updated in place.

## [0.1.10] - 2026-11-17

Patch and feature release, released alongside SpaceMan 0.1.10. Provider 0.1.8 plans `default = false` for every
`spaceman_space_accounts` binding whose `priority` is omitted, which would leave those spaces without a default account:
don't apply plans made with 0.1.8, and upgrade from 0.1.5 straight to this release. SpaceMan 0.1.8 was tagged but never
released, so the attributes 0.1.8 lists as needing SpaceMan 0.1.8 need SpaceMan 0.1.9 or later. The provider skips 0.1.9
so that its version matches SpaceMan's.

### Added
- `spaceman_telegram_settings.notification_defaults.threads`: a link's chat layout, `auto` (default), `on` or `off`
  (SpaceMan ADR-0089). Needs SpaceMan 0.1.9 or later.

### Fixed
- `spaceman_space_accounts`: a binding with `priority` omitted planned `default = true` as `false` (and showed a
  perpetual diff). The framework's schema `Default`s inside the set-nested `binding` dropped the sibling's configured
  value; the defaults (`default = false`, `priority = 100`) are now applied by a plan modifier.

### Changed
- The Telegram contract test checks against SpaceMan 0.1.8, the tag that carries `threads`; the pin moves with each
  SpaceMan release.

## [0.1.8] - 2026-11-16

Feature release, released with SpaceMan 0.1.8: account switching at a usage limit. It needs SpaceMan central 0.1.8 or
later for the new attributes (the rest of the provider works with SpaceMan 0.1.5 or later, and it still needs Terraform
1.11 or later). The provider skips 0.1.6 and 0.1.7 so that its version matches SpaceMan's: this release is 0.1.8 for both.

### Added
- Account switching at a usage limit (SpaceMan ADR-0079, ADR-0090). `spaceman_space_limits` manages
  `usage_limit_failover` (1: on, 0: off), `usage_limit_switch_max_per_day` (0-50; default 6),
  `usage_limit_wait_if_reset_within` (minutes; a run waits for a reset this near instead of moving to another account)
  and `usage_limit_min_headroom_percent` (a launch skips an account with less than this share of a window left; 0:
  off). These four limits are optional only, so values set elsewhere are not drift. `spaceman_space_accounts`
  bindings take a `priority` (pool order, lower first, 1-1000): it is authoritative like the rest of the binding set,
  so an omitted priority resets to 100, as the binding set always did. The new `spaceman_space_role_pool` limits one
  role to its own accounts; it retries when the space's account configuration changes during the apply, and the
  accounts must be bound first (`depends_on`). Needs SpaceMan 0.1.8 or later.

## [0.1.5] - 2026-11-15

Feature release, released with SpaceMan 0.1.5: the Telegram resources, the bot (`spaceman_telegram_bot`), the policy and
defaults (`spaceman_telegram_settings`), a space's opt-in (`spaceman_space_telegram`, with `group_chat_id` for group mode).
It requires SpaceMan 0.1.5 or later and Terraform 1.11 or later, as before. The provider skips 0.1.4 so that its version
matches SpaceMan's: this release is 0.1.5 for both.

### Added
- `spaceman_telegram_bot`: central's Telegram bot (SpaceMan ADR-0083), a singleton with the import ID `telegram-bot`.
  The token is write-only (`bot_token_wo` with `bot_token_wo_version`): never stored in state. `enabled`, `mode`
  (`webhook` or `polling`), `miniapp_host` and `webhook_ip_allowlist` (canonical CIDRs, at most 32) are managed; `bot_id`,
  `username`, `has_token`, `token_version` and `webhook_status` are computed. Destroy removes the webhook and the stored
  token. Needs SpaceMan 0.1.5 or later.
- `spaceman_telegram_settings`: the policy and defaults of the Telegram bot (`/telegram/settings`), a singleton with the import
  ID `telegram-settings`: link policy (default cap, admin cap, SSO grants, reconfirm interval, links per user, link code
  lifetime), Mini App lifetimes, `send_limits`, `inbound_limits`, `notification_defaults` and `topics_mode_default`. Every
  attribute is optional and out-of-range values fail at plan time; destroy resets everything to SpaceMan's defaults.
- `spaceman_space_telegram`: a space's Telegram opt-in (`/spaces/{id}/telegram`): `enabled`, `content_level`,
  `enforced_approvals`, `topics` and `terminal_watch`. Destroy turns Telegram off for the space. Import with the space ID.
  Both need SpaceMan 0.1.5 or later.
- `spaceman_space_telegram.group_chat_id`: binds a forum supergroup (group mode) to the space; left out it is not managed, `0`
  unbinds, import reads it back. Needs the admin permission `telegram_group:write` and SpaceMan 0.1.5 or later.

## [0.1.3] - 2026-11-14

Patch release, released with SpaceMan 0.1.4: the terminal size limits on `spaceman_space_limits`. It requires SpaceMan
0.1.0 or later and Terraform 1.11 or later, as before; `terminal_cols` and `terminal_rows` need SpaceMan 0.1.1 or later.

### Added
- `spaceman_space_limits`: `terminal_cols` and `terminal_rows` set the size new runs' terminals are held at (SpaceMan
  ADR-0075). Each is 0 (the node's default size) or within SpaceMan's bounds, 40-400 columns and 10-200 rows, checked
  at plan time; a size applies only when both are non-zero. Like the other limits, an attribute left out is not managed
  and removing one clears its override. Changing either needs `terminal:takeover` in the space (space admins), and both
  need SpaceMan 0.1.1 or later. The `spaceman_space_limits` data source already reported them.
- `spaceman_space_limits`: the usage-limit space limits (SpaceMan ADR-0079). `usage_limit_failover` (0 or 1) lets a
  launch held at a usage limit use another account bound to the space for the same harness;
  `usage_limit_keep_alive_max_minutes` (1-1440) is how long a limited run is kept alive before it is parked;
  `usage_limit_max_wait_hours` (1-720) is how long a parked worker waits before its task goes back to the queue; and
  `usage_limit_notify_after_hours` (0-720, 0: never) is how far away a reset must be for the space's people to be told.
  The bounds are checked at plan time. Like the other limits, an attribute left out is not managed and removing one
  clears its override. They need a SpaceMan version with usage limits; the `spaceman_space_limits` data source reports
  them there without a provider change.

## [0.1.2] - 2026-11-13

Patch release, released with SpaceMan 0.1.2: Claude Code version pins on harness profiles, and Go 1.27.4. It requires
SpaceMan 0.1.0 or later and Terraform 1.11 or later, as before; `harness_version` needs SpaceMan 0.1.2 or later.

### Added
- `spaceman_harness_profile`: `harness_version` pins the Claude Code version a profile's runs get (SpaceMan ADR-0077):
  `latest`, `stable` or an exact `X.Y.Z`, and `""` clears the pin so runs follow the node's channel. Values are checked
  at plan time with SpaceMan's syntax (no leading zeros, no suffix), and so is the harness: only `claude-code` profiles
  take a pin. The attribute is optional and computed: when the configuration leaves it out, the provider does not send
  it, so a pin set elsewhere is kept and read into the state without a diff, and removing the attribute keeps the
  current pin as well. A configured value is enforced, and a pin changed elsewhere shows as drift. Requires SpaceMan
  0.1.2 or later; with older releases, leave the attribute out.

### Security
- Built with Go 1.27.4 (was 1.27.3). govulncheck reported GO-2026-6859, a race on request headers in
  `net/http.MaxBytesReader` that Go 1.27.4 fixes.

## [0.1.1] - 2026-11-09

Patch release, released with SpaceMan 0.1.1: a fix for event subscriptions that move to another template. It
requires SpaceMan 0.1.0 or later and Terraform 1.11 or later, as 0.1.0 did.

### Fixed
- `spaceman_event_subscription`: moving a subscription to a version of another template no longer fails the apply
  with "Provider produced inconsistent result after apply: .template_id" (the change itself had landed). `template_id`
  is now known after the apply whenever `template_version_id` or `custom` changes. The same holds for `vars` the
  configuration leaves out (SpaceMan binds them against the new definition and fills in its defaults), and for
  `template_version_id` when switching to a `custom` definition without configuring it. Optional variables SpaceMan
  stores as empty (for example `owner = ""`) remain no drift when the configuration names other variables.

## [0.1.0] - 2026-11-08

Final 0.1.0 release, released with SpaceMan 0.1.0: SpaceMan MCP servers, the Harbor Pilot gateway and optional event
template filters. It requires SpaceMan 0.1.0 or later and Terraform 1.11 or later.

### Added
- `spaceman_admin_mcp_server`: a SpaceMan MCP server (SpaceMan ADR-0063), SpaceMan's own API offered as MCP tools to a
  space's control and worker runs, granted with the existing `spaceman_mcp_grant`. Inputs: `slug` (replaces; `spaceman`
  is refused at plan time), `name`, `grants`, `preset` (default `admin`), `tools`, `approval` (default `none`; dangerous
  tools are always gated by SpaceMan), `expires_in_days` / `never_expires` (default never), `enabled` and the limits.
  Computed: `token_id`, `owner_user_id`, `expires_at`, `token_state`, `effective_tools` and `version`. It has no secret
  attributes: the server acts through a secretless internal token. A `grants` or expiry change re-issues the token in
  place (a new `token_id`, the old one revoked); every other change is an in-place edit, and destroy revokes the token.
  An expiry drift (for example an out-of-band re-issue) is re-issued back to the configured expiry. Removing `grants`
  from an existing server is refused at plan time unless its grants are already the default `admin` on `*`. Reading
  the server needs `mcp:write` (SpaceMan's `check-mcp-server` lists its effective tools).
  The provider must use an API token issued by a user (not the root token). `spaceman_mcp_server` now refuses a
  SpaceMan MCP server (on refresh and import) and points to this resource, which likewise refuses external (http)
  servers.
- Harbor Pilot gateway (SpaceMan ADR-0060).
  - `spaceman_harbor_pilot_connection`: central's connection to a Harbor Pilot gateway (0.1.3 or later), a singleton
    imported with the ID `harbor-pilot`. The parent token (`tokens:mint`) and the optional service-principal token are
    write-only (`parent_token_wo` / `service_token_wo` with `*_wo_version`): they never reach a plan or the state, and
    fit Harbor Pilot's ephemeral token resources. A changed `base_url`, `run_base_url` or newly allowed plain http sends
    the tokens again, as SpaceMan requires; the stored service token is removed only by a `service_token_wo_version`
    change, never by a move alone. Updates and deletes send `If-Match`.
  - `spaceman_space_harbor_pilot`: a space's opt-in, with `enabled`, `project_id`, `harnesses`, `ttl_seconds`,
    `on_budget_status_unavailable` and `allowed_model_aliases`, imported by space ID. Setting or changing `project_id`
    needs `account:write` in SpaceMan.
  - `examples/harbor-pilot`: both sides in one configuration, following Harbor Pilot's scenario 07 with its `harborpilot`
    provider (0.1.1 or later): a binding that pins only the fleet, a blocking budget and project per space, tokens from
    ephemeral resources, and the `harbor-pilot-budget` event subscriptions. It is acceptance-tested against a real
    `harbor-pilot serve --demo` (`make acc-harbor-pilot`): apply, an empty second plan, no token in the state, destroy.
- Event template filters can be optional (SpaceMan ADR-0061): `if_set` / `unless_set` name a variable, and the filter
  applies only when that variable has a value (`if_set`) or has none (`unless_set`). They work in
  `spaceman_event_template.definition` and `spaceman_event_subscription.custom`, together with the new `absent` op.
  The definition validator now refuses an unknown `op` and an `if_set` / `unless_set` naming an undefined variable at
  plan time.
- `data.spaceman_event_template.definition`: the latest version's definition as canonical JSON, so the variables and
  filters of a built-in can be read with `jsondecode`. SpaceMan 0.1.0 has the built-ins `github-pr-comment`,
  `github-issue-comment`, `github-pr-review`, `github-pr-review-comment`, `github-workflow-run` and
  `github-check-suite`.

### Fixed
- A definition using `if_set` or `unless_set` was refused as "not a template definition: json: unknown field", so
  custom definitions with optional filters couldn't be managed.

## [0.1.0-rc.9] - 2026-11-07

Ninth release candidate, released with SpaceMan 0.1.0-rc.9: Claude Code settings on harness profiles.

### Added
- `spaceman_harness_profile.claude_settings`: Claude Code `settings.json` keys for the profile's runs, as a JSON object
  (`jsonencode({...})`), any keys such as `permissions`, `autoMode`, `env` or `hooks` (SpaceMan ADR-0059). The
  server's key order never causes a diff, and removing the attribute clears them. Needs SpaceMan 0.1.0-rc.9 or later; a
  configuration without it works with older servers.
- `spaceman_harness_profile.claude_settings` warns (without failing) when an `env` key looks like a credential or
  endpoint override: `ANTHROPIC_*`, `CLAUDE_CODE_*` or `*_PROXY`.

### Fixed
- `spaceman_harness_profile.claude_settings = jsonencode({})` failed on apply with "Provider produced inconsistent result
  after apply … `.claude_settings`: was `"{}"`, but now null". The state now keeps the configured `{}`, which clears the
  settings in SpaceMan, and a second plan is empty. SpaceMan stores `{}` as no settings, so an import reads it as unset.
- `spaceman_space_role` and `spaceman_role_template`: a skill listed without `pin` failed on apply with "Provider
  produced inconsistent result after apply … `.skills[0].pin`: was null, but now `""`". An omitted pin now stays null
  (it follows the latest version); `pin = ""` still works and existing state plans no change.

## [0.1.0-rc.8] - 2026-11-06

Eighth release candidate, released with SpaceMan 0.1.0-rc.8: shared Git SSH keys.

### Added
- `spaceman_git_ssh_key`: a shared Git SSH key SpaceMan generates and holds (SpaceMan ADR-0058), for the spaces it lists
  or every space, rotated by changing `key_version`; its `public_key` goes on a Git account, preferably a read-only
  machine user. `spaceman_space_repository.git_key_id` clones a repository with it. Needs SpaceMan 0.1.0-rc.8 or later.

## [0.1.0-rc.7] - 2026-11-06

Seventh release candidate, released with SpaceMan 0.1.0-rc.7: security updates only.

### Security
- Updated `golang.org/x/net` (0.62.0), `google.golang.org/grpc` (1.85.0) and `golang.org/x/text` (0.43.0). govulncheck
  reported nine vulnerabilities that the provider's code reaches through them (GO-2026-6617, -6612, -6611, -6603,
  -6443, -6348, -6061, -5970, -5026). CI now runs govulncheck.

## [0.1.0-rc.6] - 2026-11-05

Sixth release candidate, released with SpaceMan 0.1.0-rc.6.

### Added
- `spaceman_space_repository` manages repository SSH keys held by SpaceMan (SpaceMan ADR-0057):
  - `ssh_key = true` generates one, and `ssh_key = false` removes it; left unset, the key isn't managed;
  - changing `ssh_key_version` rotates it;
  - `ssh_public_key` and `ssh_key_fingerprint` feed a deploy-key resource. The private key never reaches Terraform;
  - `known_hosts` pins the Git host's SSH keys.

  It needs SpaceMan 0.1.0-rc.6 or later.

## [0.1.0-rc.5] - 2026-11-04

Fifth release candidate, released with SpaceMan 0.1.0-rc.5 (there is no provider 0.1.0-rc.4: the numbers follow
SpaceMan's). The new attributes need SpaceMan 0.1.0-rc.5 or later.

### Added
- `spaceman_node` registers a node and returns its one-time `enrollment_token` (sensitive) for the host's provisioning.
  It edits the node's name, description and labels in place (SpaceMan's new `PUT /nodes/{id}`). `enabled` disables and
  enables the node, and changing `enrollment_version` issues a new token. Destroying it revokes the node unless
  `revoke_on_destroy = false`. It needs SpaceMan 0.1.0-rc.5 or later.
- `spaceman_space_limits` manages `control_autostart` and `control_idle_stop_minutes`: whether SpaceMan starts the
  space's control for waiting work, and when it stops an idle control (SpaceMan ADR-0056). It also manages
  `event_depth`, which SpaceMan spaces could already override but the provider did not expose.

## [0.1.0-rc.3] - 2026-11-04

Third release candidate, the first for the Terraform Registry: a release workflow (GoReleaser) builds the zips, the
registry manifest and SHA256SUMS, and signs SHA256SUMS with the GPG key registered in the Registry. No provider changes
since 0.1.0-rc.2.

### Added
- `.github/workflows/release.yml`, `.goreleaser.yml` and `terraform-registry-manifest.json` (plugin protocol 6.0).

## [0.1.0-rc.2] - 2026-11-04

Second release candidate, released alongside SpaceMan 0.1.0-rc.2 (which fixes Codex runs with an OpenAI API key).
No provider changes since 0.1.0-rc.1, whose unpublished draft was withdrawn.

## [0.1.0-rc.1] - 2026-11-04

First release candidate (pre-release; not production-ready, see SpaceMan's docs/RELEASE_READINESS.md).

### Changed
- `spaceman_user`: `email` and `display_name` are updated in place through `PUT /users/{id}/profile` instead of being
  refused at plan time. Changing a password user's email ends that user's sessions in SpaceMan.
- The provider now lives in its own repository, `github.com/aurimasniekis/terraform-provider-spaceman` (previously the
  nested module `github.com/aurimasniekis/go-spaceman/terraform-provider-spaceman`). Its history came along. The
  acceptance tests build SpaceMan from `SPACEMAN_SRC` or `../spaceman`.

### Added
- Everything developed in the SpaceMan repository: 30 resources and 7 data sources for SpaceMan's durable configuration
  (spaces and relocation, repositories, roles, accounts, catalogs, MCP, events, human-action types and policies,
  approval policies, knowledge bases, dreams, limits and retention, schedules, cross-space access, OIDC, users), write-only
  secrets with version companions, `If-Match` from private state, import for every resource. Not published to a registry.
- `spaceman_human_action_type_permission`: who may see, create and respond to a human-action type in a space, and which
  agents may ask with it (SpaceMan SM-HUI-008, ADR-0050). Built-in types and custom types (by ID); an existing
  permission is refused on create (import it); destroy restores the defaults. `TestAccHumanTypePermissions`.
- `spaceman_user`: `mfa_required` (the administrator's setting) and computed `mfa_enforced` (the requirement in force);
  the user data source exposes both.
- `spaceman_space_queue_policy`: the incident policy (`incident_triggers`, `incident_untrusted`, `incident_workers`,
  `incident_capacity`, `incident_resume`; SpaceMan SM-QUEUE-009).
- `spaceman_account`: the kind `codex_chatgpt_login` (a Codex ChatGPT login: `secret_wo` is the `auth.json` that
  `codex login` wrote; SpaceMan SM-ACCT-002, ADR-0053). `TestAccCodexChatGPTAccount`.
- `spaceman_event_subscription`: `while_paused` (`defer`, the default, `wake` or `stop`), what the subscription does while
  its space is paused (SpaceMan SM-EVT-014, ADR-0049).
- `spaceman_human_action_policy`: `response_inbox` (`off`, `routed` or `always`), whether a response also becomes an
  inbox item (SpaceMan SM-INBOX-001, ADR-0049). Without the attribute, the provider's writes reset the policy to `off`.

[Unreleased]: https://github.com/aurimasniekis/terraform-provider-spaceman/compare/v0.1.15...HEAD
[0.1.15]: https://github.com/aurimasniekis/terraform-provider-spaceman/compare/v0.1.14...v0.1.15
[0.1.14]: https://github.com/aurimasniekis/terraform-provider-spaceman/compare/v0.1.13...v0.1.14
[0.1.13]: https://github.com/aurimasniekis/terraform-provider-spaceman/compare/v0.1.12...v0.1.13
[0.1.12]: https://github.com/aurimasniekis/terraform-provider-spaceman/compare/v0.1.11...v0.1.12
[0.1.11]: https://github.com/aurimasniekis/terraform-provider-spaceman/compare/v0.1.10...v0.1.11
[0.1.10]: https://github.com/aurimasniekis/terraform-provider-spaceman/compare/v0.1.8...v0.1.10
[0.1.8]: https://github.com/aurimasniekis/terraform-provider-spaceman/compare/v0.1.5...v0.1.8
[0.1.5]: https://github.com/aurimasniekis/terraform-provider-spaceman/compare/v0.1.3...v0.1.5
[0.1.3]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.3
[0.1.2]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.2
[0.1.1]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.1
[0.1.0]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.0
[0.1.0-rc.9]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.0-rc.9
[0.1.0-rc.8]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.0-rc.8
[0.1.0-rc.7]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.0-rc.7
[0.1.0-rc.6]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.0-rc.6
[0.1.0-rc.5]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.0-rc.5
[0.1.0-rc.3]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.0-rc.3
[0.1.0-rc.2]: https://github.com/aurimasniekis/terraform-provider-spaceman/releases/tag/v0.1.0-rc.2
