# An ephemeral variable never reaches the state or the plan file either.
variable "pagerduty_api_token" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "keeperhub_integration" "pagerduty" {
  type = "pagerduty"
  name = "Acme on-call"

  config = {
    subdomain = "acme"
    euRegion  = "false"
  }

  # Sent on create and whenever the version changes, as the complete set: list every credential
  # to keep, since one left out is removed. Raise the version to rotate the token.
  secret_config_wo = {
    apiToken = var.pagerduty_api_token
  }
  secret_config_wo_version = 1
}
