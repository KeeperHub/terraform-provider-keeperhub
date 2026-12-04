import {
  to = keeperhub_workflow.rebalance
  id = "treasury/rebalance"
}

resource "keeperhub_workflow" "rebalance" {
  key         = "treasury/rebalance"
  name        = "Treasury rebalance"
  description = "Checks the treasury wallet every hour."
  definition  = file("${path.module}/treasury-rebalance.workflow.json")
}
