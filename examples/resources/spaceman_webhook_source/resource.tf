# The installation's source for a GitLab group. SpaceMan generates the signing token and the provider keeps it in the
# state (sensitive): protect the state backend. Give it to GitLab's webhook (the signing token of a group or project hook).
resource "spaceman_webhook_source" "gitlab" {
  name             = "gitlab"
  gitlab_url       = "https://gitlab.example.com"
  allowed_projects = ["platform/"]
}

# Or keep the token out of the state: give one in the GitLab format (whsec_ and the base64 of 32 bytes).
variable "gitlab_signing_token" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "spaceman_webhook_source" "payments" {
  name                     = "gitlab-payments"
  gitlab_url               = "https://gitlab.example.com"
  signing_token_wo         = var.gitlab_signing_token
  signing_token_wo_version = 1 # raise it to rotate
}

output "gitlab_webhook_url" {
  # Null while central has no webhooks.public_base_url: then <public_url>/webhooks/gitlab/<hook_id>.
  value = spaceman_webhook_source.gitlab.url
}
