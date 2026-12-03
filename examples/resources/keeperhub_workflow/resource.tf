resource "keeperhub_workflow" "low_balance" {
  key         = "treasury/low-balance-alert"
  name        = "Low balance alert"
  description = "Checks the treasury wallet every hour."
  # Set enabled to manage it here, or leave it unset to let the app control it.
  enabled = true

  # An editor export works as is for a workflow without connections.
  definition = file("${path.module}/workflow.json")
}
