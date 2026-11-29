// SPDX-License-Identifier: Apache-2.0

// Package discovery holds the normalized, source-agnostic view of facts
// observed about running infrastructure.
//
// Every source adapter — the compiled-in Proxmox collector, the iDRAC JSON
// ingest adapter, anything added later — produces a Snapshot, and everything
// downstream (matching against the declared inventory, writing YAML) consumes
// one. Adding a source therefore means writing one adapter, not touching the
// pipeline.
//
// A Snapshot is a description of what was seen, never an instruction. Nothing
// in this package writes to NetBox. Discovered facts reach NetBox by being
// written into this repository's YAML, reviewed as a merge request, and
// reconciled like every hand-written line — with one exception, the hardware
// facts `scan` writes directly through pkg/facts. See docs/INGEST.md.
//
// Zero means "not reported". A source that could not read a fact leaves the
// field at its zero value, and the YAML writer never writes a zero-valued
// fact — so a scan that fails to read the power draw leaves the last known
// value in the repository rather than blanking it.
package discovery

import "time"

// Snapshot is one source's observation of one point in time.
type Snapshot struct {
	// Source names the adapter and the instance it read, e.g. "pve-prod" for a
	// configured Proxmox source or "idrac-json" for an ingested document. It
	// is used in generated file paths, so keep it filesystem-safe.
	Source string `json:"source"`
	// SourceVersion is the version of the system that produced the facts (the
	// Proxmox release, the importer build). Recorded for provenance only.
	SourceVersion string `json:"source_version,omitempty"`
	// CollectedAt is when the source observed these facts, not when they were
	// ingested.
	CollectedAt time.Time `json:"collected_at"`

	Devices []Device `json:"devices,omitempty"`
	VMs     []VM     `json:"vms,omitempty"`
	// DNSRecords are the address records a DNS source reports. They describe
	// IP addresses, not machines: ingest matches each one to an address the
	// repository declares and writes nothing for an address it does not.
	DNSRecords []DNSRecord `json:"dns_records,omitempty"`
}

// DNS record types a DNSRecord can carry.
const (
	DNSTypeA    = "A"
	DNSTypeAAAA = "AAAA"
	DNSTypePTR  = "PTR"
)

// DNSRecord ties one name to one address.
//
// A forward record (A, AAAA) and a reverse record (PTR) are normalized to the
// same shape by the adapter: Name is the fully qualified host name, lower
// case and without the trailing dot, and Address is the bare IP address the
// record points at or, for a PTR, the address its reverse owner name encodes.
// Types that do not name an address (CNAME, MX, TXT) are not reported.
type DNSRecord struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Address string `json:"address"`
	// Zone is the zone the record was read from, for messages only.
	Zone string `json:"zone,omitempty"`
}

// VM is a discovered virtual machine.
type VM struct {
	Name string `json:"name"`
	// Cluster is the name of the cluster the VM runs on, as the source calls
	// it. Matching resolves it against the declared clusters.
	Cluster string `json:"cluster,omitempty"`
	// Node is the individual hypervisor host inside that cluster.
	Node string `json:"node,omitempty"`
	// Status is already mapped to a NetBox virtual-machine status value
	// ("active", "offline", ...) by the adapter, not left in the source's own
	// vocabulary.
	Status   string `json:"status,omitempty"`
	VCPUs    int    `json:"vcpus,omitempty"`
	MemoryMB int    `json:"memory_mb,omitempty"`
	DiskGB   int    `json:"disk_gb,omitempty"`
	Platform string `json:"platform,omitempty"`
	// VMID is the hypervisor's numeric identifier (the Proxmox VMID), stored
	// in NetBox as the `vmid` custom field.
	VMID       int   `json:"vmid,omitempty"`
	Interfaces []NIC `json:"interfaces,omitempty"`
}

// Device is a discovered physical device.
type Device struct {
	// Name is the device's own idea of its name (its hostname), which is a
	// guess at best: the repository, not the machine, owns device names.
	Name         string `json:"name,omitempty"`
	Serial       string `json:"serial,omitempty"`
	ServiceTag   string `json:"service_tag,omitempty"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Model        string `json:"model,omitempty"`
	// MgmtIP is the address the device was scanned on (its BMC). It is the
	// strongest matching signal there is, because it is how the scan reached
	// this machine and not another one.
	MgmtIP     string        `json:"mgmt_ip,omitempty"`
	Interfaces []NIC         `json:"interfaces,omitempty"`
	HW         HardwareFacts `json:"hw,omitempty"`
	// PowerSupplies lists the PSU bays the controller reported, empty ones
	// included, in slot order.
	PowerSupplies []PowerSupply `json:"power_supplies,omitempty"`
}

// PowerSupply is one PSU bay as a controller reports it.
type PowerSupply struct {
	// Slot is the bay number, counted from 1.
	Slot int `json:"slot"`
	// Present is false for an empty bay.
	Present bool `json:"present"`
	// PartNumber is the vendor's part number, e.g. Dell's "07DWXYA02".
	PartNumber string `json:"part_number,omitempty"`
	// Model is the vendor's description, e.g. "PWR SPLY,1400W,RDNT,LTON".
	Model         string `json:"model,omitempty"`
	Serial        string `json:"serial,omitempty"`
	CapacityWatts int    `json:"capacity_watts,omitempty"`
}

// HardwareFacts is the inventory an out-of-band controller reports about a
// physical machine. Each field maps to one `hw_*` custom field in NetBox; the
// mapping and the whitelist that governs it live in pkg/ingest.
//
// Some of these are volatile by nature — the power draw and the last-inventory
// timestamp change on every scan — and are written to git anyway, so the diff
// is the record. How often that churns is a property of the CI schedule, not
// of this tool.
type HardwareFacts struct {
	CPUCount int    `json:"cpu_count,omitempty"`
	CPUModel string `json:"cpu_model,omitempty"`
	// CPUCores is the physical core count of one socket, not of the machine.
	CPUCores int `json:"cpu_cores,omitempty"`

	RAMTotalGB        int    `json:"ram_total_gb,omitempty"`
	RAMSlotsTotal     int    `json:"ram_slots_total,omitempty"`
	RAMSlotsUsed      int    `json:"ram_slots_used,omitempty"`
	RAMSlotsAvailable int    `json:"ram_slots_available,omitempty"`
	MemoryType        string `json:"memory_type,omitempty"`
	MemorySpeedMHz    int    `json:"memory_speed_mhz,omitempty"`

	DiskCount int `json:"disk_count,omitempty"`
	// StorageSummary groups the drives by capacity, e.g. "2x745GB, 16x14306GB".
	StorageSummary string `json:"storage_summary,omitempty"`
	// StorageTotalTB is kept numeric here and rendered to two decimals where it
	// is written, so the YAML matches what the iDRAC importer puts in NetBox.
	StorageTotalTB float64 `json:"storage_total_tb,omitempty"`

	// GPUsRead says that the source looked for GPUs, which is what tells "no
	// GPU" (a fact, written as 0) from "not looked" (nothing written).
	GPUsRead bool `json:"gpus_read,omitempty"`
	GPUCount int  `json:"gpu_count,omitempty"`
	// GPUModel groups the cards by model, e.g. "3× Tesla T4".
	GPUModel string `json:"gpu_model,omitempty"`
	// GPUMemoryGB is the memory of all cards together; 0 when the controller
	// does not report it, which is the usual case on an iDRAC.
	GPUMemoryGB int `json:"gpu_memory_gb,omitempty"`

	BIOSVersion string `json:"bios_version,omitempty"`

	// PowerState is the source's own vocabulary ("On", "Off"), which is what
	// the importer stores; it is a free-text fact, not a NetBox choice.
	PowerState         string `json:"power_state,omitempty"`
	PowerConsumedWatts int    `json:"power_consumed_watts,omitempty"`
	PowerPeakWatts     int    `json:"power_peak_watts,omitempty"`
	// PSUCount is the number of installed power supplies, and
	// PSUCapacityWatts the rating of one of them.
	PSUCount         int `json:"psu_count,omitempty"`
	PSUCapacityWatts int `json:"psu_capacity_watts,omitempty"`

	// LastInventory is when this hardware inventory was taken. The zero time
	// means the source did not say.
	LastInventory time.Time `json:"last_inventory,omitzero"`
}

// IsZero reports whether nothing at all was observed, so a caller can tell an
// empty hardware report from one that happens to carry zeroes.
func (h HardwareFacts) IsZero() bool {
	return h == HardwareFacts{}
}

// NIC is a discovered network interface, on a device or a VM.
type NIC struct {
	Name string `json:"name"`
	MAC  string `json:"mac,omitempty"`
	// SpeedKbps is NetBox's unit for interface speed, so adapters convert into
	// it rather than each consumer converting out of something else.
	SpeedKbps int      `json:"speed_kbps,omitempty"`
	IPs       []string `json:"ips,omitempty"`
	Enabled   bool     `json:"enabled"`
}
