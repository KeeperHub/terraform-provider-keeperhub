---
page_title: "Importing existing workflows"
subcategory: ""
description: |-
  Bring a workflow built in the KeeperHub editor under Terraform without recreating it.
---

# Importing existing workflows

Importing hands a workflow you already have to Terraform. The workflow keeps its ID, its run
history and its trigger; from then on, Terraform plans and applies its changes.

Terraform finds a workflow by its key, the stable name that `key` holds in the configuration. A
workflow built in the editor has no key until you give it one.

## Give the workflow a key

1. Open the workflow in the KeeperHub editor.
2. With no step selected, the **Properties** panel shows the workflow's own settings. Enter a
   key in the **Key** field, such as `treasury/rebalance`.
3. Save the workflow.

A key is unique within the organization. Use up to 128 lower case letters, digits, `.`, `_`,
`-` and `/`, starting with a letter or digit. A workflow that Terraform created already has one.

## Write the configuration

Export the workflow with the download icon in the editor toolbar, **Export workflow as JSON**,
and save the file next to your Terraform files. Then write a resource with the same key and the
same settings the workflow has in KeeperHub:

```terraform
import {
  to = keeperhub_workflow.rebalance
  id = "treasury/rebalance"
}

resource "keeperhub_workflow" "rebalance" {
  key         = "treasury/rebalance"
  name        = "Treasury rebalance"
  description = "Checks the treasury wallet every hour."
  definition  = file("${path.module}/treasury-rebalance.workflow.json")
}
```

Leave `enabled` out to keep the workflow on or off as it is now. Set `project_id` and `tag_id`
when the workflow is in a project or has a tag; the `keeperhub_project` and `keeperhub_tag` data
sources find their IDs by name.

## Import with an import block

In Terraform v1.5 and later, and in OpenTofu, the `import` block above imports the workflow as
part of a normal plan and apply. Its `id` is the workflow's key. Run a plan:

```
  # keeperhub_workflow.rebalance will be imported
    resource "keeperhub_workflow" "rebalance" {
        content_hash             = "5d1e..."
        created_at               = "2026-01-10T14:20:00.000Z"
        definition               = jsonencode(
            {
                # (the stored definition)
            }
        )
        description              = "Checks the treasury wallet every hour."
        enabled                  = true
        etag                     = "\"5d1e...-1767000000000\""
        id                       = "wf_123"
        key                      = "treasury/rebalance"
        name                     = "Treasury rebalance"
        purge_history_on_destroy = false
        updated_at               = "2026-01-12T08:00:00.000Z"
        workflow_type            = "read"
    }

Plan: 1 to import, 0 to add, 0 to change, 0 to destroy.
```

`1 to import` and `0 to change` mean the configuration matches the workflow. Apply it:

```
keeperhub_workflow.rebalance: Importing... [id=treasury/rebalance]
keeperhub_workflow.rebalance: Import complete [id=treasury/rebalance]

Apply complete! Resources: 1 imported, 0 added, 0 changed, 0 destroyed.
```

The `import` block does nothing once the workflow is in state, so you can remove it after the
apply or keep it as a record.

## Import with the CLI

The `terraform import` command does the same in one step, without an `import` block:

```shell
# Import the workflow that holds the key treasury/rebalance.
terraform import keeperhub_workflow.rebalance treasury/rebalance
```

```
keeperhub_workflow.rebalance: Importing from ID "treasury/rebalance"...
keeperhub_workflow.rebalance: Import prepared!
  Prepared keeperhub_workflow for import
keeperhub_workflow.rebalance: Refreshing state... [id=wf_123]

Import successful!
```

Run `terraform plan` afterwards. It should report no changes.

When no workflow holds the key, the import fails:

```
Error: Unable to import the KeeperHub workflow

No live KeeperHub workflow holds the key "treasury/rebalance".

HTTP 404: not_found: Workflow not found
```

Check the key in the workflow's Properties panel, and that the API key belongs to the same
organization as the workflow.

## When the plan shows differences

A plan that imports and also changes the workflow means the configuration does not match it
yet. Applying it would change the workflow to match your files. Before you apply, make the
configuration match, until the plan reads `0 to change`.

### Settings

A difference on `name`, `description`, `project_id`, `tag_id` or `enabled` shows the value the
workflow has on the left:

```
  # keeperhub_workflow.rebalance will be updated in-place
  # (imported from "treasury/rebalance")
  ~ resource "keeperhub_workflow" "rebalance" {
      ~ content_hash             = "5d1e..." -> (known after apply)
      + disabled_reason          = (known after apply)
      ~ etag                     = "\"5d1e...-1767000000000\"" -> (known after apply)
        id                       = "wf_123"
        name                     = "Treasury rebalance"
      - project_id               = "proj_123" -> null
      ~ updated_at               = "2026-01-12T08:00:00.000Z" -> (known after apply)
      ~ workflow_type            = "read" -> (known after apply)
        # (5 unchanged attributes hidden)
    }

Plan: 1 to import, 0 to add, 1 to change, 0 to destroy.
```

Copy that value into the configuration, here `project_id = "proj_123"`.

### Connections a step uses

The export leaves out the ID of any connection a step uses, such as a wallet or a Slack
workspace, so the file can be shared safely. The plan then shows that the ID would be removed:

```
                      ~ data     = {
                          ~ config = {
                              - integrationId = "int_123"
                                # (3 unchanged attributes hidden)
                            }
                            # (2 unchanged attributes hidden)
                        }
                        id       = "notify-1"
```

Add it back to that step's `config` in the JSON file:

```json
"config": {
  "actionType": "slack/send-message",
  "integrationId": "int_123",
  ...
}
```

The `keeperhub_integration` data source also finds a connection's ID by its type and name.
Credentials stay in KeeperHub; only the ID goes in the file.

### Values KeeperHub fills in

When KeeperHub would complete the definition on save, for example by adding a missing `label`
to a step, the plan fails instead, because the stored workflow would never match the file:

```
Error: KeeperHub would not save this workflow definition

KeeperHub completes this definition when it saves it, so what it stores would
differ from the file and every later plan would show a change. Add these to
the file, or copy the canonical form: nodes[0].data.label (added),
nodes[1].data.label (added).

Canonical form:
{
  "nodes": [
  ...
```

Add the listed fields to the file, or replace the file's `nodes` and `edges` with the canonical
form from the message.

### Start from the stored definition

Instead of the export, you can start from the definition exactly as KeeperHub stores it,
connection IDs included. Read it with the `keeperhub_workflow` data source and an output:

```terraform
data "keeperhub_workflow" "rebalance" {
  key = "treasury/rebalance"
}

output "rebalance_definition" {
  value = data.keeperhub_workflow.rebalance.definition
}
```

Add them before the resource that reads the file, since `file()` needs the file to exist. Run
`terraform apply` to read the definition, save it with
`terraform output -raw rebalance_definition > treasury-rebalance.workflow.json`, then remove the
data source and the output.

## Projects, tags and failure alerts

Projects and tags are imported by their ID, and a workflow's failure alert settings by the ID of
the workflow:

```shell
terraform import keeperhub_project.treasury proj_123
terraform import keeperhub_tag.production tag_123
terraform import keeperhub_workflow_failure_alert.rebalance wf_123
```

The `keeperhub_project` and `keeperhub_tag` data sources find a project's or a tag's ID by name,
and a managed or imported workflow exposes its own as `id`.
