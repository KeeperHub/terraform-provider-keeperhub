terraform {
  required_providers {
    keeperhub = {
      source = "keeperhub/keeperhub"
    }
  }
}

# The API key is usually read from the KEEPERHUB_API_KEY environment variable.
provider "keeperhub" {}
