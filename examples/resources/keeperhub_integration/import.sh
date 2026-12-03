# Integrations are imported by id. Credentials are never read back, so set secret_config_wo
# and secret_config_wo_version after the import to write them from Terraform; that first apply
# sends the complete set, removing any stored credential it does not list.
terraform import keeperhub_integration.pagerduty int_123
