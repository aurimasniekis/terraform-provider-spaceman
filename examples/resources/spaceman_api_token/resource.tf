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
