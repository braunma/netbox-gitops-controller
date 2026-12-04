#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Drift detection, against a real NetBox with two accounts.

The detector's verdict rests on NetBox's change log, and a fake cannot stand
in for that: which fields an edit logs, in which form, and what a cascade
(delete a device, lose its interfaces) leaves behind is NetBox's own
behaviour, and it differs between releases.

So this script does what happens in production. One account is the
controller: it applies the YAML. A second account is a person: it edits
NetBox through the API, which the change log records exactly like an edit in
the UI. After each batch of edits the detector must

  - report exactly those edits, and nothing the controller did,
  - write them into the YAML, each in the file and the place it belongs,
  - leave a repository that loads, and
  - make the next full sync a no-op for them: the plan may adopt (tag) what
    the person created, and nothing else. Then the detector reports nothing.

It is driven by drift.sh, which builds the binary and sets the environment.
"""

import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

URL = os.environ["NETBOX_URL"].rstrip("/")
TOKEN = os.environ["NETBOX_TOKEN"]
BIN = os.environ["E2E_BIN"]
WORK = os.environ["E2E_WORK"]
SRC = os.environ["E2E_SRC"]
REPO = os.path.join(WORK, "repo")
PERSON = "drift-person"
ROBOT = "drift-robot"

failures = 0
checks = 0


def ok(label, detail=""):
    global checks
    checks += 1
    print(f"  ✓ {label:<58} {detail}")


def fail(label, detail=""):
    global failures, checks
    checks += 1
    failures += 1
    print(f"  ✗ {label:<58} {detail}")


def expect(label, condition, detail=""):
    if condition:
        ok(label)
    else:
        fail(label, detail)
    return condition


def section(title):
    print(f"\n==> {title}")


# --------------------------------------------------------------------------
# NetBox
# --------------------------------------------------------------------------

tokens = {"controller": TOKEN}


def auth(token):
    return ("Bearer " if token.startswith("nbt_") else "Token ") + token


def api(method, path, body=None, who="controller"):
    """One API call. Returns the decoded body, or raises with NetBox's text."""
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(
        f"{URL}/api/{path}", data=data, method=method,
        headers={"Authorization": auth(tokens[who]), "Content-Type": "application/json",
                 "Accept": "application/json"})
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=120) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as e:
        raise RuntimeError(f"{method} {path}: {e.code} {e.read().decode()[:400]}") from None
    return json.loads(raw) if raw else None


def listing(path, who="controller"):
    sep = "&" if "?" in path else "?"
    out, next_path = [], f"{path}{sep}limit=200"
    while next_path:
        page = api("GET", next_path, who=who)
        out += page["results"]
        next_path = page["next"].split("/api/", 1)[1] if page.get("next") else None
    return out


def one(path):
    results = listing(path)
    if len(results) != 1:
        raise RuntimeError(f"{path}: expected one object, found {len(results)}")
    return results[0]


def nbid(path):
    return one(path)["id"]


def person(method, path, body=None):
    """An edit by the person. The pause keeps each edit in a second of its
    own: the detector reads the log up to the second it starts in."""
    result = api(method, path, body, who="person")
    return result


def settle():
    time.sleep(1.2)


def version():
    return tuple(int(p) for p in api("GET", "status/")["netbox-version"].split("-")[0].split(".")[:2])


def changelog_path():
    return "core/object-changes/" if version() >= (4, 1) else "extras/object-changes/"


def last_change():
    page = api("GET", changelog_path() + "?limit=1")
    return page["results"][0]["id"] if page["results"] else 0


def make_account(name):
    """A second account with full rights on the inventory, and its token.
    NetBox offers no API to make a superuser, so it gets one permission
    covering every inventory object type."""
    for u in listing(f"users/users/?username={name}"):
        api("DELETE", f"users/users/{u['id']}/")
    for p in listing(f"users/permissions/?name=e2e-{name}"):
        api("DELETE", f"users/permissions/{p['id']}/")
    user = api("POST", "users/users/", {"username": name, "password": "E2e-" + os.urandom(12).hex()})
    types = []
    for path in ("core/object-types/", "extras/object-types/", "extras/content-types/"):
        try:
            types = listing(path)
        except RuntimeError:
            continue
        if types:
            break
    wanted = [f"{t['app_label']}.{t['model']}" for t in types
              if t["app_label"] in ("dcim", "ipam", "virtualization", "tenancy")
              or (t["app_label"], t["model"]) in (("extras", "tag"), ("extras", "customfield"))]
    api("POST", "users/permissions/", {
        "name": f"e2e-{name}", "enabled": True, "object_types": wanted,
        "actions": ["view", "add", "change", "delete"], "users": [user["id"]]})
    token = api("POST", "users/tokens/", {"user": user["id"], "description": "e2e"})
    if token.get("version") == 2 or "token" in token:
        return f"nbt_{token['key']}.{token['token']}"
    return token["key"]


# --------------------------------------------------------------------------
# The controller and the repository
# --------------------------------------------------------------------------

def run(*args, env=None):
    full_env = dict(os.environ)
    full_env.update(env or {})
    proc = subprocess.run([BIN, "--data-dir", REPO, *args], capture_output=True, text=True, env=full_env)
    return proc.returncode, proc.stdout, proc.stderr


def git(*args):
    return subprocess.run(["git", "-C", REPO, "-c", "user.name=e2e", "-c", "user.email=e2e@example.com", *args],
                          capture_output=True, text=True, check=True).stdout


def commit(message):
    git("add", "-A")
    if git("status", "--porcelain"):
        git("commit", "-q", "-m", message)


def apply(*flags):
    code, out, err = run("--full", *flags)
    if code != 0:
        print("\n".join((out + err).splitlines()[-12:]))
        raise RuntimeError(f"apply failed with exit {code}")
    return out


def plan():
    """A full dry-run plan, as the list of changes it would make."""
    code, out, err = run("--dry-run", "--full", "--output", "json")
    if code != 0:
        print(err[-3000:])
        raise RuntimeError(f"plan failed with exit {code}")
    return json.loads(out)["changes"]


def reverting(changes):
    """The planned changes that would undo something: everything but an
    update that only stamps the gitops tag on what a person created."""
    return [c for c in changes
            if not (c["action"] == "update" and set(c.get("fields", {})) <= {"tags"})]


def drift(*flags, env=None, expect_code=None):
    code, out, err = run("drift", "--output", "json", "--detailed-exitcode", *flags, env=env)
    if expect_code is not None and code != expect_code:
        raise RuntimeError(f"drift exited {code}, expected {expect_code}\n{err[-2000:]}")
    if code not in (0, 2):
        return code, None, err
    return code, json.loads(out), err


def find(report, **want):
    """Findings matching every given field. A value ending in * is a prefix."""
    out = []
    for f in report["findings"]:
        for key, value in want.items():
            got = f.get(key, "")
            if isinstance(value, str) and value.endswith("*"):
                if not str(got).startswith(value[:-1]):
                    break
            elif got != value:
                break
        else:
            out.append(f)
    return out


def describe(report):
    return "; ".join(f"{f['class']} {f['kind']} {f['object']} {f.get('entry', '')} {f.get('field', '')}".strip()
                     for f in report["findings"]) or "no findings"


def read(rel):
    with open(os.path.join(REPO, rel), encoding="utf-8") as fh:
        return fh.read()


def write(rel, content):
    path = os.path.join(REPO, rel)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(content)


def changed_lines():
    """(added, removed) line counts of the uncommitted diff, per file."""
    out = {}
    for line in git("diff", "--numstat").splitlines():
        added, removed, name = line.split("\t")
        out[name] = (int(added), int(removed))
    return out


def record_and_converge(label, allowed_updates=None):
    """The round trip: write the drift into the YAML, check the repository,
    and show that the next full sync leaves what the person did alone."""
    code, report, err = drift("--write")
    unwritten = [f for f in report["findings"] if f["class"] == "changed" and not f["written"]]
    expect(f"{label}: every change was written", not unwritten,
           "; ".join(f"{f['object']} {f.get('field')}: {f.get('not_written')}" for f in unwritten))
    check = subprocess.run(["go", "run", "./cmd/yamlcheck", os.path.join(REPO, "definitions"),
                            os.path.join(REPO, "inventory")], cwd=SRC, capture_output=True, text=True)
    expect(f"{label}: the repository still passes yamlcheck", check.returncode == 0, check.stdout[-600:])
    code, _, _ = run("validate")
    expect(f"{label}: the repository still passes validate", code == 0)
    undo = reverting(plan())
    expect(f"{label}: a full sync would undo nothing", not undo,
           "; ".join(f"{c['action']} {c['endpoint']} {c.get('object')} {sorted(c.get('fields', {}))}" for c in undo[:6]))
    commit(f"drift: {label}")
    apply()
    settle()
    code, report, _ = drift()
    left = [f for f in report["findings"] if f["class"] in ("changed", "conflict")]
    expect(f"{label}: no drift is left after the sync", not left, describe(report))
    return report


FIXTURE = """# Switches für den Drift-Test.
# Die Kommentare in dieser Datei müssen jede Änderung überleben.
defaults:
  device_type: "drift-switch-48"
  role: "switch"
  site: "berlin-dc"
  rack: "rack-a01"
  status: "planned"          # alle Switches hier sind noch in Planung
  tags: ["production"]
  interfaces:
    "GigabitEthernet1/0/48":
      always: true
      description: "PXE"
      mode: "access"
      untagged_vlan: "Management"

devices:
  - name: "drift-sw-01"
    position: 40
    interfaces:
      - name: "GigabitEthernet1/0/{1-8}"   # Serverports, alle gleich
        description: "server port"
        mode: "access"
        untagged_vlan: "Production Network"

  # Der zweite Switch nutzt die Kurzform.
  - name: "drift-sw-02"
    position: 41
    serial: "SW02-SERIAL"
    interfaces:
      GigabitEthernet1/0/1: "10.0.100.61/24"
      GigabitEthernet1/0/2: { description: "uplink" }   # eine Zeile
      GigabitEthernet1/0/3:
        description: "to be changed"
        tags: ["lab"]
"""


SWITCH_TYPE = """manufacturer: "Example Vendor"
model: "Drift Switch 48"
slug: "drift-switch-48"
u_height: 1
interfaces:
  - name: "GigabitEthernet1/0/{1-48}"
    type: "1000base-t"
"""


def setup():
    section("setup")
    print(f"  NetBox {'.'.join(map(str, version()))} at {URL}")
    # D13: --prune deletes only what a commit removed and cannot wipe; the
    # fixture deletes what carries the managed tag through the API instead.
    subprocess.run([sys.executable, os.path.join(SRC, "tests/e2e/export_fixture.py"), "wipe-managed"],
                   capture_output=True, text=True)
    for path in ("dcim/devices/", "virtualization/virtual-machines/", "ipam/ip-addresses/", "ipam/prefixes/",
                 "ipam/vlans/", "dcim/racks/", "dcim/sites/", "extras/custom-fields/",
                 "extras/tags/?slug=gitops-state"):
        for o in listing(path):
            api("DELETE", f"{path.split('?')[0]}{o['id']}/")
    tokens["person"] = os.environ.get("NETBOX_PERSON_TOKEN") or make_account(PERSON)
    tokens["robot"] = make_account(ROBOT)

    subprocess.run(["rm", "-rf", REPO], check=True)
    os.makedirs(REPO)
    subprocess.run(["cp", "-r", os.path.join(SRC, "example/definitions"), os.path.join(SRC, "example/inventory"), REPO],
                   check=True)
    write("inventory/hardware/active/drift-switches.yaml", FIXTURE)
    write("definitions/device_types/drift-switch.yaml", SWITCH_TYPE)
    subprocess.run(["git", "-C", REPO, "init", "-q"], check=True)
    commit("initial")


def me():
    """The controller's account name, from the change log."""
    tag = one("extras/tags/?slug=gitops-state")
    entries = listing(changelog_path() + f"?changed_object_type=extras.tag&changed_object_id={tag['id']}")
    return entries[0]["user_name"]


def dev(name):
    return nbid(f"dcim/devices/?name={name}")


def iface(device, name):
    return nbid(f"dcim/interfaces/?device_id={dev(device)}&name={urllib.parse.quote(name)}")


def vlan(name):
    return nbid(f"ipam/vlans/?name={urllib.parse.quote(name)}")


# --------------------------------------------------------------------------
# Scenarios
# --------------------------------------------------------------------------

def direction():
    section("direction: who changed what")

    # Before any sync there is no way to know the controller's account.
    code, report, err = drift()
    expect("no sync on record: refuses instead of guessing", code == 1 and "cannot tell the controller" in err, err[-300:])

    before = last_change()
    apply()
    settle()
    code, report, _ = drift()
    expect("the controller's own writes are not drift", code == 0 and not report["findings"], describe(report))
    expect("the controller's account is found by itself", report["controllers"] == [me()], str(report["controllers"]))

    # Reading must not write: the change log has not grown.
    marker = last_change()
    drift()
    drift("--write")
    expect("a detection writes nothing to NetBox", last_change() == marker, f"{marker} -> {last_change()}")
    expect("the sync did log its writes", marker > before)

    # A YAML change that is merged and not applied is not drift.
    servers = "inventory/hardware/active/servers.yaml"
    write(servers, read(servers).replace('position: 10\n', 'position: 10\n    serial: "FROM-YAML"\n'))
    commit("yaml: serial of example-server-01")
    code, report, _ = drift()
    expect("a merged, unapplied YAML change is not drift", code == 0, describe(report))

    # A person edits another field of the same object: only that is drift,
    # and recording it must not take the pending YAML change back.
    person("PATCH", f"dcim/devices/{dev('example-server-01')}/", {"asset_tag": "ASSET-0001"})
    settle()
    code, report, _ = drift()
    expect("a person's edit next to a pending YAML change is the only finding",
           code == 2 and len(report["findings"]) == 1 and find(report, field="asset_tag", **{"class": "changed"}),
           describe(report))
    expect("it names who and where", report["findings"][0]["user"] == PERSON
           and report["findings"][0]["file"].endswith("servers.yaml"), str(report["findings"][0]))

    # The same field changed on both sides is a conflict and is not written.
    person("PATCH", f"dcim/devices/{dev('example-server-01')}/", {"serial": "FROM-NETBOX"})
    settle()
    code, report, _ = drift("--write")
    conflict = find(report, field="serial", **{"class": "conflict"})
    expect("YAML and NetBox both changed a field: conflict", len(conflict) == 1, describe(report))
    expect("a conflict is not written", 'serial: "FROM-YAML"' in read(servers) and "FROM-NETBOX" not in read(servers))
    expect("the other change is written next to it", 'asset_tag: "ASSET-0001"' in read(servers))
    commit("drift: asset tag")

    # The sync applies the YAML's serial; after that the controller wrote it
    # last, so the person's value is history, not drift.
    apply()
    settle()
    code, report, _ = drift()
    expect("a field the sync has written since is not drift", code == 0 and report["overwritten"] >= 1, json.dumps(report)[:400])
    expect("NetBox holds the YAML's value", one("dcim/devices/?name=example-server-01")["serial"] == "FROM-YAML")

    # Changed and changed back is no change.
    d = dev("example-server-02")
    person("PATCH", f"dcim/devices/{d}/", {"serial": "TEMP"})
    person("PATCH", f"dcim/devices/{d}/", {"serial": ""})
    settle()
    code, report, _ = drift()
    expect("changed and changed back is not drift", code == 0 and report["reverted"] >= 1, describe(report))

    # Recorded by hand (somebody already put it in the YAML).
    person("PATCH", f"dcim/devices/{d}/", {"serial": "HAND-RECORDED"})
    settle()
    write(servers, read(servers).replace('position: 12\n', 'position: 12\n    serial: "HAND-RECORDED"\n'))
    code, report, _ = drift()
    expect("a change the YAML already holds is not drift", code == 0 and report["recorded"] >= 1, describe(report))
    commit("yaml: serial recorded by hand")
    apply()

    # Other automation is not a person.
    api("PATCH", f"dcim/devices/{d}/", {"asset_tag": "ROBOT-1"}, who="robot")
    settle()
    code, report, _ = drift()
    expect("another account's edit is drift by default", report["drift"] and find(report, field="asset_tag"), describe(report))
    code, report, _ = drift("--ignore-user", ROBOT)
    expect("--ignore-user takes automation out", code == 0 and report["automation_entries"] >= 1, describe(report))
    code, report, _ = drift("--controller-user", f"{me()},{ROBOT}")
    expect("--controller-user names the controller's accounts", code == 0, describe(report))
    api("PATCH", f"dcim/devices/{d}/", {"asset_tag": None}, who="robot")
    settle()


def representation():
    section("representation: differences that are none")
    d = dev("example-server-01")
    full = api("GET", f"dcim/devices/{d}/")

    # Saving the form without changing anything, in every shape NetBox takes.
    person("PATCH", f"dcim/devices/{d}/", {"status": "active", "face": full["face"]["value"] if full["face"] else None})
    person("PATCH", f"dcim/devices/{d}/", {"tags": [{"id": t["id"]} for t in reversed(full["tags"])]})
    person("PATCH", f"dcim/devices/{d}/", {"serial": full["serial"] + "  "})
    person("PATCH", f"dcim/devices/{d}/", {"description": ""})
    i = iface("drift-sw-01", "GigabitEthernet1/0/3")
    person("PATCH", f"dcim/interfaces/{i}/", {"mode": "access", "untagged_vlan": vlan("Production Network")})
    settle()
    code, report, _ = drift()
    expect("saving unchanged values is not drift", code == 0, describe(report))

    # A custom field the YAML does not declare on the object is not its.
    person("PATCH", f"dcim/devices/{d}/", {"custom_fields": {"hw_cpu_count": 2}})
    # A field the YAML has no key for.
    person("PATCH", f"dcim/devices/{d}/", {"comments": "see ticket 4711"})
    settle()
    code, report, _ = drift()
    expect("a custom field the YAML does not declare is left alone",
           code == 0 and report["undeclared_custom_fields"] >= 1, describe(report))
    expect("a field the YAML cannot carry is listed, not counted",
           any("comments" in n for n in report["not_carried"]), str(report["not_carried"]))

    # Small pages must give the same answer (pagination is complete).
    person("PATCH", f"dcim/devices/{d}/", {"asset_tag": "PAGED"})
    settle()
    _, big, _ = drift()
    _, small, _ = drift(env={"NETBOX_PAGE_SIZE": "7"})
    expect("the result does not depend on the page size",
           big is not None and small is not None and big["findings"] == small["findings"] and len(big["findings"]) == 1,
           describe(big) if big else "failed")
    person("PATCH", f"dcim/devices/{d}/", {"asset_tag": "ASSET-0001"})
    settle()


def field_edits():
    section("kinds of change: fields of declared objects")
    servers = "inventory/hardware/active/servers.yaml"
    switches = "inventory/hardware/active/drift-switches.yaml"
    before_switches = read(switches)

    s1, s2 = dev("example-server-01"), dev("example-server-02")
    person("PATCH", f"dcim/devices/{s1}/", {"status": "planned"})
    person("PATCH", f"dcim/interfaces/{iface('example-server-01', 'eth0')}/", {"description": "Mgmt (by hand)"})
    # A tag added, next to tags that come from the file's defaults.
    tags = api("GET", f"dcim/devices/{s2}/")["tags"]
    gpu = nbid("extras/tags/?slug=gpu")
    person("PATCH", f"dcim/devices/{s2}/", {"tags": [{"id": t["id"]} for t in tags] + [{"id": gpu}]})
    # 802.1Q mode and VLANs on an interface the YAML lists by name only.
    person("PATCH", f"dcim/interfaces/{iface('example-server-02', 'eth1')}/",
           {"mode": "tagged", "tagged_vlans": [vlan("Management"), vlan("Production Network")]})
    # A value that comes from the file's defaults, changed on one device.
    person("PATCH", f"dcim/devices/{dev('drift-sw-01')}/", {"status": "active"})
    # One port out of a range.
    person("PATCH", f"dcim/interfaces/{iface('drift-sw-01', 'GigabitEthernet1/0/3')}/", {"description": "server 3, by hand"})
    # A port that exists only through the device type's template.
    person("PATCH", f"dcim/interfaces/{iface('drift-sw-01', 'GigabitEthernet1/0/20')}/", {"description": "template port"})
    # A port that comes from defaults.interfaces (always: true).
    person("PATCH", f"dcim/interfaces/{iface('drift-sw-02', 'GigabitEthernet1/0/48')}/", {"description": "PXE, moved"})
    # The short forms: an address alone, a one-line mapping, a block.
    person("PATCH", f"dcim/interfaces/{iface('drift-sw-02', 'GigabitEthernet1/0/1')}/", {"description": "has an address"})
    person("PATCH", f"dcim/interfaces/{iface('drift-sw-02', 'GigabitEthernet1/0/2')}/", {"description": "uplink, by hand", "mtu": 9000})
    person("PATCH", f"dcim/interfaces/{iface('drift-sw-02', 'GigabitEthernet1/0/3')}/", {"enabled": False})
    # Definitions.
    person("PATCH", f"ipam/vlans/{vlan('Management')}/", {"description": "Management VLAN (by hand)", "status": "reserved"})
    person("PATCH", f"dcim/sites/{nbid('dcim/sites/?slug=berlin-dc')}/", {"description": "Berlin, by hand"})
    person("PATCH", f"ipam/prefixes/{nbid('ipam/prefixes/?prefix=10.0.100.0/24')}/", {"description": "mgmt net, by hand"})
    # A VM and its interface.
    vm = nbid("virtualization/virtual-machines/?name=web-01")
    person("PATCH", f"virtualization/virtual-machines/{vm}/", {"vcpus": 8, "status": "offline"})
    person("PATCH", f"virtualization/interfaces/{nbid(f'virtualization/interfaces/?virtual_machine_id={vm}&name=eth0')}/",
           {"mtu": 9000})
    # A custom field the YAML does declare on that object.
    person("PATCH", f"virtualization/virtual-machines/{vm}/", {"custom_fields": {"vmid": 222}})
    settle()

    code, report, _ = drift()
    want = [
        ("device", "berlin-dc/example-server-01", "", "status"),
        ("device", "berlin-dc/example-server-01", "interface eth0", "description"),
        ("device", "berlin-dc/example-server-02", "", "tags"),
        ("device", "berlin-dc/example-server-02", "interface eth1", "mode"),
        ("device", "berlin-dc/example-server-02", "interface eth1", "tagged_vlans"),
        ("device", "berlin-dc/drift-sw-01", "", "status"),
        ("device", "berlin-dc/drift-sw-01", "interface GigabitEthernet1/0/3", "description"),
        ("device", "berlin-dc/drift-sw-01", "interface GigabitEthernet1/0/20", "description"),
        ("device", "berlin-dc/drift-sw-02", "interface GigabitEthernet1/0/48", "description"),
        ("device", "berlin-dc/drift-sw-02", "interface GigabitEthernet1/0/1", "description"),
        ("device", "berlin-dc/drift-sw-02", "interface GigabitEthernet1/0/2", "description"),
        ("device", "berlin-dc/drift-sw-02", "interface GigabitEthernet1/0/2", "mtu"),
        ("device", "berlin-dc/drift-sw-02", "interface GigabitEthernet1/0/3", "enabled"),
        ("VLAN", "berlin-dc/100", "", "description"),
        ("VLAN", "berlin-dc/100", "", "status"),
        ("site", "berlin-dc", "", "description"),
        ("prefix", "Management/10.0.100.0/24", "", "description"),
        ("virtual machine", "web-01", "", "vcpus"),
        ("virtual machine", "web-01", "", "status"),
        ("virtual machine", "web-01", "interface eth0", "mtu"),
        ("virtual machine", "web-01", "", "vmid"),
    ]
    got = {(f["kind"], f["object"], f.get("entry", ""), f.get("field", "")) for f in report["findings"]
           if f["class"] == "changed"}
    for w in want:
        expect(f"reported: {w[1]} {w[2]} {w[3]}".replace("  ", " "), w in got, describe(report))
    extra = got - set(want)
    expect("nothing else is reported", not extra and len(report["findings"]) == len(want), f"extra: {sorted(extra)} / {describe(report)}")
    # What is at stake is what the plan of a sync would change: a value the
    # YAML holds is, a value on something the YAML says nothing about is not.
    stake = {(f["object"], f.get("entry", ""), f.get("field", "")): f["at_stake"] for f in report["findings"]}
    expect("a value the YAML declares differently is at stake, exit 2",
           code == 2 and stake.get(("berlin-dc/example-server-01", "", "status"))
           and stake.get(("berlin-dc/100", "", "description"))
           and stake.get(("berlin-dc/drift-sw-01", "interface GigabitEthernet1/0/3", "description")), str(stake))
    expect("a value on a port the YAML does not write is found and is not at stake",
           stake.get(("berlin-dc/drift-sw-01", "interface GigabitEthernet1/0/20", "description")) is False
           and stake.get(("berlin-dc/example-server-02", "interface eth1", "mode")) is False, str(stake))

    record_and_converge("field edits")

    after = git("show", "HEAD:" + switches)
    expect("comments survive, the German ones too",
           all(c in after for c in ("# Switches für den Drift-Test.", "# alle Switches hier sind noch in Planung",
                                    "# Der zweite Switch nutzt die Kurzform.", "# eine Zeile", "# Serverports, alle gleich")),
           after)
    expect("the file's defaults are not rewritten",
           after.split("devices:")[0] == before_switches.split("devices:")[0])
    expect("a value from the defaults is overridden on that device only",
           'status: "active"' in after.split('name: "drift-sw-01"')[1].split("drift-sw-02")[0])
    expect("one port of a range splits the range",
           'GigabitEthernet1/0/{1-2}' in after and '"GigabitEthernet1/0/3"' in after and 'GigabitEthernet1/0/{4-8}' in after, after)
    s = git("show", "HEAD:" + servers)
    expect("a tag is added to the entry's own list, the default's tags are not copied",
           'tags: ["lab", "gpu"] # combined' in s, [l for l in s.splitlines() if "tags" in l])
    stat = git("show", "--numstat", "--format=", "HEAD")
    total = sum(int(l.split("\t")[0]) + int(l.split("\t")[1]) for l in stat.splitlines() if l)
    expect("the change is small", total <= 60, stat)


def addresses():
    section("kinds of change: addresses")
    e0 = iface("example-server-01", "eth0")
    e1 = iface("example-server-02", "eth1")
    # A new address on an interface.
    ip = person("POST", "ipam/ip-addresses/", {
        "address": "10.0.100.77/24", "vrf": nbid("ipam/vrfs/?name=Management"),
        "assigned_object_type": "dcim.interface", "assigned_object_id": e0, "dns_name": "srv01.example.com"})
    settle()
    code, report, _ = drift()
    f = find(report, object="berlin-dc/example-server-01", entry="interface eth0", field="ip")
    expect("a new address is a change of its interface", len(f) == 1 and len(report["findings"]) == 1, describe(report))
    record_and_converge("address added")

    # The address moves to an interface of another device.
    person("PATCH", f"ipam/ip-addresses/{ip['id']}/", {"assigned_object_id": e1})
    # And an address the YAML declares gets a name.
    web = nbid("ipam/ip-addresses/?address=10.0.100.61/24")
    person("PATCH", f"ipam/ip-addresses/{web}/", {"dns_name": "sw02.example.com"})
    settle()
    code, report, _ = drift()
    expect("a moved address: taken out at the old interface",
           len(find(report, object="berlin-dc/example-server-01", entry="interface eth0", field="ip")) == 1, describe(report))
    expect("a moved address: put in at the new interface",
           len(find(report, object="berlin-dc/example-server-02", entry="interface eth1", field="ip")) == 1, describe(report))
    expect("a changed field of a declared address",
           len(find(report, object="berlin-dc/drift-sw-02", entry="interface GigabitEthernet1/0/1", field="ip")) == 1, describe(report))
    record_and_converge("address moved")
    s = read("inventory/hardware/active/servers.yaml")
    expect("the address is gone from the old interface and written at the new",
           s.count("10.0.100.77/24") == 1 and "10.0.100.77/24" in s.split("example-server-02")[1], s)

    # Deleted again.
    person("DELETE", f"ipam/ip-addresses/{ip['id']}/")
    settle()
    code, report, _ = drift()
    expect("a deleted address is a change of its interface",
           len(find(report, object="berlin-dc/example-server-02", entry="interface eth1", field="ip")) == 1, describe(report))
    record_and_converge("address deleted")
    expect("the address is gone from the YAML", "10.0.100.77/24" not in read("inventory/hardware/active/servers.yaml"))


def identity():
    section("kinds of change: renamed, moved, created, deleted, untagged")
    switches = "inventory/hardware/active/drift-switches.yaml"

    # Renamed.
    person("PATCH", f"dcim/devices/{dev('drift-sw-02')}/", {"name": "drift-sw-02-renamed"})
    # Moved to another site and rack.
    test_lab = nbid("dcim/sites/?slug=test-lab")
    rack = listing(f"dcim/racks/?site_id={test_lab}")[0]
    gpu = dev("example-gpu-server-01")
    person("PATCH", f"dcim/devices/{gpu}/", {"site": test_lab, "rack": rack["id"], "position": 5, "face": "front"})
    settle()
    code, report, _ = drift()
    rename = find(report, object="berlin-dc/drift-sw-02", field="name")
    expect("a rename is one change of the name, not delete plus new",
           len(rename) == 1 and rename[0]["netbox"] == "drift-sw-02-renamed"
           and not find(report, **{"class": "deleted"}) and not find(report, **{"class": "unmanaged"}), describe(report))
    expect("a move is a change of site and rack",
           find(report, object="berlin-dc/example-gpu-server-01", field="site")
           and find(report, object="berlin-dc/example-gpu-server-01", field="rack"), describe(report))
    record_and_converge("rename and move")
    expect("the device kept its ID through rename and sync", dev("drift-sw-02-renamed") > 0)
    expect("the moved device is declared at its new site",
           one("dcim/devices/?name=example-gpu-server-01")["site"]["slug"] == "test-lab")

    # Created by hand: a whole object, and an interface on a declared device.
    person("POST", "dcim/sites/", {"name": "Hand Made", "slug": "hand-made"})
    person("POST", "dcim/interfaces/", {"device": dev("drift-sw-01"), "name": "Loopback0", "type": "virtual",
                                        "description": "by hand"})
    settle()
    code, report, _ = drift()
    expect("a new object nobody declares is offered for adoption, not written",
           len(find(report, kind="site", object="hand-made", **{"class": "unmanaged"})) == 1, describe(report))
    expect("a new interface on a declared device is a change of that device",
           len(find(report, object="berlin-dc/drift-sw-01", entry="interface Loopback0")) == 1, describe(report))
    record_and_converge("created by hand")
    expect("the interface is declared", "Loopback0" in read(switches))
    code, report, _ = drift()
    expect("the undeclared site stays listed and does not hold up a sync (exit 0)",
           code == 0 and report["drift"] and not report["at_stake"]
           and len(find(report, kind="site", object="hand-made")) == 1, describe(report))

    # The gitops tag taken off by hand.
    d = dev("drift-sw-01")
    tags = [t for t in api("GET", f"dcim/devices/{d}/")["tags"] if t["slug"] != "gitops"]
    person("PATCH", f"dcim/devices/{d}/", {"tags": [{"id": t["id"]} for t in tags]})
    settle()
    code, report, _ = drift("--write")
    expect("the gitops tag removed by hand is reported on its own",
           len(find(report, object="berlin-dc/drift-sw-01", **{"class": "untagged"})) == 1, describe(report))
    expect("and changes nothing in the YAML", not git("status", "--porcelain"), git("status", "--porcelain"))
    apply()
    settle()
    code, report, _ = drift()
    expect("after the sync put the tag back it is no longer reported",
           not find(report, **{"class": "untagged"}), describe(report))

    # Deleted by hand: a declared interface, and a declared device.
    person("DELETE", f"dcim/interfaces/{iface('drift-sw-01', 'Loopback0')}/")
    person("DELETE", f"dcim/devices/{dev('example-server-02')}/")
    settle()
    code, report, _ = drift("--write")
    expect("a deleted declared device needs a decision",
           len(find(report, object="berlin-dc/example-server-02", entry="", **{"class": "deleted"})) == 1, describe(report))
    expect("a deleted declared interface needs a decision",
           len(find(report, object="berlin-dc/drift-sw-01", entry="interface Loopback0", **{"class": "deleted"})) == 1,
           describe(report))
    expect("its interfaces and addresses are not reported one by one",
           len([f for f in report["findings"] if f["object"] == "berlin-dc/example-server-02"]) == 1, describe(report))
    expect("a deletion is never decided silently", not git("status", "--porcelain"), git("status", "--porcelain"))
    # Decide: keep the device (the sync re-creates it), drop the interface.
    lines = read(switches).splitlines(keepends=True)
    at = next(n for n, l in enumerate(lines) if "Loopback0" in l)
    end = at + 1
    while end < len(lines) and lines[end].startswith(" " * (len(lines[at]) - len(lines[at].lstrip()) + 2)):
        end += 1
    write(switches, "".join(lines[:at] + lines[end:]))
    commit("decided: Loopback0 stays deleted")
    apply()
    settle()
    code, report, _ = drift()
    expect("once decided and synced, the deletions are settled",
           not find(report, **{"class": "deleted"}), describe(report))

    # A cable is reported, not written.
    a = iface("drift-sw-01", "GigabitEthernet1/0/10")
    b = iface("drift-sw-02-renamed", "GigabitEthernet1/0/10")
    cable = person("POST", "dcim/cables/", {
        "a_terminations": [{"object_type": "dcim.interface", "object_id": a}],
        "b_terminations": [{"object_type": "dcim.interface", "object_id": b}]})
    settle()
    code, report, _ = drift()
    expect("a cable plugged by hand is reported for a person to look at",
           len(find(report, kind="cable", **{"class": "unsupported"})) == 1
           and not [f for f in report["findings"] if f["class"] == "changed"], describe(report))
    person("DELETE", f"dcim/cables/{cable['id']}/")
    settle()
    code, report, _ = drift()
    expect("a cable plugged and pulled again is settled",
           not find(report, kind="cable"), describe(report))


def every_kind():
    """What the sync manages and the older tables did not know: the plan of
    a sync says what is at stake for any kind of object."""
    section("every kind the sync manages")
    edits = [
        ("aggregate", "ipam/aggregates/"), ("ASN", "ipam/asns/"), ("RIR", "ipam/rirs/"),
        ("route target", "ipam/route-targets/"), ("IP range", "ipam/ip-ranges/"),
        # By name: an instance may hold custom fields nobody here declares.
        ("custom field", "extras/custom-fields/?name=hw_bios_version"),
    ]
    for kind, path in edits:
        person("PATCH", f"{path.split('?')[0]}{listing(path)[0]['id']}/", {"description": f"{kind}, by hand"})
    settle()
    code, report, _ = drift()
    for kind, _ in edits:
        f = find(report, kind=kind, field="description", **{"class": "changed"})
        expect(f"a {kind} changed by hand is found, with its file, and is at stake",
               len(f) == 1 and f[0]["at_stake"] and f[0].get("file"), describe(report))
    record_and_converge("other definitions")

    # A device type has no writer: the plan says a sync would set it back,
    # so it is reported with the file that declares it.
    dt = nbid("dcim/device-types/?slug=drift-switch-48")
    depth = api("GET", f"dcim/device-types/{dt}/")["is_full_depth"]
    person("PATCH", f"dcim/device-types/{dt}/", {"is_full_depth": not depth})
    settle()
    code, report, _ = drift("--write")
    f = find(report, kind="devicetype")
    expect("a kind without a writer is reported with its file and is at stake, exit 2",
           code == 2 and len(f) == 1 and f[0]["at_stake"] and f[0].get("file", "").endswith("drift-switch.yaml")
           and "is_full_depth" in f[0].get("note", ""), describe(report) + " / " + json.dumps(f)[:300])
    expect("and nothing is written for it", not git("status", "--porcelain"), git("status", "--porcelain"))
    apply()
    settle()
    code, report, _ = drift()
    expect("once the sync set it back it is settled", code == 0 and not find(report, kind="devicetype"), describe(report))

    # A declared cable: an attribute the YAML does not declare is left alone
    # by a sync; the cable pulled is created again by one.
    port = iface("example-server-01", "eth1")
    cable = api("GET", f"dcim/interfaces/{port}/")["cable"]
    person("PATCH", f"dcim/cables/{cable['id']}/", {"label": "patched by hand"})
    settle()
    code, report, _ = drift()
    expect("a cable attribute the YAML has no word on: listed, nothing at stake, exit 0",
           code == 0 and not report["at_stake"] and any("cable" in n and "label" in n for n in report["not_carried"]),
           describe(report) + " / " + str(report["not_carried"]))
    person("DELETE", f"dcim/cables/{cable['id']}/")
    settle()
    code, report, _ = drift()
    f = find(report, kind="cable", **{"class": "deleted"})
    expect("a declared cable pulled by hand: needs a decision, with the file that declares it, exit 2",
           code == 2 and len(f) == 1 and f[0]["at_stake"] and f[0].get("file", "").endswith("servers.yaml")
           and "example-server-01" in f[0]["object"], describe(report) + " / " + json.dumps(f)[:300])
    apply()
    settle()
    code, report, _ = drift()
    expect("once the sync created the cable again it is settled",
           code == 0 and not find(report, kind="cable", **{"class": "deleted"}), describe(report))


def bulk():
    section("bulk edit")
    d = dev("drift-sw-01")
    ports = [i for i in listing(f"dcim/interfaces/?device_id={d}") if i["name"].startswith("GigabitEthernet1/0/")]
    body = [{"id": i["id"], "description": f"bulk {i['name'].rsplit('/', 1)[1]}"} for i in ports]
    person("PATCH", "dcim/interfaces/", body)
    settle()
    code, report, _ = drift()
    changed = [f for f in report["findings"] if f["class"] == "changed"]
    expect(f"a bulk edit of {len(ports)} ports is {len(ports)} findings in one file",
           len(changed) == len(ports) and len({f["file"] for f in changed}) == 1, f"{len(changed)} findings")
    record_and_converge("bulk edit")


def failures_are_loud():
    section("safety: a failed read reports nothing")
    code, report, err = drift(env={"NETBOX_TOKEN": "0" * 40})
    expect("a rejected token: exit 1, no report", code == 1 and report is None, f"exit {code}")
    code, report, err = drift(env={"NETBOX_URL": "http://127.0.0.1:9"})
    expect("an unreachable NetBox: exit 1, no report", code == 1 and report is None, f"exit {code}")


def main():
    setup()
    direction()
    representation()
    field_edits()
    addresses()
    identity()
    every_kind()
    bulk()
    failures_are_loud()
    print(f"\n{checks - failures} of {checks} checks passed")
    return 1 if failures else 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except RuntimeError as e:
        print(f"\n✗ aborted: {e}")
        print(f"{checks - failures} of {checks} checks passed before that")
        sys.exit(1)
