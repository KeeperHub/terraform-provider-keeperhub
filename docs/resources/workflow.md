---
page_title: "keeperhub_workflow Resource - keeperhub"
subcategory: ""
description: |-
  Manages a KeeperHub workflow, identified by its key.
---

# keeperhub_workflow (Resource)

Manages a KeeperHub workflow, identified by its key. A workflow kept in Terraform is planned, diffed and applied like
any other resource, and changes made in the KeeperHub editor show up as drift.

## Example Usage

```terraform
resource "keeperhub_workflow" "low_balance" {
  key         = "treasury/low-balance-alert"
  name        = "Low balance alert"
  description = "Checks the treasury wallet every hour."
  # Set enabled to manage it here, or leave it unset to let the app control it.
  enabled = true

  # An editor export works as is for a workflow without connections.
  definition = file("${path.module}/workflow.json")
}
```

The `workflow.json` file next to it holds a schedule trigger, a balance check and a condition:

```json
{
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
    },
    {
      "id": "condition-1",
      "type": "action",
      "position": { "x": 100, "y": 400 },
      "data": {
        "type": "action",
        "label": "Balance is low",
        "config": {
          "actionType": "Condition",
          "condition": "{{@balance-1:Check balance.balance}} < 1",
          "conditionConfig": {
            "group": {
              "id": "group-1",
              "logic": "AND",
              "rules": [
                {
                  "id": "rule-1",
                  "leftOperand": "{{@balance-1:Check balance.balance}}",
                  "operator": "<",
                  "rightOperand": "1"
                }
              ]
            }
          }
        }
      }
    }
  ],
  "edges": [
    { "id": "edge-1", "source": "trigger-1", "target": "balance-1" },
    { "id": "edge-2", "source": "balance-1", "target": "condition-1" }
  ]
}
```

## The definition

`definition` takes the workflow graph as a JSON object. Only its `nodes` and `edges` arrays are
used, so a file exported from the workflow editor can be passed with `file()` as it is: any other
top-level field in it, such as a name, is ignored. Set the name and the other settings with the
resource's own arguments.

Two definitions are the same when their nodes have the same `id`, `type` and `data` (apart from
`data.status`) and their edges have the same `id`, `source`, `target`, `sourceHandle`,
`targetHandle` and `data`. Key order, whitespace, node positions, the last run status and other
editor-only keys never cause a difference, so moving nodes around in the editor or reformatting
the file leaves the plan empty.

Each plan sends the definition to KeeperHub to be checked without saving it. KeeperHub stores
every definition in a canonical form, so the check finds two kinds of problems:

- A value KeeperHub would rewrite or refuse, such as an unknown condition operator. The message
  names the JSON path, the reason and the expected value.
- A value KeeperHub would add, such as a missing node `label` or a missing condition group or
  rule `id`. The stored workflow would then never match the file. The message lists each path and,
  for a small workflow, shows the canonical form to copy into the file.

When the plan creates or changes the workflow, these fail the plan with an error on `definition`.
When the plan leaves the workflow as it is, they are warnings: the stored workflow keeps running,
and the next change to it fails until the file is fixed. Deprecated actions are always reported
as warnings. A number too large for KeeperHub to store, such as `1e400`, is refused before
anything is sent.

The check needs an API key that can write workflows. When the check is refused, because the key
can only read or an access proxy in front of the host refused the request, the plan shows a
warning that the definition could not be checked, and KeeperHub checks it when the change is
applied.

Nodes that use an integration, such as a wallet or a messaging service, reference it by its ID in
the node's configuration (`integrationId`). Credentials stay in KeeperHub and never belong in the
definition. The editor's export leaves these IDs out, so add `integrationId` back to each node
that uses one; the [importing guide](../guides/importing-workflows#connections-a-step-uses) shows
where to find it.

## Drift

Every refresh reads the workflow by its ID. A change made outside Terraform, in the editor or
through the API, shows up in the next plan as a difference on the attributes it touched, and
`terraform apply` puts the configured values back. A key renamed in the editor shows up as a
change on `key`, which is renamed back in place. An `enabled` or a listing argument left unset is
the exception, as described below.

A workflow deleted outside Terraform is removed from state, and the next plan creates it again.

## Changes between plan and apply

Terraform sends the version it last read (`etag`) with every write. When someone changes the
workflow after Terraform refreshed it and before the apply writes, KeeperHub refuses the write and
nothing is overwritten. The apply fails with a message that the workflow was changed outside
Terraform since the last refresh. Run `terraform plan` again to see the change, then apply.

## Workflows turned on and off in the app

Leave `enabled` unset to let the app control it:

```terraform
resource "keeperhub_workflow" "low_balance" {
  key        = "treasury/low-balance-alert"
  name       = "Low balance alert"
  definition = file("${path.module}/workflow.json")
}
```

Terraform then keeps the value the workflow has. Turning it on or off in the app is not drift,
and a change to another argument sends the workflow's current value, since every write replaces
the whole workflow. A new workflow starts disabled, and an imported one stays as it is. A
workflow Terraform creates again, after it was deleted outside Terraform or replaced, also starts
disabled.

Set `enabled` to have Terraform manage it. A workflow turned on or off in the app then shows up
as a difference, and the next apply puts the configured value back. Removing `enabled` from the
configuration later hands it back to the app without changing it.

## Listing the workflow

Set `is_listed`, `listed_slug`, `price_usdc_per_call` and `input_schema` to publish the workflow
for agents to call:

```terraform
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
```

Listing needs a slug and an input schema, and the plan fails when either is missing.
`price_usdc_per_call` is a string, so no digit is lost, and `"0.05"` and `"0.050"` are the same
price; set it to `"0"` for a free workflow. `input_schema` is compared as JSON, so key order and
whitespace never cause a difference.

The slug cannot change while the workflow is listed, since callers reach it by that slug, and a
plan that changes it on a listed workflow fails. To move the workflow to another slug, set
`is_listed = false` together with the new slug and apply, which unlists it first, then set
`is_listed = true` and apply again.

KeeperHub never frees a slug: once a workflow has been listed under it, the slug stays reserved,
even after the workflow is deleted. Destroying a listed workflow and applying it again therefore
needs a new `listed_slug`. A `terraform destroy` followed by an apply with the same slug fails
with "This slug is already in use".

Like `enabled`, each listing argument can be left unset to let the app control it. Terraform then
keeps the value the workflow has, and a change made in the app is not drift. Removing an argument
from the configuration later hands it back to the app without changing it, so to unlist the
workflow through Terraform, set `is_listed = false` rather than removing it.

A change to the definition replaces the workflow by key and leaves its listing alone, and a
listing change is sent after it in a separate request. When the definition is saved and the
listing is then refused, the state keeps the saved definition, and the next plan shows only the
listing change. A new workflow whose listing is refused stays in state marked as tainted, so the
next apply replaces it.

## Creating and deleting

Creating a workflow never takes over an existing one: when a workflow already holds the key, the
apply fails and asks you to import it. Changing `key` renames the workflow in place and keeps its
ID and run history.

Destroying a workflow deletes it and keeps its run history. Set `purge_history_on_destroy = true`
to delete the history too.

When a definition holds values known only at apply, such as an attribute of another resource, the
plan cannot check it, and a definition KeeperHub rejects fails the apply instead. The workflow is
then not created, but `terraform destroy` plans it again before it destroys anything and stops on
the same check, leaving the other resources in place. Fix the definition, or run
`terraform destroy -refresh=false`, which skips that plan.

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `definition` (String) The workflow graph as JSON: an object with `nodes` and `edges` arrays. Other top-level fields are ignored, and node positions, `data.status` and other editor-only keys never cause a difference. An editor export works as is for a workflow without connections. The export leaves out the connection a node uses, so set `integrationId` in that node's configuration, for example from the `keeperhub_integration` data source, or start from the stored definition through the `keeperhub_workflow` data source. Credentials never belong here.
- `key` (String) Stable name of the workflow, unique among the organization's workflows, such as `payments/settle-invoices`. Use 1 to 128 of a-z, 0-9, `.`, `_`, `/` and `-`, starting with a letter or digit; no segment between slashes may be empty, `.` or `..`. Changing it renames the workflow in place.
- `name` (String) Display name of the workflow.

### Optional

- `description` (String) Description of the workflow.
- `enabled` (Boolean) Whether the workflow runs on its trigger. Leave it unset to let the app control it: Terraform then keeps the value the workflow has, and a new workflow starts disabled.
- `input_schema` (String) JSON schema object of the input a call to the listed workflow takes, or null. Use `jsonencode({ type = "object" })` for a workflow that takes no input. Key order and whitespace never cause a difference. Leave it unset to keep the workflow's schema.
- `is_listed` (Boolean) Whether the workflow is listed: published at `listed_slug` for agents to call. Listing needs `listed_slug` and `input_schema`, and an API key cannot list a workflow with a step that sends from the organization's wallet. Leave it unset to let the app control it: Terraform then keeps the value the workflow has, and a new workflow starts unlisted.
- `listed_slug` (String) Slug a listed workflow is called by, such as `low-balance-alert`. It cannot change while the workflow is listed. KeeperHub never frees a slug once a workflow was listed under it, even after the workflow is deleted, so a listed workflow that is destroyed and created again needs a new slug. KeeperHub checks it when it is saved, and refuses a reserved word or a slug another workflow uses. To move a listed workflow to another slug, set `is_listed = false` with the new slug and apply, then list it again. Leave it unset to keep the workflow's slug.
- `price_usdc_per_call` (String) Price of one call to the listed workflow in USDC, as a decimal string such as `"0.05"`, or null. `"0"` is free. A string keeps every digit, and `"0.05"` and `"0.050"` are the same price. Leave it unset to keep the workflow's price.
- `project_id` (String) ID of the project the workflow belongs to. Leave it unset for no project.
- `purge_history_on_destroy` (Boolean) Whether destroying the workflow also deletes its run history. Defaults to false, which keeps the history.
- `tag_id` (String) ID of the tag on the workflow. Leave it unset for no tag.

### Read-Only

- `content_hash` (String) Server-side hash of the workflow definition.
- `created_at` (String) When the workflow was created, in RFC 3339 format.
- `disabled_reason` (String) Why the server turned the workflow off, such as `failure_alert`, or null.
- `etag` (String) Version of the workflow on the server. Sent as If-Match with every write, so a change made outside Terraform is never overwritten.
- `id` (String) KeeperHub identifier of the workflow.
- `updated_at` (String) When the workflow was last changed, in RFC 3339 format.
- `workflow_type` (String) Whether the workflow writes on chain, `read` or `write`, as the server derives it from its actions.

## Import

Import a workflow by its key. In Terraform v1.5.0 and later, use an
[`import` block](https://developer.hashicorp.com/terraform/language/import):

```terraform
import {
  to = keeperhub_workflow.low_balance
  id = "treasury/low-balance-alert"
}
```

The [`terraform import` command](https://developer.hashicorp.com/terraform/cli/commands/import)
also works:

```shell
# Import a workflow by its key.
terraform import keeperhub_workflow.low_balance treasury/low-balance-alert
```

An imported workflow starts with `purge_history_on_destroy` set to false.
