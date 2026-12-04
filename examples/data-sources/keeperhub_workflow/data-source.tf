data "keeperhub_workflow" "low_balance" {
  key = "treasury/low-balance-alert"
}

output "low_balance_enabled" {
  value = data.keeperhub_workflow.low_balance.enabled
}
