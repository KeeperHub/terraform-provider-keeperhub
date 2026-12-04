# Terraform Provider for KeeperHub

The KeeperHub provider lets Terraform and OpenTofu manage [KeeperHub](https://keeperhub.com),
the Web3 workflow automation platform, through its REST API.

Write a workflow's settings in Terraform, keep its definition in a JSON file next to them, and
review every change as a plan before it reaches KeeperHub.

Resources:

- `keeperhub_workflow`: a workflow, identified by its key.
- `keeperhub_project` and `keeperhub_tag`: the projects and tags that group workflows.
- `keeperhub_workflow_failure_alert` and `keeperhub_org_failure_alert`: the failure alert settings
  of a workflow and of the organization.
- `keeperhub_integration`: a connection to an external service, with its credentials as
  write-only arguments that never reach the state (Terraform 1.11 or later).
- `keeperhub_address_book_entry`: a labelled EVM address in the organization's address book.

Data sources: `keeperhub_chains`, `keeperhub_action_schema`, `keeperhub_integration`,
`keeperhub_project`, `keeperhub_tag` and `keeperhub_workflow`.

## Usage

```hcl
terraform {
  required_providers {
    keeperhub = {
      source = "keeperhub/keeperhub"
    }
  }
}

provider "keeperhub" {}

resource "keeperhub_workflow" "rebalance" {
  key        = "treasury/rebalance"
  name       = "Treasury rebalance"
  definition = file("${path.module}/rebalance.workflow.json")
}
```

The reference for every resource and data source, and guides for getting started, importing
existing workflows, drift and conflicts, and running in CI, are on the
[Terraform Registry](https://registry.terraform.io/providers/keeperhub/keeperhub/latest/docs).
The same pages are generated into [docs/](docs/).

## Authentication

The provider authenticates with a KeeperHub API key, sent as a Bearer token. API keys belong to
one organization, so the provider always acts on that organization.

| Setting   | Environment variables                  | Default             |
| --------- | -------------------------------------- | ------------------- |
| `api_key` | `KEEPERHUB_API_KEY`, then `KH_API_KEY` | none, required      |
| `host`    | `KEEPERHUB_HOST`, then `KH_HOST`       | `app.keeperhub.com` |
| `headers` | see below                              | none                |

A value in the provider block wins over the environment, and the `KEEPERHUB_` names win over the
`kh` CLI's `KH_` names. A host must use https; http is only accepted for a loopback address
(`localhost`, `127.0.0.0/8` or `::1`), and a host with `user:password@` is rejected.

`headers` adds HTTP headers to every request, for servers behind an access proxy, and is marked
sensitive. Cloudflare Access credentials are also read from `KEEPERHUB_CF_ACCESS_CLIENT_ID` with
`KEEPERHUB_CF_ACCESS_CLIENT_SECRET`, sent as `CF-Access-Client-Id` and `CF-Access-Client-Secret`,
and from `KEEPERHUB_CF_AUTHORIZATION`, sent as the `CF_Authorization` cookie. An entry in `headers`
with the same name wins. The provider sets `Authorization`, `User-Agent` and `KeeperHub-Version`
itself, and these cannot be overridden.

The provider makes no request while it is configured; the first request happens when a data
source or resource is read.

## Development

Requirements: Go (the version in `go.mod` or newer), Terraform or OpenTofu, and
[golangci-lint](https://golangci-lint.run) v2.

```sh
make build      # go build ./...
make install    # install the provider binary into GOBIN
make lint       # golangci-lint run ./...
make test       # unit tests, including Terraform runs against an in-process fake API
make testacc    # acceptance tests against a live server
make generate   # format examples and regenerate docs/
```

### API client

The provider has no HTTP code of its own. It uses the KeeperHub Go SDK,
`github.com/keeperhub/keeperhub-go`, for requests, retries, redirect handling and errors. `go.mod`
requires a tagged SDK release. To work against a local SDK checkout, use an uncommitted `go.work`
file rather than a `replace` directive.

### Tests

`make test` needs a Terraform binary on `PATH`. The resource and data source tests run real
Terraform plans against an `httptest` server, so they need no KeeperHub account.

Acceptance tests run only with `TF_ACC=1` and talk to a real server:

```sh
export KEEPERHUB_HOST=app.keeperhub.com
export KEEPERHUB_API_KEY=...
# Optional, for servers behind Cloudflare Access.
export KEEPERHUB_CF_ACCESS_CLIENT_ID=...
export KEEPERHUB_CF_ACCESS_CLIENT_SECRET=...
make testacc
```

Projects, tags, integrations and address book entries the acceptance tests create are named with
a `tfacc-` prefix and destroyed at the end. The failure alert test needs an existing workflow on
that server, named by `KEEPERHUB_ACC_WORKFLOW_ID`, and an API key with owner or admin rights; it
changes that workflow's failure alert settings and resets them to follow the organization when it
finishes. Without the variable it is skipped. The organization failure alert test overwrites the
organization's settings and resets them to KeeperHub's defaults, so it runs only with
`KEEPERHUB_ACC_ORG_FAILURE_ALERT=1` and an owner or admin key.

To run them with OpenTofu, set `TF_ACC_TERRAFORM_PATH` to the `tofu` binary and
`TF_ACC_PROVIDER_HOST=registry.opentofu.org`.

### Trying a local build

Build and install the provider, then point Terraform at it with a development override in a CLI
configuration file:

```hcl
provider_installation {
  dev_overrides {
    "keeperhub/keeperhub" = "/path/to/your/GOBIN"
  }
  direct {}
}
```

```sh
make install
TF_CLI_CONFIG_FILE=/path/to/dev.tfrc terraform plan
```

Skip `terraform init` when using `dev_overrides`.

### Documentation

`docs/` is generated by [tfplugindocs](https://github.com/hashicorp/terraform-plugin-docs) from
the schema descriptions, `templates/` and `examples/`. tfplugindocs is pinned in its own module,
`tools/go.mod`, so its dependencies stay out of the provider's `go.mod`. Run `make generate` after changing any of
them and commit the result; CI fails when `docs/` is out of date.

### Releases

Releases are cut by release-please from Conventional Commit messages. Its release pull request
updates `CHANGELOG.md`; merging it creates the `vX.Y.Z` tag and a draft GitHub release. The same
workflow then runs GoReleaser in the `release` environment, which builds the Registry layout,
signs the checksums with the release GPG key, attaches everything to the draft and publishes it,
so a published release always has its assets.

If an upload fails, the release stays a draft. Run the Release Please workflow manually with its
tag to build again and replace the draft's assets. The tag must look like `v1.2.3`, exist, be on
`main` and belong to a draft release; the workflow refuses to touch a published release.

## License

[MPL-2.0](LICENSE)
