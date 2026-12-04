data "keeperhub_project" "defi" {
  name = "DeFi monitoring"
}

output "defi_workflow_count" {
  value = data.keeperhub_project.defi.workflow_count
}
