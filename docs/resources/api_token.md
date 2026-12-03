---
page_title: "spaceman_api_token Resource - spaceman"
subcategory: ""
description: |-
  A SpaceMan API token (`POST /tokens`, `GET /tokens`, `DELETE /tokens/{id}`) for an external service, with its secret in `token` (SpaceMan ADR-0116, which reverses "Terraform does not manage API tokens").

**The secret is stored in the Terraform state.** `token` is sensitive, so plans and the CLI hide it, but anyone who can read the state (or a plan file) can read it and act as the token.
---

# spaceman_api_token (Resource)

A SpaceMan API token (`POST /tokens`, `GET /tokens`, `DELETE /tokens/{id}`) for an external service, with its secret in `token` (SpaceMan ADR-0116, which reverses "Terraform does not manage API tokens").

**The secret is stored in the Terraform state.** `token` is sensitive, so plans and the CLI hide it, but anyone who can read the state (or a plan file) can read it and act as the token. Keep the state in a backend that is encrypted at rest and readable only by the people and pipelines that would be allowed to hold the token itself, and never commit a local state file. The provider sets `token` only when it creates the token, never reads it again (SpaceMan cannot return it) and never logs it or puts it in a diagnostic.

**Who owns the token.** SpaceMan issues a token to the user whose API token the provider uses (the root token cannot issue tokens), and records the provider's token as its parent (`parent_token_id`). Each grant must be covered by that user's grants and, since the request carries the provider's token, by that token's grants too: the provider checks both at plan time, and refuses a provider token that was itself issued by a token (SpaceMan refuses it too). Requests with the new token are authorized as the token **and** its user, so it loses whatever the user loses. Revoking the provider's own token (for example when rotating the Terraform credential) revokes every token it issued: the next plan then creates them again. For a service, prefer a dedicated SpaceMan user (`spaceman_user` with `spaceman_user_grants` holding only what the service needs) and a provider configuration (an alias) that authenticates as that user, so the service's actions are attributed to it and its token does not depend on the Terraform user's credential. SpaceMan has no service principals.

**Checks.** The provider, not SpaceMan, checks at plan time that the new token's grants are covered by the provider user's and the provider token's grants (SpaceMan 0.1.23 and later enforce it centrally too). The check only sees grants that exist when planning: a grant whose role or domain is unknown until apply (for example a domain taken from a space created in the same run) is skipped, and grants that `spaceman_user_grants` adds in the same apply are not in the provider user's grants yet, so a token that needs them is refused. Apply the grants first (for example `terraform apply -target=spaceman_user_grants.x`), then the token.

**The provider's own token** (the one it authenticates with) cannot be managed or imported: destroying it would revoke the provider's credential and every token it issued.

**Grants.** A grant is a role (`viewer`, `operator`, `admin`) in a domain (a space ID or `*`), optionally narrowed with `permissions` to some permissions of the role (SpaceMan 0.1.23, ADR-0117). For a service that files inbox items and reads back only what it filed, use `{ role = "operator", domain = "*", permissions = ["inbox:write", "inbox:read_own", "queue:read_own"] }` on a token owned by a dedicated user. Without `permissions`, the narrowest grant that may add inbox items is `operator` in a domain (which also allows running and steering agents there), and `viewer` reads every inbox item and task in its domain, not only the ones the token filed.

**Lifecycle.** A token cannot be changed in place: a change of `name`, `grants`, `expires_in_days` or `rotation` replaces it. Use `lifecycle { create_before_destroy = true }` so the new token exists before the old one is revoked. Destroying the resource revokes the token. A token revoked or expired outside Terraform is removed from the state at the next refresh (with a warning), so the plan creates a new one.

**Import** takes the token ID (`atk_…`) and adopts only its metadata: SpaceMan never returns a secret, so `token` stays empty after an import, and `rotation` and `expires_in_days` are adopted from the configuration without replacing the token. To get a secret into the state, replace it (for example with `terraform apply -replace`).

Needs SpaceMan 0.1.0 or later; grants narrowed with `permissions` need 0.1.23 or later.

## Example Usage

```terraform
# The provider must authenticate with an API token of the user who will own this token (not the root token). For a
# service, prefer a dedicated user and a provider alias that authenticates as that user's own token, for example:
#
#   provider "spaceman" {
#     alias = "intake"
#     token = var.intake_bootstrap_token # created once by that user, in the UI or with `spaceman token create`
#   }
#
# and add `provider = spaceman.intake` below.

resource "time_rotating" "intake" {
  rotation_days = 90
}

resource "spaceman_api_token" "intake" {
  name = "intake-service"

  # A grant is a role in a domain ("*" covers every space), optionally narrowed with `permissions` (SpaceMan 0.1.23 or
  # later). This one may file inbox items and read back only the items it filed, and the tasks they led to; it cannot
  # run or steer agents, which the whole operator role could. Own it with a dedicated user (see above).
  grants = [{
    role        = "operator"
    domain      = "*"
    permissions = ["inbox:write", "inbox:read_own", "queue:read_own"]
  }]

  expires_in_days = 120

  # A new value replaces the token: a new secret, then the old token is revoked.
  rotation = time_rotating.intake.id

  lifecycle {
    create_before_destroy = true
  }
}

# The secret is in the Terraform state (protect the state backend). Hand it to the service's secret store, for example:
output "intake_token" {
  value     = spaceman_api_token.intake.token
  sensitive = true
}
```

<!-- schema generated by internal/provider/docs_test.go -->
## Schema

### Required

- `grants` (Attributes Set) The token's role grants (1-64), each meant to be covered by the grants of the provider's user and token (the provider checks this at plan time when the values are known). A grant is a role in a domain, optionally narrowed to `permissions`. Changing them replaces the token. (see [below for nested schema](#nestedatt--grants))

### Optional

- `expires_in_days` (Number) Lifetime in days (1-366), counted from creation. Left out, the token never expires. Changing it replaces the token. An expired token is created again at the next apply.
- `name` (String) Display name, 1-100 characters (default `terraform`). Changing it replaces the token.
- `rotation` (String) Any value; changing it replaces the token (a new secret, the old token revoked). Feed it a counter you bump by hand or, for scheduled rotation, `time_rotating.<name>.id` (hashicorp/time).

### Read-Only

- `created_at` (String) When the token was created (RFC 3339).
- `expires_at` (String) When the token expires (RFC 3339); empty when it never does.
- `hint` (String) The last four characters of the secret, as SpaceMan shows them.
- `id` (String) The token ID (`atk_…`).
- `never_expires` (Boolean) Whether the token never expires (`expires_in_days` left out).
- `parent_token_id` (String) The API token that issued this one (the provider's token), if any. Revoking it revokes this token too.
- `token` (String, Sensitive) The bearer secret (`spaceman_at_…`), set once when the token is created and kept in the state (protect the state backend). Empty after an import: SpaceMan never returns a secret again.
- `user_id` (String) The user the token acts for (the provider's user when it was created).

<a id="nestedatt--grants"></a>
### Nested Schema for `grants`

### Required

- `domain` (String) A space ID, or `*` for every space and global administration.
- `role` (String) `viewer`, `operator` or `admin`.

### Optional

- `permissions` (Set of String) Narrows the grant to these permissions of its role (1-32 names like `inbox:write`, `inbox:read_own`, `queue:read_own`); left out, the grant is the whole role. Each must be held by the role and effective in the domain, and covered by the grants of the provider's user and token (SpaceMan answers 422 for an unknown name). SpaceMan stores them sorted and without duplicates. Needs SpaceMan 0.1.23 or later.

## Import

Import is supported using the following syntax:

```shell
# A token by its ID. Only its metadata is imported: SpaceMan never returns a secret again, so `token` stays empty until the
# token is replaced (for example: terraform apply -replace=spaceman_api_token.intake).
terraform import spaceman_api_token.intake atk_01j0000000000000000000000
```
