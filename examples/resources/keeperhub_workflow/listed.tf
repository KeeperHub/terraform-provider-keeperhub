resource "keeperhub_workflow" "price_check" {
  key        = "treasury/price-check"
  name       = "Price check"
  definition = file("${path.module}/workflow.json")

  # Publishes the workflow for agents to call at its slug.
  is_listed           = true
  listed_slug         = "treasury-price-check"
  price_usdc_per_call = "0.05"
  input_schema = jsonencode({
    type = "object"
    properties = {
      threshold = { type = "number" }
    }
  })
}
