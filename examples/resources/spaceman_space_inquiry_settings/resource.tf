# Inquiries stay off until an installation administrator has confirmed an account for the space in SpaceMan; then set
# enabled = true.
resource "spaceman_space_inquiry_settings" "payments" {
  space_id  = spaceman_space.payments.id
  enabled   = false
  max_level = "documentation"
  model     = "claude-sonnet-5-6"

  repositories = [{
    repository_id = spaceman_space_repository.api.id
    branch        = "main"
    public_label  = "payments-api" # outsiders see this, not the repository's name
    summary_paths = ["docs/overview.md"]
  }]

  limits = {
    daily_tokens = 2000000
  }
}
