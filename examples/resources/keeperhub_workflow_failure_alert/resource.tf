variable "workflow_id" {
  type = string
}

data "keeperhub_integration" "slack" {
  type = "slack"
  name = "Acme Slack"
}

data "keeperhub_integration" "pagerduty" {
  type = "pagerduty"
  name = "Acme on-call"
}

resource "keeperhub_workflow_failure_alert" "liquidation_guard" {
  workflow_id = var.workflow_id

  # Alert after 2 failed runs in a row, or after an hour of failing.
  threshold          = 2
  time_limit_minutes = 60

  channels = [
    {
      integration_id = data.keeperhub_integration.slack.id
      destination    = "#defi-alerts"
      role           = "always"
    },
    {
      integration_id = data.keeperhub_integration.pagerduty.id
      destination    = "PABC123"
      role           = "backup"
    },
  ]
}
