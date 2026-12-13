#!/usr/bin/env python3
"""Emulate only the v1 contract against a temporary local switch fixture."""

import copy
import json
import os
from pathlib import Path
import sys


def encode(value):
    return json.dumps(value, separators=(",", ":"))


def emit(data):
    print(encode({"api_version": 1, "data": data}))


def fail(code):
    print(encode({"api_version": 1, "error": {
        "code": code, "message": "fake failure"
    }}))
    sys.exit(1)


def main():
    directory = Path(os.environ["FAKE_SWITCHCTL_DIR"])
    live_file = directory / "live"
    log_file = directory / "calls"
    action = sys.argv[2]
    prefix = ["api", action] + (["--apply"] if action == "apply" else [])
    args = prefix + ["--host", "switch.example"]
    mutation = action in ("plan", "apply")
    assert sys.argv[1:] == args + (["--input", "-"] if mutation else [])
    assert os.environ["SWITCHCTL_PASSWORD"] == "not-a-real-switch-password"
    live = json.loads(live_file.read_text()) if live_file.exists() else {
        "vlans": [],
        "interfaces": [{"port": "g8", "pvid": 1, "enabled": True}, {"port": "l1"}],
    }
    with log_file.open("a") as log:
        if not mutation:
            log.write(action + "\n")
        else:
            text = sys.stdin.read()
            assert os.environ["SWITCHCTL_PASSWORD"] not in text
            body = json.loads(text)
            assert body["api_version"] == 1
            kind, operation = body["resource"], body["action"]
            request = body[kind]
            log.write(f"{action} {kind} {operation} {encode(request)}\n")
    if (directory / "fail").exists():
        fail((directory / "fail").read_text())

    if not mutation:
        inventory = {
            **live,
            "device": {"brand": "fake brand", "model": "fake model", "firmware": "fake firmware"},
            "lags": [{"lag_id": "bundle-A", "members": ["g8"], "mode": "lacp"}],
        }
        emit(inventory[action])
        return

    rows = live["vlans" if kind == "vlan" else "interfaces"]
    key = "vlan_id" if kind == "vlan" else "port"
    existing = next((row for row in rows if row[key] == request[key]), None)
    before = copy.deepcopy(existing)
    if operation == "delete":
        assert kind == "vlan"
        if (directory / "delete_conflict").exists():
            fail("conflict")
        if existing is not None:
            rows.remove(existing)
        after = None
    elif operation == "create":
        assert kind == "vlan" and request["name"]
        if existing is not None:
            fail("conflict")
        after = {"tagged_ports": [], "untagged_ports": [], **request}
        rows.append(after)
    else:
        assert operation == "update"
        if existing is None:
            fail("not_found")
        existing.update(request)
        after = existing
    if action == "apply":
        live_file.write_text(encode(live))
        if (directory / "apply_uncertain").exists():
            fail("apply_uncertain")
    emit({"changed": before != after, "before": before, "after": after})


if __name__ == "__main__":
    main()
