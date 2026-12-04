terraform {
  required_providers {
    keeperhub = {
      source = "keeperhub/keeperhub"
    }
  }
}

# Reads the API key from the KEEPERHUB_API_KEY environment variable.
provider "keeperhub" {}

resource "keeperhub_workflow" "rebalance" {
  key         = "treasury/rebalance"
  name        = "Treasury rebalance"
  description = "Checks the treasury wallet every hour."

  # The file saved with Export workflow as JSON in the editor.
  definition = file("${path.module}/treasury-rebalance.workflow.json")
}

output "rebalance_workflow_id" {
  value = keeperhub_workflow.rebalance.id
}
