---
page_title: "KeeperHub Provider"
description: |-
    Manages KeeperHub workflows and reads KeeperHub platform data.
---

# KeeperHub Provider

The KeeperHub provider keeps your [KeeperHub](https://keeperhub.com) workflows in code. Write a
workflow's settings in Terraform, keep its definition in a JSON file next to them, and review
every change as a plan before it reaches KeeperHub. It works with Terraform and OpenTofu.

With the provider you can manage:

- Workflows, with `keeperhub_workflow`.
- Projects and tags that group workflows, with `keeperhub_project` and `keeperhub_tag`.
- A workflow's failure alert settings, with `keeperhub_workflow_failure_alert`.

Data sources look up workflows, projects, tags, integrations (the connections a workflow uses,
such as a wallet or a Slack workspace), action types and the chains KeeperHub supports.

## Guides

- [Getting started](guides/getting-started): create an API key, export a workflow from the
  editor and apply it.
- [Importing existing workflows](guides/importing-workflows): bring a workflow built in the
  editor under Terraform.
- [Drift and conflicts](guides/drift-and-conflicts): what shows up as a change, and what happens
  when someone edits a workflow while Terraform is working on it.
- [Running in CI](guides/running-in-ci): plan on pull requests and apply on merge.

## Quick start

```terraform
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
```

```shell
export KEEPERHUB_API_KEY="kh_..."
terraform init
terraform apply
```

The [getting started guide](guides/getting-started) walks through each step.

## Authentication

The provider signs in with an organization API key. To create one, open **Settings** in
KeeperHub and go to **API keys**, under Developer. Under **Organisation keys**, create a key and,
under Permissions, select both read and write. Only organization admins and owners can create
API keys, and a new key is shown once, so copy it when it appears.

A key with only the read permission can run `terraform plan`, but not `terraform apply`. That
makes it a good fit for jobs that only plan, such as checks on pull requests.

Give the key to the provider with the `KEEPERHUB_API_KEY` environment variable, or with the
`api_key` argument. Keep it out of version control: prefer the environment variable or a
sensitive input variable. When `KEEPERHUB_API_KEY` is not set, the provider also reads
`KH_API_KEY`, the variable the `kh` CLI uses.

The provider talks to `app.keeperhub.com`. Set `host`, or `KEEPERHUB_HOST`, only to reach a
different KeeperHub server. A host must use https; http is only accepted for a loopback address
(`localhost`, `127.0.0.0/8` or `::1`), such as a local development server. When a server sits
behind a proxy that needs its own credentials, pass them in `headers`.

Surrounding whitespace is removed from the API key, the host and every header value, so a value
read with `file()` works as it is. The provider makes no request while it is configured; the
first request happens when a data source or resource is read.

## Multiple organizations

An API key belongs to one organization, and the provider acts on that organization. To manage
several organizations from one configuration, add one provider block per organization with an
`alias`, each with its own API key, and pick the provider on each resource:

```terraform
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
```

A workflow key only has to be unique within its organization, so both workflows can use
`treasury/rebalance`.

## Example Usage

```terraform
terraform {
  required_providers {
    keeperhub = {
      source = "keeperhub/keeperhub"
    }
  }
}

# The API key is usually read from the KEEPERHUB_API_KEY environment variable.
provider "keeperhub" {}
```

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `api_key` (String, Sensitive) KeeperHub API key used as a Bearer token. API keys are scoped to one organization, so every request acts on that organization. Can also be set with the KEEPERHUB_API_KEY environment variable, or KH_API_KEY as the kh CLI uses. One of them is required. Surrounding whitespace, such as the newline a key read with file() keeps, is removed.
- `headers` (Map of String, Sensitive) Extra HTTP headers sent on every request, for example the credentials an access proxy in front of KeeperHub expects. Cloudflare Access credentials are also read from the environment: KEEPERHUB_CF_ACCESS_CLIENT_ID and KEEPERHUB_CF_ACCESS_CLIENT_SECRET (both required) are sent as CF-Access-Client-Id and CF-Access-Client-Secret, and KEEPERHUB_CF_AUTHORIZATION is sent as the CF_Authorization cookie. A header set here wins over one from the environment with the same name. Surrounding whitespace, such as the newline a value read with file() keeps, is removed from every value; a header set here that is left empty is an error, and an empty environment variable counts as unset. Authorization, User-Agent and KeeperHub-Version are set by the provider and cannot be overridden.
- `host` (String) KeeperHub host or base URL, for example app.keeperhub.com or https://keeperhub.example.com. A host without a scheme uses https. http is only accepted for a loopback address (localhost, 127.0.0.0/8 or ::1), and credentials (user:password@) are rejected. Can also be set with the KEEPERHUB_HOST environment variable, or KH_HOST as the kh CLI uses. Defaults to app.keeperhub.com.
