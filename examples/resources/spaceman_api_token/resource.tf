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

  # SpaceMan grants are roles in a domain. Adding inbox items needs inbox:write, which the operator role holds; "*" covers
  # every space. There are no narrower per-permission grants yet.
  grants = [{ role = "operator", domain = "*" }]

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
