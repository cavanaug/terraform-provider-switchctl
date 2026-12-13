package switchctlprovider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fakeExecutable(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake switchctl executable uses a POSIX shell")
	}
	executable := filepath.Join(t.TempDir(), "fake switchctl")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nset -eu\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return executable
}

func TestCLIPassesCredentialsOnlyInEnvironmentAndPreservesEmptySets(t *testing.T) {
	t.Setenv("SWITCHCTL_PASSWORD", "secret-fake-password")
	cli := &client{
		executable: fakeExecutable(t, `
test "$#" -eq 10
test "$1 $2 $3 $4 $5 $6 $7 $8 $9 ${10}" = 'api apply --apply --host https://switch.example --username test user --allow-http --input -'
test "$7" = 'test user'
test "$SWITCHCTL_PASSWORD" = 'secret-fake-password'
test "$(cat)" = '{"api_version":1,"resource":"vlan","action":"update","vlan":{"vlan_id":4090,"tagged_ports":[]}}'
echo '{"api_version":1,"data":{"changed":true,"before":{"vlan_id":4090,"name":"lab","tagged_ports":["g8"],"untagged_ports":[]},"after":{"vlan_id":4090,"name":"lab","tagged_ports":[],"untagged_ports":[]}}}'
`),
		host: "https://switch.example", username: "test user", allowHTTP: true,
	}
	empty := []string{}
	result, err := mutate[vlanRow](context.Background(), cli, "apply", vlanMutation("update", vlanFields{VID: 4090, Tagged: &empty}))
	if err != nil || result.After == nil || result.After.Name == nil || *result.After.Name != "lab" || len(result.After.Tagged) != 0 {
		t.Fatalf("apply did not return verified state: %#v, %v", result, err)
	}
}

func TestCLIGuardsApplyOnUntrustedResponses(t *testing.T) {
	t.Setenv("SWITCHCTL_PASSWORD", "secret-fake-password")
	cases := []struct {
		name, output, code string
	}{
		{"native failure", `echo '{"api_version":1,"error":{"code":"apply_uncertain","message":"secret-fake-password"}}'; exit 1`, "apply_uncertain"},
		{"guard rejection", `echo '{"api_version":1,"error":{"code":"conflict","message":"secret-fake-password"}}'; exit 1`, "conflict"},
		{"unrecognized code", `echo '{"api_version":1,"error":{"code":"secret-fake-password","message":"secret-fake-password"}}'; exit 1`, "apply_uncertain"},
		{"wrong version", `echo '{"api_version":2,"data":{}}'`, "apply_uncertain"},
		{"success envelope but failure exit", `echo '{"api_version":1,"data":{}}'; exit 1`, "apply_uncertain"},
		{"error envelope but success exit", `echo '{"api_version":1,"error":{"code":"not_found","message":"bad"}}'`, "apply_uncertain"},
		{"trailing output", `echo '{"api_version":1,"data":{}}'; echo secret-fake-password`, "apply_uncertain"},
		{"invalid readback", `echo '{"api_version":1,"data":{"changed":true,"before":null,"after":{"vlan_id":4090}}}'`, "apply_uncertain"},
		{"wrong VLAN readback", `echo '{"api_version":1,"data":{"changed":true,"before":null,"after":{"vlan_id":40,"name":"lab","tagged_ports":[],"untagged_ports":[]}}}'`, "apply_uncertain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cli := &client{
				executable: fakeExecutable(t, `echo "$SWITCHCTL_PASSWORD" >&2`+"\n"+tc.output),
				host:       "switch.example",
			}
			_, err := mutate[vlanRow](context.Background(), cli, "apply", vlanMutation("create", vlanFields{VID: 4090}))
			var failure *apiError
			if !errors.As(err, &failure) || failure.code != tc.code {
				t.Fatalf("wanted %s, got %v", tc.code, err)
			}
			if strings.Contains(err.Error(), "secret-fake-password") {
				t.Fatal("diagnostics included subprocess output")
			}
		})
	}
}

func TestCLIReadUsesPlainArgumentsWithoutOptIn(t *testing.T) {
	cli := &client{
		executable: fakeExecutable(t, `
test "$#" -eq 4
test "$1 $2 $3 $4" = 'api interfaces --host switch.example'
echo '{"api_version":1,"data":[{"port":"l1","enabled":false},{"port":"g8","description":""}]}'
`),
		host: "switch.example",
	}
	rows, err := inventoryRows[interfaceRow](context.Background(), cli, "interfaces")
	if err != nil || len(rows) != 2 || rows[0].Port != "l1" || rows[0].Enabled == nil || *rows[0].Enabled || rows[0].PVID != nil ||
		rows[1].Port != "g8" || rows[1].Description == nil || *rows[1].Description != "" {
		t.Fatalf("did not preserve opaque or optional fields: %#v, %v", rows, err)
	}
}

func TestCLISerializesOperationsToOneSwitch(t *testing.T) {
	t.Setenv("TEST_SWITCHCTL_SESSION_DIR", t.TempDir())
	cli := &client{
		executable: fakeExecutable(t, `
lock="$TEST_SWITCHCTL_SESSION_DIR/session"
if ! mkdir "$lock"; then
  echo '{"api_version":1,"error":{"code":"conflict","message":"concurrent login"}}'
  exit 1
fi
sleep 0.2
rmdir "$lock"
echo '{"api_version":1,"data":[]}'
`),
		host: "switch.example",
	}
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := inventoryRows[vlanRow](context.Background(), cli, "vlans")
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Errorf("concurrent operations overlapped on the same switch: %v", err)
		}
	}
}

func TestCLIQueuedApplyStopsWhenCanceled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TEST_SWITCHCTL_SESSION_DIR", dir)
	cli := &client{
		executable: fakeExecutable(t, `
if [ "$2" = apply ]; then
  touch "$TEST_SWITCHCTL_SESSION_DIR/apply-started"
  exit 1
fi
touch "$TEST_SWITCHCTL_SESSION_DIR/read-started"
exec sleep 30
`),
		host: "switch.example",
	}
	readCtx, cancelRead := context.WithTimeout(t.Context(), 10*time.Second)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _ = inventoryRows[vlanRow](readCtx, cli, "vlans")
	}()
	defer func() {
		cancelRead()
		<-readDone
	}()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := os.Stat(filepath.Join(dir, "read-started"))
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-readDone:
			t.Fatal("fake switchctl read exited before the apply could queue")
		case <-ticker.C:
		}
	}

	// The first process is holding the per-switch slot. A queued apply
	// must return before that process finishes and must never be started.
	applyCtx, cancelApply := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancelApply()
	applyDone := make(chan error, 1)
	go func() {
		_, err := mutate[vlanRow](applyCtx, cli, "apply", vlanMutation("delete", vlanFields{VID: 4090}))
		applyDone <- err
	}()
	select {
	case err := <-applyDone:
		var failure *apiError
		if !errors.As(err, &failure) || failure.code != "unavailable" {
			t.Fatalf("expected an apply that never started to report unavailable, got %v", err)
		}
	case <-readDone:
		t.Fatal("fake switchctl read stopped before cancellation")
	case <-time.After(2 * time.Second):
		t.Fatal("canceled apply waited for the first switchctl process")
	}
	if _, err := os.Stat(filepath.Join(dir, "apply-started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled apply started a subprocess: %v", err)
	}
}
