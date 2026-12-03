data "keeperhub_action_schema" "read_contract" {
  action_type = "web3/read-contract"
}

output "read_contract_required_fields" {
  value = keys(data.keeperhub_action_schema.read_contract.required_fields)
}
