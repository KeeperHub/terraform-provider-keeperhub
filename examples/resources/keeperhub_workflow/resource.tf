resource "keeperhub_workflow" "low_balance" {
  key         = "treasury/low-balance-alert"
  name        = "Low balance alert"
  description = "Checks the treasury wallet every hour."
  enabled     = true

  # A file exported from the workflow editor works as is.
  definition = file("${path.module}/workflow.json")
}
