# Terraform provider for switchctl

**Manage affordable switches alongside the rest of your infrastructure.**

If you already use Terraform or OpenTofu to run a homelab, a small business
network, or a school lab, switch settings often live outside that workflow.
This provider was created to bring switch inventory, VLAN membership, and
physical interface settings into the same plan and review process. Import
existing resources, see drift on refresh, and review a VLAN or port change
before applying it.

The provider uses the versioned JSON API of a separately installed
`switchctl` binary. Switch compatibility, write guards, and verified
readback come from that CLI, so supported models can use the same Terraform
resource types.

- Planned provider repository: **terraform-provider-switchctl** — <https://github.com/cavanaug/terraform-provider-switchctl>
- Planned CLI repository: **switchctl** — <https://github.com/cavanaug/switchctl>

The provider is licensed under GPL-3.0-or-later. See [LICENSE](LICENSE).

## Install from a local checkout

The provider has no registry release yet. Build it from the directory
containing this README and `go.mod`, using Go 1.26 or newer (POSIX shell):

```sh
provider_dir="$HOME/.local/lib/terraform-provider-switchctl"
mkdir -p "$provider_dir"
go build -mod=readonly -o "$provider_dir/terraform-provider-switchctl" .
```

In your Terraform or OpenTofu working directory, save this as `dev.tfrc`.
Replace the override value with the absolute path to `provider_dir` above
(the directory, not the binary):

```hcl
provider_installation {
  dev_overrides {
    "registry.terraform.io/cavanaug/switchctl" = "/home/USER/.local/lib/terraform-provider-switchctl"
  }
  direct {}
}
```

## Configure the provider

Install a `switchctl` binary that supports `api_version: 1` and place it on
`PATH`, or use `cli_path` to point to an absolute executable path. See the CLI
checkout for installation instructions and supported devices.

In the same working directory, save the following as `main.tf`. Use the full
provider address in both files so Terraform and OpenTofu use the same provider
identity. `cavanaug/switchctl` is Terraform's shorthand for that address.

```hcl
terraform {
  required_providers {
    switchctl = {
      source = "registry.terraform.io/cavanaug/switchctl"
    }
  }
}

provider "switchctl" {
  host     = "https://192.0.2.10"
  username = "admin"
  # cli_path = "/absolute/path/to/switchctl"
  # allow_http = true
}

data "switchctl_device" "this" {}
data "switchctl_vlans" "this" {}
data "switchctl_interfaces" "this" {}
```

Replace the documentation IP and username with your switch settings.
Use a literal management IP for TRENDnet writes and their previews.
`SWITCHCTL_HOST` and `SWITCHCTL_USERNAME` provide defaults if their fields are
omitted.
Set `username` or `SWITCHCTL_USERNAME` for TRENDnet and other drivers that
require a username. Password-only devices can leave both unset.
For a switch that only speaks plain HTTP, use an `http://` origin and set
`allow_http = true`.

Supply `SWITCHCTL_PASSWORD` to the Terraform process from your secret store.
There is no password attribute: the subprocess inherits the variable through
its environment. Provider aliases in one Terraform process use the same
`SWITCHCTL_PASSWORD`; use separate invocations for switches with different
passwords.

With `SWITCHCTL_PASSWORD` set, run from the working directory:

```sh
export TF_CLI_CONFIG_FILE="$PWD/dev.tfrc"
terraform plan   # or: tofu plan
```

For this local-only example, skip `terraform init` or `tofu init`: `init`
still tries to resolve a published version. `plan`, `apply`, and `import`
load the development build directly. You can check that the binary loads
without contacting a switch with `terraform providers schema -json` (or
`tofu providers schema -json`).

## Resources and inventory

| Resource | Managed attributes | Import ID |
| --- | --- | --- |
| `switchctl_vlan` | `vlan_id`, `name`, `tagged_ports`, `untagged_ports` | Decimal VLAN ID, e.g. `120` |
| `switchctl_interface` | `port`, `pvid`, `description`, `enabled`, `admission` | Exact port ID, e.g. `7`, `g8`, or `l1` |

For example, add these blocks using a VLAN ID and port appropriate for your
switch. Review the plan before applying.

```hcl
resource "switchctl_vlan" "lab" {
  vlan_id        = 120
  name           = "lab"
  tagged_ports   = ["7"]
  untagged_ports = []
}

resource "switchctl_interface" "lab" {
  port        = "7"
  description = "lab"
}
```

To bring an existing VLAN or interface under management without applying
configuration changes first, declare the resource and import it:

```sh
terraform import switchctl_vlan.lab 120
terraform import switchctl_interface.lab 7
```

Port IDs are opaque strings. Choose IDs from inventory and configure only
fields that the switch can write. Inventory attributes that a switch does not
report are `null`; a wholly unsupported inventory operation reports
`unsupported`. Add `data "switchctl_lags" "this" {}` only if
`switchctl api snapshot` reports `capabilities.lags: true`.

A new VLAN needs a name and an unused ID. Import an existing VLAN before
managing it. An occupied destination blocks a replacement to a different ID.
For a forced replacement at the same managed ID, the provider checks that
the old VLAN can be deleted. Use the default destroy-before-create order:
`create_before_destroy` cannot recreate a VLAN while its ID is occupied.
When migrating to a free ID, consider `create_before_destroy = true` if both
VLANs can coexist and the new VLAN should be created before the old VLAN is
removed. On update,
omitted names, memberships, and interface settings preserve the live values;
`[]` requests an empty membership set. VLAN destroy requests guarded
deletion. Interface create adopts existing hardware; interface destroy only
forgets the Terraform resource.

Refresh uses inventory reads. Plan previews known changes against the current
switch without performing writes. For interface edits and VLAN updates or
deletions, a preview conflict or missing object produces a warning; a
dependency may change that live state before apply, when the CLI rechecks the
guard. Some firmware changes PVID and prior untagged membership when adding
a port to an untagged VLAN. Keep the corresponding Terraform resources
consistent with those switch effects.

State after a successful write comes from the CLI's verified readback. If a
write reports `apply_uncertain` or cannot be verified, inspect live state
before retrying. If the VLAN was created, import it before attempting another
create. An interrupted TRENDnet create can reserve the ID without showing
it in VLAN inventory. Have an operator reconcile that reservation before
retrying; an absent row alone does not mean the ID is free.

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md) for build, test, and planned release
details. The fake-CLI tests run without switch hardware or credentials.
