package switchctlprovider

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fakePassword = "not-a-real-switch-password"

func TestTerraformLifecycle(t *testing.T) {
	terraform := os.Getenv("SWITCHCTL_TEST_TERRAFORM")
	if terraform == "" {
		t.Skip("set SWITCHCTL_TEST_TERRAFORM to a Terraform or OpenTofu binary to run the fake CLI lifecycle test")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "terraform-provider-switchctl")
	build := exec.Command("go", "build", "-mod=readonly", "-o", binary, "../..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build provider: %v\n%s", err, out)
	}
	fake, err := os.ReadFile("testdata/fake_switchctl.py")
	if err != nil {
		t.Fatal(err)
	}
	put := func(name string, data []byte, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	executable := put("switchctl mock executable", fake, 0o700)
	cliConfig := put("cli.tfrc", []byte(`
provider_installation {
  dev_overrides {
    "registry.terraform.io/cavanaug/switchctl" = `+quoted(dir)+`
  }
}
`), 0o600)
	t.Setenv("TF_CLI_CONFIG_FILE", cliConfig)
	t.Setenv("TF_IN_AUTOMATION", "1")
	t.Setenv("SWITCHCTL_PASSWORD", fakePassword)
	t.Setenv("FAKE_SWITCHCTL_DIR", dir)
	run := func(t *testing.T, success bool, args ...string) string {
		t.Helper()
		cmd := exec.Command(terraform, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		if strings.Contains(string(out), fakePassword) {
			t.Fatalf("%v leaked a credential", args)
		}
		return string(out)
	}
	configure := func(vlanID int, vlan, port, extra string) {
		t.Helper()
		put("main.tf", []byte(`
terraform {
  required_providers {
    switchctl = {
      source = "registry.terraform.io/cavanaug/switchctl"
    }
  }
}
provider "switchctl" {
  host = "switch.example"
  cli_path = `+quoted(executable)+`
}
data "switchctl_device" "this" {}
data "switchctl_vlans" "this" {}
data "switchctl_interfaces" "this" {}
data "switchctl_lags" "this" {}
resource "switchctl_vlan" "lab" {
  vlan_id = `+fmt.Sprint(vlanID)+`
  `+vlan+`
}
resource "switchctl_interface" "lab" {
  port = "g8"
  `+port+`
}
`+extra), 0o600)
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	checkContains := func(t *testing.T, text, fragment string) {
		t.Helper()
		if !strings.Contains(text, fragment) {
			t.Fatalf("missing %q in %s", fragment, text)
		}
	}

	configure(120, `name = "lab"`, `description = "configured"`, "")
	run(t, true, "plan", "-no-color", "-parallelism=1")
	log := read("calls")
	checkContains(t, log, "plan vlan create")
	checkContains(t, log, "plan interface update")
	if strings.Contains(log, "apply") {
		t.Fatalf("plan performed a write:\n%s", log)
	}
	run(t, true, "apply", "-auto-approve", "-no-color", "-parallelism=1")
	state := run(t, true, "show", "-json")
	checkContains(t, state, `"description":"configured"`)
	checkContains(t, state, `"pvid":1`)
	checkContains(t, state, `"lag_id":"bundle-A"`)
	checkContains(t, state, `"port":"l1","pvid":null`)
	checkContains(t, state, `"model":"fake model"`)

	if !t.Run("ForceReplaceManagedVLAN", func(t *testing.T) {
		put("delete_conflict", nil, 0o600)
		start := len(read("calls"))
		checkContains(t, run(t, false, "plan", "-no-color", "-parallelism=1", "-replace=switchctl_vlan.lab"), "conflict")
		calls := read("calls")[start:]
		checkContains(t, calls, `plan vlan delete {"vlan_id":120}`)
		if strings.Contains(calls, "apply ") {
			t.Fatalf("plan performed a write:\n%s", calls)
		}
		if err := os.Remove(filepath.Join(dir, "delete_conflict")); err != nil {
			t.Fatal(err)
		}

		start = len(read("calls"))
		run(t, true, "plan", "-no-color", "-parallelism=1", "-replace=switchctl_vlan.lab", "-out=replace.tfplan")
		calls = read("calls")[start:]
		checkContains(t, calls, `plan vlan delete {"vlan_id":120}`)
		if strings.Contains(calls, "apply ") {
			t.Fatalf("plan performed a write:\n%s", calls)
		}

		start = len(read("calls"))
		run(t, true, "apply", "-no-color", "-parallelism=1", "replace.tfplan")
		calls = read("calls")[start:]
		deleted := strings.Index(calls, `apply vlan delete {"vlan_id":120}`)
		created := strings.Index(calls, `apply vlan create {"vlan_id":120,"name":"lab"}`)
		if deleted < 0 || created < deleted {
			t.Fatalf("expected VLAN 120 to be deleted before it was recreated:\n%s", calls)
		}
		checkContains(t, run(t, true, "show", "-json"), `"id":"120","name":"lab"`)
	}) {
		return
	}

	if !t.Run("OccupiedVLANReplacement", func(t *testing.T) {
		live := `{"vlans":[{"vlan_id":120,"name":"lab","tagged_ports":[],"untagged_ports":[]},{"vlan_id":121,"name":"occupied","tagged_ports":[],"untagged_ports":[]}],"interfaces":[{"port":"g8","pvid":1,"description":"configured","enabled":true},{"port":"l1"}]}`
		put("live", []byte(live), 0o600)
		configure(121, `name = "replacement"`, `description = "configured"`, "")
		start := len(read("calls"))
		checkContains(t, run(t, false, "apply", "-auto-approve", "-no-color", "-parallelism=1"), "conflict")
		calls := read("calls")[start:]
		checkContains(t, calls, `plan vlan create {"vlan_id":121,"name":"replacement"}`)
		if got := read("live"); got != live || strings.Contains(calls, "apply vlan") {
			t.Fatalf("occupied destination changed the live switch: %s\n%s", got, calls)
		}
		checkContains(t, run(t, false, "plan", "-no-color", "-parallelism=1"), "conflict")
		checkContains(t, run(t, true, "show", "-json"), `"id":"120","name":"lab"`)

		configure(121, `name = data.switchctl_device.after.model`, `description = "pending"`, `
data "switchctl_device" "after" {
  depends_on = [switchctl_interface.lab]
}
`)
		start = len(read("calls"))
		checkContains(t, run(t, false, "plan", "-no-color", "-parallelism=1"), "conflict")
		calls = read("calls")[start:]
		if strings.Contains(calls, "plan vlan create") || strings.Contains(calls, "apply ") {
			t.Fatalf("preview should use inventory while the new name is unknown:\n%s", calls)
		}
	}) {
		return
	}

	// Simulate external changes and remove description / VLAN name from the
	// configuration. The update should own only the remaining explicit fields.
	put("live", []byte(`{"vlans":[{"vlan_id":120,"name":"external VLAN","tagged_ports":["l1"],"untagged_ports":[]}],"interfaces":[{"port":"g8","pvid":1,"description":"external","enabled":true},{"port":"l1"}]}`), 0o600)
	configure(120, `tagged_ports = []`, `enabled = false`, "")
	run(t, true, "apply", "-auto-approve", "-no-color", "-parallelism=1")
	state = run(t, true, "show", "-json")
	checkContains(t, state, `"name":"external VLAN","tagged_ports":[]`)
	checkContains(t, state, `"description":"external","enabled":false`)
	if live := read("live"); strings.Contains(live, fakePassword) {
		t.Fatal("state written to fake switch included the credential")
	}
	calls := read("calls")[len(log):]
	checkContains(t, calls, `apply vlan update {"vlan_id":120,"tagged_ports":[]}`)
	checkContains(t, calls, `apply interface update {"port":"g8","enabled":false}`)
	checkContains(t, run(t, true, "plan", "-no-color", "-parallelism=1"), "No changes")

	// An apply that loses verified readback must leave the previous Terraform
	// state intact and must not retry the write.
	configure(120, `tagged_ports = []`, `enabled = true`, "")
	put("apply_uncertain", nil, 0o600)
	calls = read("calls")
	checkContains(t, run(t, false, "apply", "-auto-approve", "-no-color", "-parallelism=1"), "apply_uncertain")
	uncertainCalls := read("calls")[len(calls):]
	if count := strings.Count(uncertainCalls, "apply interface update"); count != 1 {
		t.Fatalf("expected one unverified apply, got %d:\n%s", count, uncertainCalls)
	}
	checkContains(t, run(t, true, "state", "show", "-no-color", "switchctl_interface.lab"), "enabled     = false")
	checkContains(t, read("live"), `"enabled":true`)
	if err := os.Remove(filepath.Join(dir, "apply_uncertain")); err != nil {
		t.Fatal(err)
	}

	configure(120, `tagged_ports = []`, `enabled = false`, `
resource "switchctl_interface" "other" {
  port = "l1"
}
`)
	run(t, true, "import", "-no-color", "switchctl_interface.other", "l1")
	checkContains(t, run(t, true, "state", "show", "-no-color", "switchctl_interface.other"), `"l1"`)
	run(t, true, "state", "rm", "-no-color", "switchctl_vlan.lab")
	configure(120, `name = "other"`, `enabled = false`, `
resource "switchctl_interface" "other" {
  port = "l1"
}
`)
	checkContains(t, run(t, false, "apply", "-auto-approve", "-no-color", "-parallelism=1", "-target=switchctl_vlan.lab"), "conflict")
	if strings.Contains(run(t, true, "state", "list"), "switchctl_vlan.lab") {
		t.Fatal("VLAN create adopted an existing VLAN")
	}
	run(t, true, "import", "-no-color", "switchctl_vlan.lab", "120")

	put("fail", []byte(`not_found`), 0o600)
	checkContains(t, run(t, false, "apply", "-refresh-only", "-auto-approve", "-no-color", "-parallelism=1"), "not_found")
	checkContains(t, run(t, true, "state", "list"), "switchctl_vlan.lab")
	if err := os.Remove(filepath.Join(dir, "fail")); err != nil {
		t.Fatal(err)
	}
	// A verified missing row removes the interface from state during refresh.
	put("live", []byte(`{"vlans":[{"vlan_id":120,"name":"external VLAN","tagged_ports":[],"untagged_ports":[]}],"interfaces":[{"port":"g8","pvid":1,"description":"external","enabled":false}]}`), 0o600)
	run(t, true, "apply", "-refresh-only", "-auto-approve", "-no-color", "-parallelism=1")
	if strings.Contains(run(t, true, "state", "list"), "switchctl_interface.other") {
		t.Fatal("refresh retained a missing interface")
	}

	calls = read("calls")
	run(t, true, "destroy", "-auto-approve", "-no-color", "-parallelism=1")
	destroyCalls := read("calls")[len(calls):]
	checkContains(t, destroyCalls, "apply vlan delete")
	if strings.Contains(destroyCalls, "apply interface") {
		t.Fatalf("destroy reset a physical interface:\n%s", destroyCalls)
	}
}

func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
