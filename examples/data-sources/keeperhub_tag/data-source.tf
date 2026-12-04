data "keeperhub_tag" "production" {
  name = "production"
}

output "production_tag_id" {
  value = data.keeperhub_tag.production.id
}
