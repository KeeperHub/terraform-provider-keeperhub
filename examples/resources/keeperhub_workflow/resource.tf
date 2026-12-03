resource "keeperhub_workflow" "low_balance" {
  key         = "treasury/low-balance-alert"
  name        = "Low balance alert"
  description = "Checks the treasury wallet every hour."
  # Set enabled to manage it here, or leave it unset to let the app control it.
  enabled = true

  # A file exported from the workflow editor works as is.
  definition = file("${path.module}/workflow.json")
}
