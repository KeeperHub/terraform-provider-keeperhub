data "keeperhub_integration" "slack" {
  type = "slack"
  name = "Acme Slack"
}

# One per organization: the organization of the API key.
resource "keeperhub_org_failure_alert" "this" {
  # Alert after 2 failed runs in a row, or after an hour of failing.
  threshold          = 2
  time_limit_minutes = 60
  notify_recovery    = true

  # Left out, recipient_user_ids emails the owners.

  channels = [
    {
      integration_id = data.keeperhub_integration.slack.id
      destination    = "#ops-alerts"
      role           = "always"
    },
  ]
}
