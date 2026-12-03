# Integrations are imported by id. Credentials are never read back, so set secret_config_wo
# and secret_config_wo_version after the import to write them from Terraform.
terraform import keeperhub_integration.pagerduty int_123
