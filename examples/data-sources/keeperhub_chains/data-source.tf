data "keeperhub_chains" "all" {}

output "mainnet_chain_ids" {
  value = [for c in data.keeperhub_chains.all.chains : c.chain_id if !c.is_testnet]
}
