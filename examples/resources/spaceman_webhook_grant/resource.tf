resource "spaceman_webhook_grant" "payments" {
  source_id = spaceman_webhook_source.gitlab.id
  space_id  = spaceman_space.payments.id
  path      = "platform/payments/" # a group and its subgroups; without the trailing slash, one project
}
