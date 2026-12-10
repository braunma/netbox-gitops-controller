#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Fixture for tests/e2e/export.sh: a NetBox filled in by hand.

  seed      create the objects through the API, none carrying the gitops tag
  snapshot  write every object of every endpoint the export reads to a file
  compare   compare two snapshots: same objects, same fields, tags only gained
  cleanup   delete what `seed` created (and whatever the sync tagged with it)

Everything goes through the REST API directly, never through the controller:
the point is objects the controller did not make.
"""
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request

URL = os.environ["NETBOX_URL"].rstrip("/")
TOKEN = os.environ["NETBOX_TOKEN"]
AUTH = ("Bearer " if TOKEN.startswith("nbt_") else "Token ") + TOKEN
OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))

# Everything the export reads, plus what the sync could create as a side
# effect (manufacturers, module bays, MAC addresses).
ENDPOINTS = [
    "extras/tags", "extras/custom-fields",
    "dcim/device-roles", "dcim/platforms", "dcim/manufacturers",
    "tenancy/tenant-groups", "tenancy/tenants",
    "dcim/sites", "dcim/racks",
    "ipam/vrfs", "ipam/vlan-groups", "ipam/vlans", "ipam/prefixes",
    "dcim/device-types", "dcim/module-types",
    "dcim/interface-templates", "dcim/front-port-templates", "dcim/rear-port-templates",
    "dcim/module-bay-templates", "dcim/device-bay-templates",
    "dcim/console-port-templates", "dcim/console-server-port-templates",
    "dcim/power-port-templates", "dcim/power-outlet-templates",
    "virtualization/cluster-types", "virtualization/cluster-groups", "virtualization/clusters",
    "dcim/devices", "dcim/interfaces", "dcim/front-ports", "dcim/rear-ports",
    "dcim/module-bays", "dcim/modules", "dcim/cables", "ipam/ip-addresses",
    "dcim/power-panels", "dcim/power-feeds", "dcim/power-ports",
    "ipam/rirs", "ipam/aggregates", "ipam/asns", "ipam/route-targets", "ipam/roles",
    "ipam/ip-ranges", "ipam/services",
    "dcim/mac-addresses", "dcim/device-bays", "dcim/power-ports", "dcim/power-outlets",
    "dcim/console-ports", "dcim/console-server-ports",
    "virtualization/virtual-machines", "virtualization/interfaces",
]

# Fields NetBox changes on its own when an object is saved, or that render
# other objects. A difference there says nothing about what the sync sent.
VOLATILE = {"last_updated", "display", "display_url", "url", "tags", "created",
            "tagged_items"}  # a tag's usage counter: the gitops tag's rises


def call(method, path, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(f"{URL}/api/{path}", data=data, method=method,
                                 headers={"Authorization": AUTH, "Content-Type": "application/json",
                                          "Accept": "application/json"})
    try:
        with OPENER.open(req) as r:
            raw = r.read()
            return json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        sys.exit(f"{method} {path} {body}: HTTP {e.code}: {e.read().decode()[:500]}")


def try_call(method, path, body=None):
    """call() that reports an HTTP error instead of exiting."""
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(f"{URL}/api/{path}", data=data, method=method,
                                 headers={"Authorization": AUTH, "Content-Type": "application/json",
                                          "Accept": "application/json"})
    try:
        with OPENER.open(req) as r:
            raw = r.read()
            return json.loads(raw) if raw else None, None
    except urllib.error.HTTPError as e:
        return None, f"HTTP {e.code}: {e.read().decode()[:300]}"


def post(ep, **body):
    return call("POST", f"{ep}/", body)


def patch(ep, oid, **body):
    return call("PATCH", f"{ep}/{oid}/", body)


def list_all(ep, query="limit=1000"):
    out, path = [], f"{ep}/?{query}"
    while path:
        page = call("GET", path)
        out += page["results"]
        nxt = page.get("next")
        path = nxt.split("/api/", 1)[1] if nxt else None
    return out


def one(ep, query):
    query = urllib.parse.urlencode(dict(p.split("=", 1) for p in query.split("&")))
    r = list_all(ep, query)
    if len(r) != 1:
        sys.exit(f"{ep}?{query}: expected one object, found {len(r)}")
    return r[0]


# Every endpoint cleanup() deletes from, in reverse dependency order.
# require_empty() checks the same list.
CLEANUP_ORDER = [
    "ipam/services",
    "dcim/cables",
    "dcim/power-ports",
    "dcim/console-ports",
    "ipam/ip-addresses",
    "dcim/mac-addresses",
    "virtualization/interfaces",
    "virtualization/virtual-machines",
    "dcim/modules",
    "dcim/devices",
    # Rack power (tidy.sh applies it): feeds before their panel, both before
    # the racks and sites they hang on.
    "dcim/power-feeds",
    "dcim/power-panels",
    "virtualization/clusters",
    "virtualization/cluster-groups",
    "virtualization/cluster-types",
    "dcim/module-types",
    "dcim/device-types",
    "ipam/ip-ranges",
    "ipam/prefixes",
    "ipam/aggregates",
    "ipam/asns",
    "ipam/roles",
    "ipam/vlans",
    "ipam/vlan-groups",
    "ipam/vrfs",
    "ipam/route-targets",
    "ipam/rirs",
    "dcim/racks",
    "dcim/sites",
    "tenancy/tenants",
    "tenancy/tenant-groups",
    "dcim/platforms",
    "dcim/manufacturers",
    "dcim/device-roles",
    "extras/custom-fields",
    "extras/tags",
]


def require_empty():
    """Refuse to touch an instance that holds anything already.

    This test creates objects without the gitops tag and deletes every object
    afterwards, untagged ones included. Against a real NetBox that would be a
    disaster, so it only ever runs against one that starts out empty.
    """
    # Every endpoint cleanup() deletes from: an instance holding only tags,
    # custom fields or device types is not empty either.
    for ep in CLEANUP_ORDER:
        # brief: only the count matters. The gitops tag is the one object
        # cleanup() keeps, so it does not make an instance non-empty.
        query = "limit=1&brief=1" + ("&slug__n=gitops" if ep == "extras/tags" else "")
        if call("GET", f"{ep}/?{query}")["count"]:
            sys.exit(f"{URL} is not empty ({ep} has objects). This test deletes untagged objects; "
                     "run it only against a throwaway NetBox (tests/e2e/provision-local.sh).")


def seed():
    require_empty()
    prod = post("extras/tags", name="Production", slug="prod", color="ff0000")
    backup = post("extras/tags", name="Backup", slug="backup", color="00ff00", description="nightly")
    post("extras/custom-fields", name="owner", type="text", object_types=["dcim.device"], label="Owner")
    post("extras/custom-fields", name="vmid", type="integer", object_types=["virtualization.virtualmachine"])

    server = post("dcim/device-roles", name="Server", slug="server", color="0000ff", vm_role=True)
    switch = post("dcim/device-roles", name="Switch", slug="switch", color="00ffff")
    pprole = post("dcim/device-roles", name="Patch Panel", slug="patch-panel", color="aaaaaa")
    dell = post("dcim/manufacturers", name="Dell", slug="dell")
    ubuntu = post("dcim/platforms", name="Ubuntu 24.04", slug="ubuntu-24-04")
    tg = post("tenancy/tenant-groups", name="Internal", slug="internal")
    tenant = post("tenancy/tenants", name="Platform", slug="platform", group=tg["id"], tags=[prod["id"]])

    site = post("dcim/sites", name="Berlin DC", slug="berlin-dc", status="active",
                time_zone="Europe/Berlin", description="main site", tags=[prod["id"]])
    lab = post("dcim/sites", name="Lab", slug="lab", status="planned")
    rack = post("dcim/racks", name="Rack A01", site=site["id"], status="active", u_height=42, tags=[backup["id"]])

    vrf = post("ipam/vrfs", name="prod", rd="65000:1", enforce_unique=True)
    vg = post("ipam/vlan-groups", name="Berlin VLANs", slug="berlin-vlans",
              scope_type="dcim.site", scope_id=site["id"], vid_ranges=[[1, 4094]])
    mgmt = post("ipam/vlans", name="mgmt", vid=100, site=site["id"], group=vg["id"], tags=[prod["id"]])
    data = post("ipam/vlans", name="data", vid=200, site=site["id"], group=vg["id"], status="reserved")
    post("ipam/vlans", name="lab-net", vid=300, site=lab["id"])
    post("ipam/prefixes", prefix="10.0.0.0/24", scope_type="dcim.site", scope_id=site["id"],
         vrf=vrf["id"], vlan=mgmt["id"], description="mgmt net")
    post("ipam/prefixes", prefix="10.9.0.0/16", status="container", is_pool=False)

    # Device types; creating a device instantiates their templates.
    r740 = post("dcim/device-types", model="PowerEdge R740", slug="r740", manufacturer=dell["id"],
                u_height=2, is_full_depth=True, part_number="R740-X", tags=[prod["id"]])
    for n in ("eth0", "eth1", "eth2", "eth3"):
        post("dcim/interface-templates", device_type=r740["id"], name=n, type="10gbase-t")
    post("dcim/interface-templates", device_type=r740["id"], name="idrac", type="1000base-t", mgmt_only=True)
    post("dcim/module-bay-templates", device_type=r740["id"], name="PCIe 1", position="1")
    sw = post("dcim/device-types", model="S5248F", slug="s5248f", manufacturer=dell["id"], u_height=1)
    for n in ("Eth1/1", "Eth1/2", "Eth1/3", "Eth1/10"):
        post("dcim/interface-templates", device_type=sw["id"], name=n, type="25gbase-x-sfp28")
    pp12 = post("dcim/device-types", model="PP-12", slug="pp-12", manufacturer=dell["id"], u_height=1, is_full_depth=False)
    rpt = post("dcim/rear-port-templates", device_type=pp12["id"], name="R1", type="mpo", positions=12)
    for i in (1, 2):
        post("dcim/front-port-templates", device_type=pp12["id"], name=str(i), type="lc",
             rear_ports=[{"position": 1, "rear_port": rpt["id"], "rear_port_position": i}])
    gpu = post("dcim/module-types", model="A100 GPU", manufacturer=dell["id"], part_number="A100")
    post("dcim/interface-templates", module_type=gpu["id"], name="gpu{module}", type="other")

    srv = post("dcim/devices", name="srv-01", site=site["id"], role=server["id"], device_type=r740["id"],
               rack=rack["id"], position=10, face="front", serial="ABC123", asset_tag="INV-1",
               platform=ubuntu["id"], tenant=tenant["id"], tags=[prod["id"], backup["id"]],
               custom_fields={"owner": "team-a"}, description="database host")
    swd = post("dcim/devices", name="sw-01", site=site["id"], role=switch["id"], device_type=sw["id"],
               rack=rack["id"], position=40, face="rear", status="planned")
    pp = post("dcim/devices", name="pp-01", site=site["id"], role=pprole["id"], device_type=pp12["id"],
              rack=rack["id"], position=42, face="front")
    post("dcim/devices", name="lab-srv", site=lab["id"], role=server["id"], device_type=r740["id"], status="offline")

    def iface(dev, name):
        return one("dcim/interfaces", f"device_id={dev['id']}&name={name}")

    e0 = iface(srv, "eth0")
    patch("dcim/interfaces", e0["id"], mtu=9000, mode="access", untagged_vlan=mgmt["id"], description="uplink")
    bond = post("dcim/interfaces", device=srv["id"], name="bond0", type="lag", mode="tagged",
                tagged_vlans=[mgmt["id"], data["id"]])
    patch("dcim/interfaces", iface(srv, "eth1")["id"], lag=bond["id"], tags=[backup["id"]])
    patch("dcim/interfaces", iface(srv, "eth2")["id"], lag=bond["id"])
    patch("dcim/interfaces", iface(srv, "eth3")["id"], enabled=False)
    post("dcim/interfaces", device=srv["id"], name="usb0", type="virtual")  # not in the template

    ip = post("ipam/ip-addresses", address="10.0.0.10/24", vrf=vrf["id"], dns_name="srv-01.example.net",
              assigned_object_type="dcim.interface", assigned_object_id=e0["id"])
    patch("dcim/devices", srv["id"], primary_ip4=ip["id"])
    # A second address on the same interface, in another role: it is
    # exported with the first as an `ips` list.
    ip2 = post("ipam/ip-addresses", address="10.0.0.11/24", vrf=vrf["id"], status="reserved", role="secondary",
               assigned_object_type="dcim.interface", assigned_object_id=e0["id"])
    # In the global table, inside the VRF's prefix: must not be declared.
    post("ipam/ip-addresses", address="10.0.0.20/24",
         assigned_object_type="dcim.interface", assigned_object_id=iface(swd, "Eth1/3")["id"])

    bay = one("dcim/module-bays", f"device_id={srv['id']}&name=PCIe 1")
    post("dcim/modules", device=srv["id"], module_bay=bay["id"], module_type=gpu["id"], serial="GPU1")

    sw1, sw2 = iface(swd, "Eth1/1"), iface(swd, "Eth1/2")
    patch("dcim/interfaces", sw2["id"], enabled=False, description="to panel")
    fp1 = one("dcim/front-ports", f"device_id={pp['id']}&name=1")
    # Switch side as A: the export has to choose the end itself.
    post("dcim/cables", a_terminations=[{"object_type": "dcim.interface", "object_id": sw1["id"]}],
         b_terminations=[{"object_type": "dcim.interface", "object_id": e0["id"]}],
         type="cat6a", color="0000ff", length=3, length_unit="m", label="C-001")
    post("dcim/cables", a_terminations=[{"object_type": "dcim.frontport", "object_id": fp1["id"]}],
         b_terminations=[{"object_type": "dcim.interface", "object_id": sw2["id"]}], type="mmf-om4")

    ct = post("virtualization/cluster-types", name="Proxmox", slug="proxmox")
    cg = post("virtualization/cluster-groups", name="Prod", slug="prod-clusters")
    cl = post("virtualization/clusters", name="pve-berlin", type=ct["id"], group=cg["id"],
              scope_type="dcim.site", scope_id=site["id"], tenant=tenant["id"])
    vm = post("virtualization/virtual-machines", name="web-01", cluster=cl["id"], site=site["id"],
              role=server["id"], platform=ubuntu["id"], tenant=tenant["id"], vcpus=4, memory=8192,
              disk=100, tags=[prod["id"]], custom_fields={"vmid": 101})
    vif = post("virtualization/interfaces", virtual_machine=vm["id"], name="eth0", mode="access",
               untagged_vlan=data["id"], mtu=1500)
    mac = post("dcim/mac-addresses", mac_address="AA:BB:CC:DD:EE:01",
               assigned_object_type="virtualization.vminterface", assigned_object_id=vif["id"])
    patch("virtualization/interfaces", vif["id"], primary_mac_address=mac["id"])
    vip = post("ipam/ip-addresses", address="10.0.1.5/24", assigned_object_type="virtualization.vminterface",
               assigned_object_id=vif["id"])
    patch("virtualization/virtual-machines", vm["id"], primary_ip4=vip["id"])
    # Dual stack: an IPv6 address on the same interface, primary for IPv6.
    vip6 = post("ipam/ip-addresses", address="2001:db8:1::5/64", assigned_object_type="virtualization.vminterface",
                assigned_object_id=vif["id"], dns_name="web-01.example.net", role="anycast")
    patch("virtualization/virtual-machines", vm["id"], primary_ip6=vip6["id"])
    post("virtualization/virtual-machines", name="standalone", site=lab["id"], status="staged")

    # The rest of IPAM.
    rir = post("ipam/rirs", name="RFC 1918", slug="rfc1918", is_private=True, description="private")
    post("ipam/aggregates", prefix="10.0.0.0/8", rir=rir["id"], date_added="2024-01-15", tenant=tenant["id"],
         tags=[prod["id"]])
    post("ipam/asns", asn=4200000001, rir=rir["id"], sites=[site["id"]], description="fabric")
    rt1 = post("ipam/route-targets", name="65000:1", tenant=tenant["id"])
    rt2 = post("ipam/route-targets", name="65000:2")
    patch("ipam/vrfs", vrf["id"], import_targets=[rt1["id"], rt2["id"]], export_targets=[rt1["id"]])
    pools = post("ipam/roles", name="Pools", slug="pools")
    post("ipam/prefixes", prefix="10.0.9.0/24", vrf=vrf["id"], role=pools["id"], description="role-bearing")
    post("ipam/vlans", name="pooled", vid=900, site=site["id"], group=vg["id"], role=pools["id"])
    post("ipam/ip-ranges", start_address="10.0.0.100/24", end_address="10.0.0.150/24", vrf=vrf["id"],
         role=pools["id"], status="reserved", mark_utilized=True, description="DHCP")
    post("ipam/ip-addresses", address="10.0.0.5/24", vrf=vrf["id"], role="vip", dns_name="vip.example.net",
         tenant=tenant["id"], description="keepalived")
    version = tuple(int(x) for x in call("GET", "status/")["netbox-version"].split(".")[:2])
    def service(parent_type, legacy, parent_id, **body):
        if version >= (4, 3):
            body.update(parent_object_type=parent_type, parent_object_id=parent_id)
        else:
            body[legacy] = parent_id
        post("ipam/services", **body)
    service("dcim.device", "device", srv["id"], name="ssh", protocol="tcp", ports=[22],
            ipaddresses=[ip["id"], ip2["id"]], description="admin")
    service("virtualization.virtualmachine", "virtual_machine", vm["id"], name="https", protocol="tcp",
            ports=[443, 8443])
    print("seeded")


def bulk(ep, items, size=250):
    out = []
    for i in range(0, len(items), size):
        out += call("POST", f"{ep}/", items[i:i + size])
    return out


def seed_scale(servers_per_site):
    """A large hand-made instance, created in bulk through the API.

    Four sites, each with racks, a VLAN group, VLANs and their prefixes,
    two switches, two patch panels and `servers_per_site` servers: an access
    port with an address and a cable straight to a switch or through both
    panels (cord, backbone, cord), a LAG of two NICs carrying VLANs, a GPU
    module, tags and custom field values here and there. Then two clusters
    with a VM per server, each with an addressed interface.
    """
    import random
    require_empty()
    rnd = random.Random(4711)
    tag_ids = [post("extras/tags", name=n.title(), slug=n, color=c)["id"]
               for n, c in (("prod", "ff0000"), ("backup", "00ff00"), ("pci", "0000ff"), ("legacy", "999999"))]
    post("extras/custom-fields", name="owner", type="text", object_types=["dcim.device"])
    post("extras/custom-fields", name="vmid", type="integer", object_types=["virtualization.virtualmachine"])
    server = post("dcim/device-roles", name="Server", slug="server", color="0000ff", vm_role=True)
    switch = post("dcim/device-roles", name="Switch", slug="switch", color="00ffff")
    pprole = post("dcim/device-roles", name="Patch Panel", slug="patch-panel", color="aaaaaa")
    dell = post("dcim/manufacturers", name="Dell", slug="dell")
    vrf = post("ipam/vrfs", name="prod", rd="65000:1")

    srvt = post("dcim/device-types", model="PowerEdge R650", slug="r650", manufacturer=dell["id"], u_height=1)
    bulk("dcim/interface-templates", [{"device_type": srvt["id"], "name": n, "type": t, "mgmt_only": n == "idrac"}
                                      for n, t in (("idrac", "1000base-t"), ("eth0", "25gbase-x-sfp28"),
                                                   ("eth1", "25gbase-x-sfp28"), ("eth2", "25gbase-x-sfp28"),
                                                   ("eth3", "25gbase-x-sfp28"))])
    post("dcim/module-bay-templates", device_type=srvt["id"], name="PCIe 1", position="1")
    post("dcim/power-port-templates", device_type=srvt["id"], name="PSU1", type="iec-60320-c14", maximum_draw=800)
    swt = post("dcim/device-types", model="S5248F-ON", slug="s5248f-on", manufacturer=dell["id"], u_height=1)
    bulk("dcim/interface-templates", [{"device_type": swt["id"], "name": f"Eth1/{i}", "type": "25gbase-x-sfp28"}
                                      for i in range(1, 49)])
    ports = 48
    ppt = post("dcim/device-types", model="PP-48", slug="pp-48", manufacturer=dell["id"], u_height=1)
    rears = bulk("dcim/rear-port-templates", [{"device_type": ppt["id"], "name": f"R{i}", "type": "lc", "positions": 1}
                                              for i in range(1, ports + 1)])
    bulk("dcim/front-port-templates", [{"device_type": ppt["id"], "name": str(i), "type": "lc",
                                        "rear_ports": [{"position": 1, "rear_port": r["id"], "rear_port_position": 1}]}
                                       for i, r in enumerate(rears, 1)])
    gpu = post("dcim/module-types", model="A100", manufacturer=dell["id"])

    ct = post("virtualization/cluster-types", name="Proxmox", slug="proxmox")
    vms = []
    for s in range(4):
        site = post("dcim/sites", name=f"DC {s}", slug=f"dc-{s}", tags=[tag_ids[0]] if s % 2 == 0 else [])
        racks = bulk("dcim/racks", [{"name": f"R{s}{r:02d}", "site": site["id"], "u_height": 42}
                                    for r in range(1, 11)])
        vg = post("ipam/vlan-groups", name=f"VLANs {s}", slug=f"vlans-{s}", scope_type="dcim.site", scope_id=site["id"])
        vlans = bulk("ipam/vlans", [{"name": f"vlan{v}", "vid": v, "site": site["id"], "group": vg["id"],
                                     "tags": [tag_ids[1]] if v % 7 == 0 else []} for v in range(10, 30)])
        bulk("ipam/prefixes", [{"prefix": f"10.{s}.{i}.0/24", "vrf": vrf["id"], "vlan": v["id"],
                                "scope_type": "dcim.site", "scope_id": site["id"]} for i, v in enumerate(vlans)])
        sws = bulk("dcim/devices", [{"name": f"sw-{s}-{i}", "site": site["id"], "role": switch["id"],
                                     "device_type": swt["id"], "rack": racks[0]["id"], "position": 40 + i, "face": "front"}
                                    for i in (1, 2)])
        pps = bulk("dcim/devices", [{"name": f"pp-{s}-{x}", "site": site["id"], "role": pprole["id"],
                                     "device_type": ppt["id"], "rack": racks[r]["id"], "position": 38, "face": "front"}
                                    for x, r in (("a", 1), ("b", 0))])
        srvs = []
        for i in range(servers_per_site):
            d = {"name": f"srv-{s}-{i:03d}", "site": site["id"], "role": server["id"], "device_type": srvt["id"],
                 "rack": racks[1 + i % 9]["id"], "position": 1 + (i // 9) * 1, "face": "front",
                 "status": rnd.choice(["active", "active", "active", "planned", "offline"]),
                 "serial": f"SN{s}{i:05d}", "tags": rnd.sample(tag_ids, rnd.randint(0, 2))}
            if i % 3 == 0:
                d["custom_fields"] = {"owner": f"team-{i % 5}"}
            if i % 4 == 0:
                d["asset_tag"] = f"A-{s}-{i}"
            srvs.append(d)
        srvs = bulk("dcim/devices", srvs)
        ifs = {}
        for o in list_all("dcim/interfaces", f"site_id={site['id']}&limit=1000"):
            ifs[(o["device"]["id"], o["name"])] = o
        fps = {(o["device"]["id"], o["name"]): o for o in list_all("dcim/front-ports", f"site_id={site['id']}&limit=1000")}
        rps = {(o["device"]["id"], o["name"]): o for o in list_all("dcim/rear-ports", f"site_id={site['id']}&limit=1000")}
        bays = {o["device"]["id"]: o for o in list_all("dcim/module-bays", f"site_id={site['id']}&limit=1000")}

        lags = bulk("dcim/interfaces", [{"device": d["id"], "name": "bond0", "type": "lag", "mode": "tagged",
                                         "tagged_vlans": [v["id"] for v in rnd.sample(vlans, 3)]} for d in srvs])
        patches, ips, cables, modules = [], [], [], []
        for i, (d, lag) in enumerate(zip(srvs, lags)):
            v = vlans[i % len(vlans)]
            e0 = ifs[(d["id"], "eth0")]
            patches.append({"id": e0["id"], "mode": "access", "untagged_vlan": v["id"],
                            "mtu": 9000 if i % 2 else None, "description": f"uplink {i}" if i % 5 == 0 else ""})
            patches.append({"id": ifs[(d["id"], "eth1")]["id"], "lag": lag["id"],
                            "tags": [tag_ids[2]] if i % 6 == 0 else []})
            patches.append({"id": ifs[(d["id"], "eth2")]["id"], "lag": lag["id"]})
            if i % 10 == 0:
                patches.append({"id": ifs[(d["id"], "eth3")]["id"], "enabled": False})
            ips.append({"address": f"10.{s}.{i % len(vlans)}.{10 + i // len(vlans)}/24", "vrf": vrf["id"],
                        "assigned_object_type": "dcim.interface", "assigned_object_id": e0["id"],
                        "dns_name": f"srv-{s}-{i:03d}.example.net"})
            port = i % ports + 1
            sw = sws[i // ports % 2] if i < 2 * ports else None
            if i < ports:  # straight to a switch
                cables.append((("dcim.interface", e0["id"]), ("dcim.interface", ifs[(sws[0]["id"], f"Eth1/{port}")]["id"]),
                               {"type": "dac-passive", "length": 3, "length_unit": "m"}))
            elif i < 2 * ports:  # cord, backbone, cord
                cables.append((("dcim.interface", e0["id"]), ("dcim.frontport", fps[(pps[0]["id"], str(port))]["id"]),
                               {"type": "mmf-om4", "color": "00ffff"}))
                cables.append((("dcim.rearport", rps[(pps[0]["id"], f"R{port}")]["id"]),
                               ("dcim.rearport", rps[(pps[1]["id"], f"R{port}")]["id"]), {"type": "mmf-om4"}))
                cables.append((("dcim.frontport", fps[(pps[1]["id"], str(port))]["id"]),
                               ("dcim.interface", ifs[(sws[1]["id"], f"Eth1/{port}")]["id"]), {}))
            if i % 4 == 0:
                modules.append({"device": d["id"], "module_bay": bays[d["id"]]["id"], "module_type": gpu["id"],
                                "serial": f"GPU{s}{i:04d}"})
        for p in patches:
            if p.get("mtu") is None:
                p.pop("mtu", None)
        for i in range(0, len(patches), 250):
            call("PATCH", "dcim/interfaces/", patches[i:i + 250])
        made = bulk("ipam/ip-addresses", ips)
        for i in range(0, len(srvs), 250):
            call("PATCH", "dcim/devices/", [{"id": d["id"], "primary_ip4": ip["id"]}
                                           for d, ip in zip(srvs[i:i + 250], made[i:i + 250])])
        bulk("dcim/cables", [{"a_terminations": [{"object_type": a[0], "object_id": a[1]}],
                              "b_terminations": [{"object_type": b[0], "object_id": b[1]}], **extra}
                             for a, b, extra in cables])
        bulk("dcim/modules", modules)

        cl = post("virtualization/clusters", name=f"pve-{s}", type=ct["id"], scope_type="dcim.site", scope_id=site["id"])
        vms += [{"name": f"vm-{s}-{i:03d}", "cluster": cl["id"], "site": site["id"], "role": server["id"],
                 "vcpus": rnd.choice([2, 4, 8]), "memory": rnd.choice([4096, 8192]), "disk": 50,
                 "custom_fields": {"vmid": 1000 * (s + 1) + i}, "tags": rnd.sample(tag_ids, rnd.randint(0, 1)),
                 "_vlan": vlans[i % len(vlans)]["id"], "_net": (s, i)} for i in range(servers_per_site)]

    extras = [(v.pop("_vlan"), v.pop("_net")) for v in vms]
    made = bulk("virtualization/virtual-machines", vms)
    vifs = bulk("virtualization/interfaces", [{"virtual_machine": vm["id"], "name": "eth0", "mode": "access",
                                               "untagged_vlan": vl} for vm, (vl, _) in zip(made, extras)])
    vips = bulk("ipam/ip-addresses", [{"address": f"10.{100 + s}.{i // 250}.{i % 250 + 1}/16",
                                       "assigned_object_type": "virtualization.vminterface",
                                       "assigned_object_id": vi["id"]} for vi, (_, (s, i)) in zip(vifs, extras)])
    for i in range(0, len(made), 250):
        call("PATCH", "virtualization/virtual-machines/",
             [{"id": vm["id"], "primary_ip4": ip["id"]} for vm, ip in zip(made[i:i + 250], vips[i:i + 250])])
    counts = {ep: call("GET", f"{ep}/?limit=1")["count"] for ep in
              ("dcim/devices", "dcim/interfaces", "dcim/cables", "ipam/ip-addresses", "virtualization/virtual-machines")}
    print("seeded " + ", ".join(f"{v} {k.split('/')[1]}" for k, v in counts.items()))


def snapshot(path):
    snap = {ep: {str(o["id"]): o for o in list_all(ep)} for ep in ENDPOINTS}
    with open(path, "w") as f:
        json.dump(snap, f, indent=1, sort_keys=True)
    print(f"{sum(len(v) for v in snap.values())} objects")


def tag_slugs(o):
    return sorted(t["slug"] for t in o.get("tags") or [])


def stable(value):
    """A value with the VOLATILE fields taken out at every depth: NetBox
    embeds whole objects in some fields (a VRF's route targets), and an
    embedded object's own tag and timestamp change when that object is
    adopted, not when the one embedding it is."""
    if isinstance(value, dict):
        return {k: stable(v) for k, v in value.items() if k not in VOLATILE}
    if isinstance(value, list):
        return [stable(v) for v in value]
    return value


def compare(before_path, after_path):
    before, after = json.load(open(before_path)), json.load(open(after_path))
    problems, adopted = [], 0
    for ep in ENDPOINTS:
        b, a = before.get(ep, {}), after.get(ep, {})
        for oid in sorted(set(a) - set(b), key=int):
            # The controller's own tag, on a NetBox it never wrote to before.
            if ep == "extras/tags" and a[oid].get("slug") == "gitops":
                continue
            problems.append(f"{ep} {oid} ({a[oid].get('display')}) was CREATED")
        for oid in sorted(set(b) - set(a), key=int):
            problems.append(f"{ep} {oid} ({b[oid].get('display')}) was DELETED")
        for oid in sorted(set(a) & set(b), key=int):
            ob, oa = b[oid], a[oid]
            for k in sorted(set(ob) | set(oa)):
                if k in VOLATILE:
                    continue
                if stable(ob.get(k)) != stable(oa.get(k)):
                    problems.append(f"{ep} {oid} ({ob.get('display')}): {k}: {json.dumps(ob.get(k))[:120]} -> {json.dumps(oa.get(k))[:120]}")
            if "tags" in ob:
                tb, ta = tag_slugs(ob), tag_slugs(oa)
                lost = set(tb) - set(ta)
                if lost:
                    problems.append(f"{ep} {oid} ({ob.get('display')}) LOST tags {sorted(lost)}")
                if set(ta) - set(tb) - {"gitops"}:
                    problems.append(f"{ep} {oid} ({ob.get('display')}) gained tags {sorted(set(ta) - set(tb))}")
                if "gitops" in ta and "gitops" not in tb:
                    adopted += 1
    for p in problems:
        print(f"    {p}")
    print(f"adopted={adopted} problems={len(problems)}")
    return 1 if problems else 0


def managed_count(snapshot_path):
    """How many objects in a snapshot carry the gitops tag."""
    snap = json.load(open(snapshot_path))
    return sum(1 for objs in snap.values() for o in objs.values() if "gitops" in tag_slugs(o))


def untagged(snapshot_path, ep, field, value):
    """Exit 0 if the object is in the snapshot without the gitops tag."""
    snap = json.load(open(snapshot_path))
    for o in snap[ep].values():
        if o.get(field) == value:
            return 0 if "gitops" not in tag_slugs(o) else 1
    return 2


def cleanup():
    # Only ever called by export.sh after `seed` verified the instance was
    # empty, so everything in it is this test's. Reverse dependency order.
    if os.environ.get("E2E_EXPORT_OWNS_INSTANCE") != "1":
        sys.exit("cleanup deletes every object; export.sh sets E2E_EXPORT_OWNS_INSTANCE=1 once it knows the instance is its own")
    # Several passes: a chassis cannot go while a blade sits in it, and the
    # order of a few dependencies varies with the data.
    for _ in range(4):
        left = 0
        for ep in CLEANUP_ORDER:
            objs = [o for o in list_all(ep) if not (ep == "extras/tags" and o["slug"] == "gitops")]
            if ep == "dcim/devices":
                objs.sort(key=lambda o: o.get("parent_device") is None)  # children first
            for i in range(0, len(objs), 200):
                chunk = [{"id": o["id"]} for o in objs[i:i + 200]]
                _, err = try_call("DELETE", f"{ep}/", chunk)
                if err:
                    for o in chunk:
                        _, err = try_call("DELETE", f"{ep}/{o['id']}/")
                        left += 1 if err else 0
        if not left:
            break
    print("clean")


def wipe_managed():
    """Delete every object that carries the gitops tag, as `--full --prune`
    on an empty data directory did before D13 (it now deletes only what a
    commit removed). Tags and custom fields stay, as they did. Like guard.sh,
    it runs only against a NetBox on this machine unless
    E2E_ALLOW_REMOTE_NETBOX=yes says the remote one is disposable."""
    host = (urllib.parse.urlsplit(URL).hostname or "").lower()
    if host not in ("127.0.0.1", "localhost", "::1") and os.environ.get("E2E_ALLOW_REMOTE_NETBOX") != "yes":
        sys.exit(f"error: NETBOX_URL points at '{host or '?'}', which is not this machine; wipe-managed deletes every"
                 " gitops-tagged object there. Set E2E_ALLOW_REMOTE_NETBOX=yes for a disposable remote NetBox.")
    for _ in range(4):
        left = 0
        for ep in CLEANUP_ORDER:
            if ep.startswith("extras/"):
                continue
            _, err = try_call("GET", f"{ep}/?tag=gitops&limit=1")
            if err:
                continue  # not a taggable endpoint
            objs = list_all(ep, "tag=gitops&limit=1000")
            if ep == "dcim/devices":
                objs.sort(key=lambda o: o.get("parent_device") is None)  # children first
            for o in objs:
                _, err = try_call("DELETE", f"{ep}/{o['id']}/")
                left += 1 if err else 0
        if not left:
            break
    print("wiped")


def untag():
    """Take the gitops tag off every object: what the controller made becomes
    what a person made, with every other tag it carries left in place."""
    gitops = list_all("extras/tags", "slug=gitops")
    if not gitops:
        return
    gid = gitops[0]["id"]
    n = 0
    for ep in ENDPOINTS:
        objs, err = [], None
        path = f"{ep}/?tag=gitops&limit=1000"
        while path:
            page, err = try_call("GET", path)
            if err:
                break  # not a taggable endpoint
            objs += page["results"]
            nxt = page.get("next")
            path = nxt.split("/api/", 1)[1] if nxt else None
        objs = [o for o in objs if "tags" in o]  # tags themselves, filtered by tag
        for i in range(0, len(objs), 200):
            body = [{"id": o["id"], "tags": [t["id"] for t in o["tags"] if t["id"] != gid]}
                    for o in objs[i:i + 200]]
            _, err = try_call("PATCH", f"{ep}/", body)
            if err:
                sys.exit(f"untag {ep}: {err}")
            n += len(body)
    print(f"untagged {n}")


if __name__ == "__main__":
    cmd = sys.argv[1]
    if cmd == "seed":
        seed()
    elif cmd == "snapshot":
        snapshot(sys.argv[2])
    elif cmd == "compare":
        sys.exit(compare(sys.argv[2], sys.argv[3]))
    elif cmd == "untagged":
        sys.exit(untagged(*sys.argv[2:6]))
    elif cmd == "cleanup":
        cleanup()
    elif cmd == "untag":
        untag()
    elif cmd == "wipe-managed":
        wipe_managed()
    elif cmd == "managed-count":
        print(managed_count(sys.argv[2]))
    elif cmd == "seed-scale":
        seed_scale(int(sys.argv[2]))
    else:
        sys.exit(f"unknown command {cmd}")
