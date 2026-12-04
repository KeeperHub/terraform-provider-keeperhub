terraform {
  required_providers {
    keeperhub = {
      source = "keeperhub/keeperhub"
    }
  }
}

variable "acme_api_key" {
  type      = string
  sensitive = true
}

variable "acme_labs_api_key" {
  type      = string
  sensitive = true
}

provider "keeperhub" {
  alias   = "acme"
  api_key = var.acme_api_key
}

provider "keeperhub" {
  alias   = "acme_labs"
  api_key = var.acme_labs_api_key
}

# The same definition file, deployed to two organizations.
resource "keeperhub_workflow" "rebalance_acme" {
  provider   = keeperhub.acme
  key        = "treasury/rebalance"
  name       = "Treasury rebalance"
  definition = file("${path.module}/treasury-rebalance.workflow.json")
}

resource "keeperhub_workflow" "rebalance_acme_labs" {
  provider   = keeperhub.acme_labs
  key        = "treasury/rebalance"
  name       = "Treasury rebalance"
  definition = file("${path.module}/treasury-rebalance.workflow.json")
}
