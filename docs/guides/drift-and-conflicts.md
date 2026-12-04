---
page_title: "Drift and conflicts"
subcategory: ""
description: |-
  What shows up as a change in a plan, what never does, and what happens when a workflow is edited while Terraform works on it.
---

# Drift and conflicts

A workflow under Terraform can still be opened and edited in the KeeperHub editor. This guide
explains what Terraform treats as a change, how edits made in the app show up, and what happens
when someone edits a workflow between a plan and its apply.

## What counts as a change

Every refresh reads the workflow from KeeperHub and compares it with the configuration. These
are compared:

- `key`, `name`, `description`, `project_id` and `tag_id`.
- `enabled`, when the configuration sets it. See [enabled set or unset](#enabled-set-or-unset).
- The definition, compared by structure. For each step (node): its `id`, its `type` and its
  `data`. For each connection between steps (edge): its `id`, `source`, `target`,
  `sourceHandle`, `targetHandle` and `data`. Arrays keep their order, and numbers are compared
  by value.

## What never counts as a change

- Where the steps sit on the canvas (`position`). Rearranging a workflow in the editor leaves
  the plan empty.
- A step's last run status (`data.status`).
- Formatting of the JSON file: indentation, whitespace and key order.
- Fields outside `nodes` and `edges`, such as the ones an editor export adds.
- Other display-only keys the editor keeps on steps and edges, such as an edge's style.

When there is a real change to the definition, the plan prints the whole definition, so
positions and run status can appear next to it:

```
      ~ definition               = jsonencode(
          ~ {
              ~ nodes = [
                  ~ {
                      ~ data     = {
                          ~ config = {
                              ~ address    = "0x1111111111111111111111111111111111111111" -> "0x000000000000000000000000000000000000dEaD"
                                # (2 unchanged attributes hidden)
                            }
                          - status = "idle"
                            # (2 unchanged attributes hidden)
                        }
                        id       = "balance-1"
                      ~ position = {
                          ~ x = 100 -> 240
                          ~ y = 250 -> 210
                        }
                        # (1 unchanged attribute hidden)
                    },
```

Here the address is the change. The apply saves the file as it is, positions included.

## Changes made in the app

A change made in the editor or through the API to anything Terraform compares shows up in the
next plan as a difference, with the value in KeeperHub on the left and your configuration on
the right. `terraform apply` puts your configuration back.

To keep a change someone made in the app, copy it into your files before you apply: export the
workflow again, or edit the JSON file by hand, until the plan is empty.

A key renamed in the app shows up as a change on `key`, and the apply renames it back in place.
A workflow deleted outside Terraform is dropped from state, and the next apply creates it again
as a new workflow with a new ID.

## Conflicts between plan and apply

Terraform sends the version of the workflow it last read with every write. When someone changes
the workflow after Terraform read it and before the apply writes, KeeperHub refuses the write and
nothing is overwritten:

```
Error: Unable to update the KeeperHub workflow

The workflow was changed outside Terraform since the last refresh, so Terraform did not
overwrite it. Run terraform plan again to see the change, then apply.
```

This happens most often with a saved plan (`terraform plan -out`) that is applied later, or
when someone saves the workflow in the editor during a long apply. To resolve it:

1. Run `terraform plan` again. It reads the workflow as it is now and shows the difference.
2. Decide which version wins. To keep yours, apply the new plan. To keep the edit made in the
   app, copy it into your files first.

Failure alert settings use the same check. Projects and tags have no version in KeeperHub, so
an apply overwrites a change made to them in the app after the plan.

## Key conflicts

Creating a workflow never takes over an existing one. When another workflow in the
organization already holds the key, the apply fails:

```
Error: Workflow key already in use

A KeeperHub workflow already holds the key "treasury/rebalance", and Terraform does
not take over an existing workflow on create. To manage it with Terraform,
import it:

  terraform import keeperhub_workflow.<name> treasury/rebalance
```

Import that workflow, as described in [Importing existing workflows](importing-workflows), or
choose another key. If an earlier apply was interrupted after it created the workflow, importing
it is safe. Renaming a workflow to a key another workflow holds fails the same way, and nothing
changes.

## enabled set or unset

`enabled` decides whether the workflow runs on its trigger. Terraform can own it, or leave it to
the app.

Leave it unset to let the app control it:

```terraform
resource "keeperhub_workflow" "rebalance" {
  key        = "treasury/rebalance"
  name       = "Treasury rebalance"
  definition = file("${path.module}/treasury-rebalance.workflow.json")
}
```

Terraform then keeps whatever value the workflow has. Turning it on or off in the app is not
drift, and a change to another argument keeps the current value. A new workflow starts
disabled, and an imported one stays as it is.

Set it to have Terraform own it:

```terraform
resource "keeperhub_workflow" "rebalance" {
  key        = "treasury/rebalance"
  name       = "Treasury rebalance"
  enabled    = true
  definition = file("${path.module}/treasury-rebalance.workflow.json")
}
```

A workflow turned off in the app then shows up as a difference, and the next apply turns it back
on:

```
      ~ enabled                  = false -> true
```

This includes a workflow that KeeperHub turned off itself because its failure alert settings say
to disable it after repeated failures; `disabled_reason` then reads `failure_alert`. If you use
that setting, leave `enabled` unset so an apply does not turn the workflow back on before you
have looked at the failures.

Removing `enabled` from the configuration later hands it back to the app without changing it.

## Checks during the plan

Each plan sends the definition to KeeperHub to be checked, without saving it.

- When the plan creates or changes the workflow, a definition KeeperHub would refuse, rewrite or
  complete fails the plan with an error on `definition`, naming the JSON path and what to
  change.
- When the plan leaves the workflow as it is, the same findings are warnings: the stored
  workflow keeps running, and the next change to it fails until the file is fixed.
- Deprecated actions are always reported as warnings.

The check needs an API key with the write permission. With a read-only key, the plan shows a
warning that the definition could not be checked, and KeeperHub checks it when the change is
applied.
