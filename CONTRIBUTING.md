# Contributing

Run commands from the repository root, where `go.mod` lives. Use Go 1.26 or
newer. For the full Linux CI checks, install a C compiler for Go's race
detector, Python 3 for the fake `switchctl`, and OpenTofu (`tofu` on `PATH`).

```sh
export GOWORK=off
go vet -mod=readonly ./...
go test -race -mod=readonly ./...

# Match CI: run the full suite, including the OpenTofu lifecycle.
(
  set -eu
  SWITCHCTL_TEST_TERRAFORM="$(command -v tofu)"
  export SWITCHCTL_TEST_TERRAFORM
  test -x "$SWITCHCTL_TEST_TERRAFORM"
  go test -race -mod=readonly -count=1 -v ./...
)
```

The plain test run skips `TestTerraformLifecycle` when
`SWITCHCTL_TEST_TERRAFORM` is unset. The full run should report
`PASS: TestTerraformLifecycle`; CI requires that result. You can also set
`SWITCHCTL_TEST_TERRAFORM` to an absolute Terraform executable path. Both
runs use synthetic fixtures, and the lifecycle test covers inventory, plan,
apply, import, refresh, replacement, and destroy with a Python fake. No
`switchctl` release, live switch, or real credentials are needed.

For a standalone build:

```sh
CGO_ENABLED=0 go build -mod=readonly -trimpath -o /path/to/terraform-provider-switchctl .
```

Use the [README's development override](README.md#install-from-a-local-checkout)
to inspect the provider schema. CI runs this smoke check on Linux amd64 and
uploads the checked executable in a tarball that preserves its file mode.

## Planned release layout

Provider releases will be versioned independently of the `switchctl` CLI.
Keep the provider address `registry.terraform.io/cavanaug/switchctl` and note
the required `switchctl api` contract in release notes.

For a future registry release, use a `vMAJOR.MINOR.PATCH` Git tag and package
each supported platform separately. For example, a `v1.2.3` release would
contain:

- `terraform-provider-switchctl_1.2.3_linux_amd64.zip`, containing
  `terraform-provider-switchctl_v1.2.3` at the archive root.
- `terraform-provider-switchctl_1.2.3_manifest.json`, a copy of
  [`terraform-registry-manifest.json`](terraform-registry-manifest.json).
- `terraform-provider-switchctl_1.2.3_SHA256SUMS` covering the platform archives
  and manifest, and `terraform-provider-switchctl_1.2.3_SHA256SUMS.sig` with
  a detached binary GPG signature.

Follow the [Terraform Registry publishing
requirements](https://developer.hashicorp.com/terraform/registry/providers/publishing)
for signing and registration. PR/push CI does not publish releases or use
signing credentials; its tarball is a build artifact for smoke testing.

For a public binary release, provide the corresponding source and build
instructions for the exact revision. Include the project license and
preserve the applicable third-party licenses and notices.
