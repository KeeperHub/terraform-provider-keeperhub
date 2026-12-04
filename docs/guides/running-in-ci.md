---
page_title: "Running in CI"
subcategory: ""
description: |-
  Plan KeeperHub workflow changes on pull requests and apply them on merge.
---

# Running in CI

With workflows in git, a pull request can show the plan for a change before anyone merges it,
and the merge can apply it. This guide sets that up with GitHub Actions; the same steps work in
any CI system.

## Before you start

- **Remote state.** CI runners do not keep files between runs, so store Terraform state in a
  [remote backend](https://developer.hashicorp.com/terraform/language/backend) that both jobs
  can reach. The jobs below need that backend's credentials as well as the KeeperHub API key.
- **Two API keys.** Create them in KeeperHub under **Settings**, **API keys**:
  - one with only the read permission, for plans on pull requests;
  - one with the read and write permissions, for applies.

A read-only key can read workflows, projects, tags and the other data the provider looks up, so
`terraform plan` works with it. It cannot write, so an apply with it fails. Keep the read and write key away from jobs that run
code from pull requests.

## Store the keys as secrets

Add both keys as encrypted secrets in your CI system, never in the repository. In GitHub, add
them under the repository's **Settings**, **Secrets and variables**, **Actions**. The example
below uses `KEEPERHUB_API_KEY_READ` for the read-only key and `KEEPERHUB_API_KEY` for the read
and write key. Putting the apply key in a
[deployment environment](https://docs.github.com/actions/deployment/targeting-different-environments/using-environments-for-deployment)
lets you require a review before it is used.

The provider reads the key from the `KEEPERHUB_API_KEY` environment variable, so the provider
block needs no secrets.

## The workflow

This GitHub Actions workflow plans on pull requests and applies on pushes to `main`, for a
Terraform configuration in the `keeperhub/` directory:

```yaml
name: KeeperHub workflows

on:
  pull_request:
    paths: ["keeperhub/**"]
  push:
    branches: [main]
    paths: ["keeperhub/**"]

permissions:
  contents: read

jobs:
  plan:
    if: github.event_name == 'pull_request'
    runs-on: ubuntu-latest
    defaults:
      run:
        working-directory: keeperhub
    env:
      TF_IN_AUTOMATION: "1"
      # A key with only the read permission: enough to plan, not to apply.
      KEEPERHUB_API_KEY: ${{ secrets.KEEPERHUB_API_KEY_READ }}
    steps:
      - uses: actions/checkout@v4
      - uses: hashicorp/setup-terraform@v3
      - run: terraform fmt -check -recursive
      - run: terraform init -input=false
      - run: terraform validate
      - run: terraform plan -input=false -lock=false

  apply:
    if: github.event_name == 'push'
    runs-on: ubuntu-latest
    environment: keeperhub
    concurrency: keeperhub-apply
    defaults:
      run:
        working-directory: keeperhub
    env:
      TF_IN_AUTOMATION: "1"
      # A key with the read and write permissions.
      KEEPERHUB_API_KEY: ${{ secrets.KEEPERHUB_API_KEY }}
    steps:
      - uses: actions/checkout@v4
      - uses: hashicorp/setup-terraform@v3
      - run: terraform init -input=false
      - run: terraform apply -input=false -auto-approve
```

The plan job:

- checks formatting and validates the configuration;
- runs `terraform plan` with the read-only key. `-lock=false` keeps it from taking the state lock,
  so a plan never blocks an apply.

The apply job:

- runs only after a merge, with the read and write key;
- uses a `concurrency` group so two applies never run at the same time.

## What to expect in the plan

With the read-only key, each plan shows a warning titled `Workflow definition not checked` on
the `definition` of every workflow. The plan itself is complete: refreshes, differences and data
sources all work with read access.

The check needs the write permission, so KeeperHub runs it when the apply job saves the
workflow, and a definition it refuses fails the apply with an error on `definition`. To catch
those problems before the merge, run a plan locally with a read and write key.

## When an apply fails

- **The workflow was changed outside Terraform.** Someone edited the workflow in the app
  between the plan and the apply, and KeeperHub refused to overwrite the edit. Run the plan
  again, decide which version wins, and merge a follow-up change. See
  [Drift and conflicts](drift-and-conflicts#conflicts-between-plan-and-apply).
- **The API key is not allowed to do this.** The apply job is using a key without the write
  permission. A key's permissions are fixed when it is created, so create a new one with read
  and write.
- **Workflow key already in use.** The configuration creates a workflow whose key another
  workflow already holds. Import that workflow instead; see
  [Importing existing workflows](importing-workflows).

## Detecting drift

To find edits made in the app between merges, run the plan job on a schedule as well, for
example once a day, with `-detailed-exitcode`. The command exits with code 2 when the plan has
changes, which you can turn into a notification.
