data "keeperhub_integration" "slack" {
  type = "slack"
  name = "Acme Slack"
}

data "keeperhub_integration" "wallet" {
  type = "web3"
  name = "Treasury wallet"
}

output "wallet_address" {
  value = data.keeperhub_integration.wallet.address
}
