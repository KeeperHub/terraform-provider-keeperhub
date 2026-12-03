---
page_title: "Getting started"
subcategory: ""
description: |-
  Create an API key, configure the provider, export a workflow from the editor and apply it.
---

# Getting started

This guide puts a KeeperHub workflow in Terraform. You create an API key, configure the
provider, export a workflow from the editor and apply it as a new workflow.

You need:

- Terraform v1.5 or later, or OpenTofu.
- The admin or owner role in your KeeperHub organization, to create an API key.

## Create an API key

1. In KeeperHub, open **Settings** and go to **API keys**, under Developer.
2. Under **Organisation keys**, create a key. Name it after where it will be used, such as
   `terraform`.
3. Under Permissions, select both read and write.
4. Copy the key. It starts with `kh_` and is shown only once.

The key belongs to the organization you created it in, and everything the provider does happens
in that organization. To work with more than one organization, see
[multiple organizations](https://registry.terraform.io/providers/keeperhub/keeperhub/latest/docs#multiple-organizations).

A key with only the read permission can run `terraform plan` but not `terraform apply`. Use one
for jobs that only plan, as described in [Running in CI](running-in-ci).

## Configure the provider

Give the provider the key through the environment, so it never lands in your files:

```shell
export KEEPERHUB_API_KEY="kh_..."
```

The provider talks to `app.keeperhub.com` by default, so the provider block can stay empty.

## Export a workflow

Build the workflow in the KeeperHub editor as usual, or open one you already have, and save it.
Then click the download icon in the editor toolbar, **Export workflow as JSON**. The browser
saves a file named after the workflow, such as `treasury-rebalance.workflow.json`. Put it next to
your Terraform files.

```json
{
  "version": 1,
  "exportedAt": "2026-01-15T09:00:00.000Z",
  "workflow": {
    "name": "Treasury rebalance",
    "description": "Checks the treasury wallet every hour."
  },
  "nodes": [
    {
      "id": "trigger-1",
      "type": "trigger",
      "position": { "x": 100, "y": 100 },
      "data": {
        "type": "trigger",
        "label": "Every hour",
        "config": {
          "triggerType": "Schedule",
          "scheduleCron": "0 * * * *",
          "scheduleTimezone": "UTC"
        }
      }
    },
    {
      "id": "balance-1",
      "type": "action",
      "position": { "x": 100, "y": 250 },
      "data": {
        "type": "action",
        "label": "Check balance",
        "config": {
          "actionType": "web3/check-balance",
          "network": "1",
          "address": "0x000000000000000000000000000000000000dEaD"
        }
      }
    }
  ],
  "edges": [
    { "id": "edge-1", "source": "trigger-1", "target": "balance-1" }
  ],
  "integrationBindings": []
}
```

The provider uses only the `nodes` and `edges` arrays of the file. The other fields, such as the
name in `workflow`, are ignored: the name and the other settings live in the Terraform
configuration.

The export leaves out the ID of any connection a step uses, such as a wallet or a Slack
workspace, so the file can be shared safely. If a step in your workflow uses one, add the ID
back as `integrationId` in that step's `config`. Credentials themselves stay in KeeperHub and never
go in the file. [Importing existing workflows](importing-workflows#connections-a-step-uses)
shows where to find the ID.

## Write the configuration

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

`key` is the workflow's stable name: Terraform finds the workflow by it, and it must be unique
in the organization. Use up to 128 lower case letters, digits, `.`, `_`, `-` and `/`, starting
with a letter or digit, such as `treasury/rebalance`. Changing it later renames the workflow in place and keeps its run history.

Terraform creates a new workflow. The workflow you exported stays as it is, next to the new one.
To have Terraform take over the workflow you exported instead, follow
[Importing existing workflows](importing-workflows).

## Apply

Install the provider from the registry:

```shell
terraform init
```

With OpenTofu, run `tofu init`, then `tofu plan` and `tofu apply` in the steps below.

Review the plan:

```shell
terraform plan
```

```
Terraform will perform the following actions:

  # keeperhub_workflow.rebalance will be created
  + resource "keeperhub_workflow" "rebalance" {
      + content_hash             = (known after apply)
      + created_at               = (known after apply)
      + definition               = jsonencode(
            {
              + edges = [
                  + {
                      + id     = "edge-1"
                      + source = "trigger-1"
                      + target = "balance-1"
                    },
                ]
              + nodes = [
                  # (the two nodes of the file)
                ]
            }
        )
      + description              = "Checks the treasury wallet every hour."
      + disabled_reason          = (known after apply)
      + enabled                  = false
      + etag                     = (known after apply)
      + id                       = (known after apply)
      + key                      = "treasury/rebalance"
      + name                     = "Treasury rebalance"
      + purge_history_on_destroy = false
      + updated_at               = (known after apply)
      + workflow_type            = (known after apply)
    }

Plan: 1 to add, 0 to change, 0 to destroy.
```

Each plan also sends the definition to KeeperHub to be checked, without saving it. A definition
KeeperHub would refuse or rewrite fails the plan with an error on `definition` that names the
JSON path and what to change. A definition KeeperHub would complete, for example a step without a
`label`, fails the same way and shows the complete form to copy into the file.

Apply it:

```shell
terraform apply
```

```
keeperhub_workflow.rebalance: Creating...
keeperhub_workflow.rebalance: Creation complete after 1s [id=wf_123]

Apply complete! Resources: 1 added, 0 changed, 0 destroyed.
```

The workflow now shows up in KeeperHub. A new workflow starts disabled. Turn it on in the app,
or add `enabled = true` to the resource and apply again. Leaving `enabled` unset lets the app
control it; [Drift and conflicts](drift-and-conflicts#enabled-set-or-unset) explains the
difference.

## Make a change

Edit the configuration or the JSON file, then plan again. Renaming the workflow, for example,
plans an update in place:

```
  # keeperhub_workflow.rebalance will be updated in-place
  ~ resource "keeperhub_workflow" "rebalance" {
      ~ content_hash             = "8f2c..." -> (known after apply)
      + disabled_reason          = (known after apply)
      ~ etag                     = "\"8f2c...-1767000000000\"" -> (known after apply)
        id                       = "wf_123"
      ~ name                     = "Treasury rebalance" -> "Treasury rebalance (hourly)"
      ~ updated_at               = "2026-01-15T09:05:00.000Z" -> (known after apply)
      ~ workflow_type            = "read" -> (known after apply)
        # (5 unchanged attributes hidden)
    }

Plan: 0 to add, 1 to change, 0 to destroy.
```

`content_hash`, `etag`, `updated_at` and `workflow_type` are set by KeeperHub, so every change
shows them as known after apply.

Moving steps around in the editor, a step's last run status and the formatting of the JSON file
never show up as a change. A change someone makes in the editor to anything Terraform manages
does, and the next apply puts your configuration back. See
[Drift and conflicts](drift-and-conflicts).

## Next steps

- [Importing existing workflows](importing-workflows) to manage the workflows you already have.
- [Running in CI](running-in-ci) to plan on pull requests and apply on merge.
- The [`keeperhub_workflow` resource](../resources/workflow) for every argument.
