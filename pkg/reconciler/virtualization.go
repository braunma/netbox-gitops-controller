// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// VirtualizationReconciler handles virtualization resources: cluster types,
// cluster groups, clusters, virtual machines and VM interfaces.
type VirtualizationReconciler struct {
	client *client.NetBoxClient
	logger *utils.Logger
	// reportUndeclared says whether the run covers every declared VM, so
	// that a managed VM none of them matched is truly undeclared.
	reportUndeclared bool
	// addresses is the match of the addresses on the VMs' interfaces,
	// addressOf the match of each declared address (see matchIPAddresses).
	addresses *ipPhase
	addressOf map[*models.IPConfig]*ipMatch
}

// ReportUndeclared turns on the line that lists the managed VMs the YAML
// does not declare. Only a sync that reconciles every declared VM may turn
// it on: a change-based sync, or one limited with --site, --vm or --only,
// leaves most declared VMs out and would list them all.
func (vr *VirtualizationReconciler) ReportUndeclared(on bool) {
	vr.reportUndeclared = on
}

// NewVirtualizationReconciler creates a new virtualization reconciler
func NewVirtualizationReconciler(c *client.NetBoxClient) *VirtualizationReconciler {
	return &VirtualizationReconciler{
		client: c,
		logger: c.Logger(),
	}
}

// ReconcileClusterTypes reconciles cluster type definitions
func (vr *VirtualizationReconciler) ReconcileClusterTypes(types []*models.ClusterType) error {
	vr.logger.Info("Reconciling %d cluster types...", len(types))

	declared := declaredKeys{}
	for _, ct := range types {
		declared.add(ct.Name, ct.Slug, renamedSlug(ct.RenameFrom))
	}
	for _, ct := range types {
		payload := map[string]interface{}{
			"name": ct.Name,
			"slug": ct.Slug,
		}
		if ct.Description != "" {
			payload["description"] = ct.Description
		}

		if _, err := ensure(vr.client, "virtualization", "cluster-types", ensureSpec{
			subject:     ct,
			kind:        "cluster type",
			name:        ct.Name,
			lookup:      map[string]interface{}{"slug": ct.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(ct.RenameFrom),
			secondary:   byName(ct.Name, ct.Slug, declared),
			payload:     payload,
			tags:        ct.Tags,
			// Register so a cluster can resolve a type created in this same
			// run, including in --dry-run where nothing is written to NetBox.
			register: func(id int) {
				vr.client.Cache().Register("cluster_types", id, ct.Slug, ct.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileClusterGroups reconciles cluster group definitions
func (vr *VirtualizationReconciler) ReconcileClusterGroups(groups []*models.ClusterGroup) error {
	vr.logger.Info("Reconciling %d cluster groups...", len(groups))

	declared := declaredKeys{}
	for _, cg := range groups {
		declared.add(cg.Name, cg.Slug, renamedSlug(cg.RenameFrom))
	}
	for _, cg := range groups {
		payload := map[string]interface{}{
			"name": cg.Name,
			"slug": cg.Slug,
		}
		if cg.Description != "" {
			payload["description"] = cg.Description
		}

		if _, err := ensure(vr.client, "virtualization", "cluster-groups", ensureSpec{
			subject:     cg,
			kind:        "cluster group",
			name:        cg.Name,
			lookup:      map[string]interface{}{"slug": cg.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(cg.RenameFrom),
			secondary:   byName(cg.Name, cg.Slug, declared),
			payload:     payload,
			tags:        cg.Tags,
			register: func(id int) {
				vr.client.Cache().Register("cluster_groups", id, cg.Slug, cg.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileClusters reconciles cluster definitions. The required type goes
// through the shared resolveRef; the optional group/site/tenant references
// are resolved with live lookups, since the group is typically created
// earlier in this same run and the site/tenant in the foundation phase.
func (vr *VirtualizationReconciler) ReconcileClusters(clusters []*models.Cluster) error {
	vr.logger.Info("Reconciling %d clusters...", len(clusters))

	for _, cl := range clusters {
		typeID, ok := resolveRef(vr.client, reference{
			app: "virtualization", endpoint: "cluster-types", cacheKind: "cluster_types",
			value: cl.TypeSlug,
			kind:  "Cluster type", forKind: "cluster", forName: cl.Name,
			consumerApp: "virtualization", consumerEndpoint: "clusters",
		})
		if !ok {
			continue
		}

		payload := map[string]interface{}{
			"name": cl.Name,
			"type": typeID,
		}
		if cl.Status != "" {
			payload["status"] = cl.Status
		}
		if cl.Description != "" {
			payload["description"] = cl.Description
		}

		if cl.GroupSlug != "" {
			groupID, ok := vr.lookupID("virtualization", "cluster-groups", cl.GroupSlug)
			if !ok {
				groupID, ok = vr.client.Cache().GetGlobalID("cluster_groups", cl.GroupSlug)
			}
			if ok {
				payload["group"] = groupID
			} else {
				vr.logger.Warning("Cluster group %s not found for cluster %s, leaving unset", cl.GroupSlug, cl.Name)
			}
		}
		if cl.SiteSlug != "" {
			if siteID, ok := vr.lookupSiteID(cl.SiteSlug); ok {
				setSiteScope(payload, siteID)
			} else {
				vr.logger.Warning("Site %s not found for cluster %s, leaving unset", cl.SiteSlug, cl.Name)
			}
		}
		setTenant(vr.client, payload, cl.Tenant, "cluster", cl.Name)

		if _, err := ensure(vr.client, "virtualization", "clusters", ensureSpec{
			subject:     cl,
			kind:        "cluster",
			name:        cl.Name,
			lookup:      map[string]interface{}{"name": cl.Name},
			renameField: "name",
			renameFrom:  nonEmpty(cl.RenameFrom),
			payload:     payload,
			tags:        cl.Tags,
			// Register so a VM can resolve a cluster created in this same run.
			register: func(id int) {
				vr.client.Cache().Register("clusters", id, cl.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// AssignDeviceClusters assigns the devices the device phase could not give
// their cluster because it did not exist yet or was still at another site
// (DeviceReconciler.LaterClusters).
// Run it after ReconcileClusters. A cluster still missing is left off with a
// warning, and a device or cluster only planned in --dry-run is reported, not
// written.
func (vr *VirtualizationReconciler) AssignDeviceClusters(later []DeviceCluster) error {
	for _, dc := range later {
		id, ok := lookupClusterID(vr.client, dc.Cluster)
		if !ok {
			vr.logger.Warning("Cluster %s not found for device %s, leaving unset (define it in definitions/virtualization/clusters)", dc.Cluster, dc.Device)
			vr.client.MarkReconcileIncomplete("dcim", "devices")
			continue
		}
		if id == 0 || dc.DeviceID == 0 {
			vr.logger.Info("Cluster %s for device %s is only planned in this run; the apply assigns it", dc.Cluster, dc.Device)
			continue
		}
		// The device's own tags go along: the client adds the managed tag to
		// the update, and a `tags` field of that tag alone would replace them.
		payload := map[string]interface{}{"cluster": id}
		if dc.Tags != nil {
			payload["tags"] = dc.Tags
		}
		if _, err := vr.client.Apply("dcim", "devices",
			map[string]interface{}{"id": dc.DeviceID}, payload); err != nil {
			return fmt.Errorf("failed to assign device %s to cluster %s: %w", dc.Device, dc.Cluster, err)
		}
	}
	return nil
}

// markSkippedVMParts marks not complete the endpoints of the parts a skipped
// VM declares: its interfaces, their MAC addresses and its services are
// declarations skipped before they could be matched, so prune must leave
// those endpoints alone this run (D9). Its addresses need nothing: the
// address match has recorded them.
func markSkippedVMParts(c *client.NetBoxClient, vm *models.VMConfig) {
	if len(vm.Interfaces) > 0 {
		c.MarkReconcileIncomplete("virtualization", "interfaces")
	}
	for _, iface := range vm.Interfaces {
		if iface.MACAddress != "" {
			c.MarkReconcileIncomplete("dcim", "mac-addresses")
			break
		}
	}
	if len(vm.Services) > 0 {
		c.MarkReconcileIncomplete("ipam", "services")
	}
}

// ReconcileVMs reconciles virtual machine definitions, including their
// interfaces and IP addresses. A VM is attached to its cluster and/or site
// (at least one is required, per VMConfig.Validate). The optional role,
// platform and tenant are resolved with live lookups since they are created
// in earlier phases of this same run.
func (vr *VirtualizationReconciler) ReconcileVMs(vms []*models.VMConfig) error {
	vr.logger.Info("Reconciling %d virtual machines...", len(vms))

	// Where each VM goes is resolved first: the fallback of the match looks
	// a VM up in its declared cluster.
	placements := make([]vmPlacement, len(vms))
	for i, vm := range vms {
		placements[i] = vr.resolvePlacement(vm)
	}
	// Every declared VM is paired with the NetBox VM it is before the first
	// one is written, so a VM that cannot be told apart stops the run while
	// nothing has changed yet.
	matched, err := vr.matchVMs(vms, placements)
	if err != nil {
		return err
	}
	// So is every address on their interfaces.
	if err := vr.matchAddresses(vms, matched); err != nil {
		return err
	}
	defer vr.addresses.done()

	// Everything recorded while a VM is reconciled (its interfaces, their
	// addresses) is recorded for that VM.
	defer vr.client.Recorder().SetSubject(nil)
	for i, vm := range vms {
		p := placements[i]
		if p.skipped() {
			vr.logger.Warning("VM %s has no resolvable cluster or site, skipping", vm.Name)
			vr.client.MarkReconcileIncomplete("virtualization", "virtual-machines")
			markSkippedVMParts(vr.client, vm)
			continue
		}
		vr.client.Recorder().SetSubject(vm)
		payload := map[string]interface{}{"name": vm.Name}
		if vm.Status != "" {
			payload["status"] = vm.Status
		}
		if vm.VCPUs > 0 {
			payload["vcpus"] = vm.VCPUs
		}
		if vm.Memory > 0 {
			payload["memory"] = vm.Memory
		}
		if vm.Disk > 0 {
			payload["disk"] = vm.Disk
		}
		// The VMID and the clone template id are stored in NetBox as custom
		// fields (the VM model has no native slot). Both `vmid` and
		// `vm_template_id` custom fields must be declared in the foundation
		// phase; see definitions/custom_fields. Only these two are sent, so a
		// custom field this repository says nothing about keeps whatever value
		// NetBox holds for it.
		customFields := map[string]interface{}{}
		if vm.VMID > 0 {
			customFields["vmid"] = vm.VMID
		}
		if vm.VMTemplateID > 0 {
			customFields["vm_template_id"] = vm.VMTemplateID
		}
		if len(customFields) > 0 {
			payload["custom_fields"] = customFields
		}

		if p.hasCluster {
			payload["cluster"] = p.clusterID
		}
		if p.hasSite {
			payload["site"] = p.siteID
		}

		if vm.RoleSlug != "" {
			if roleID, ok := vr.lookupID("dcim", "device-roles", vm.RoleSlug); ok {
				payload["role"] = roleID
			} else {
				vr.logger.Warning("Role %s not found for VM %s, leaving unset", vm.RoleSlug, vm.Name)
			}
		}
		if vm.Platform != "" {
			if platformID, ok := vr.lookupID("dcim", "platforms", vm.Platform); ok {
				payload["platform"] = platformID
			} else {
				vr.logger.Warning("Platform %s not found for VM %s, leaving unset", vm.Platform, vm.Name)
			}
		}
		setTenant(vr.client, payload, vm.Tenant, "VM", vm.Name)

		// A VM matchVMs paired with one in NetBox is that one, in whatever
		// cluster and under whatever name; any other is created without a
		// second lookup, named in the plan by the lookup it always had. The
		// match has settled rename_from, so ensure gets none.
		vmID, err := ensure(vr.client, "virtualization", "virtual-machines", ensureSpec{
			subject: vm,
			kind:    "VM",
			name:    vm.Name,
			lookup:  p.lookup(vm.Name),
			matched: true,
			id:      matched[i],
			payload: payload,
			tags:    vm.Tags,
		})
		if err != nil {
			return err
		}

		effectiveSiteID := p.siteID
		if !p.hasSite {
			effectiveSiteID = p.clusterSiteID
		}

		if err := vr.reconcileVMInterfaces(vmID, effectiveSiteID, vm); err != nil {
			return fmt.Errorf("failed to reconcile interfaces for VM %s: %w", vm.Name, err)
		}
		if err := reconcileServices(vr.client, vmServiceParent(vmID, vm), vm.Services); err != nil {
			return fmt.Errorf("failed to reconcile services for VM %s: %w", vm.Name, err)
		}
	}

	return nil
}

// vmPlacement is where a declared VM goes: its cluster and its own site, as
// far as they resolve.
type vmPlacement struct {
	clusterID, clusterSiteID, siteID int
	hasCluster, hasSite              bool
}

// skipped reports a VM with neither a cluster nor a site that resolves; it
// is not written in this run.
func (p vmPlacement) skipped() bool {
	return !p.hasCluster && !p.hasSite
}

// lookup is the filter a VM has always been found by: name in its cluster,
// or name alone for a VM without one.
func (p vmPlacement) lookup(name string) map[string]interface{} {
	lookup := map[string]interface{}{"name": name}
	if p.hasCluster {
		lookup["cluster_id"] = p.clusterID
	}
	return lookup
}

// resolvePlacement resolves a VM's cluster and/or site. The effective site
// (used for VLAN lookups on interfaces) is the VM's own site, or its
// cluster's site.
func (vr *VirtualizationReconciler) resolvePlacement(vm *models.VMConfig) vmPlacement {
	var p vmPlacement
	if vm.Cluster != "" {
		if id, siteID, ok := vr.lookupCluster(vm.Cluster); ok {
			p.clusterID, p.clusterSiteID, p.hasCluster = id, siteID, true
		} else {
			vr.logger.Warning("Cluster %s not found for VM %s", vm.Cluster, vm.Name)
		}
	}
	if vm.SiteSlug != "" {
		if id, ok := vr.lookupSiteID(vm.SiteSlug); ok {
			p.siteID, p.hasSite = id, true
		} else {
			vr.logger.Warning("Site %s not found for VM %s", vm.SiteSlug, vm.Name)
		}
	}
	return p
}

// vmKind names VMs in what the match tells the operator.
var vmKind = matchKind{
	label: "VM", app: "virtualization", endpoint: "virtual-machines",
	placement: func(obj client.Object) string {
		if cluster := nestedRef(obj, "cluster", "name"); cluster != "" {
			return "cluster " + cluster
		}
		if site := nestedRef(obj, "site", "slug"); site != "" {
			return "site " + site
		}
		return "no cluster or site"
	},
}

// matchVMs pairs every declared VM of the run with the NetBox VM it is,
// before any VM is written (see matchObjects), and returns, per VM in
// order, its ID or 0 for one that is created.
//
// A VM is found by its name among the VMs that carry the managed tag, in
// whatever cluster: the lint keeps VM names unique in the repository, and
// the name holds nothing the YAML moves, so a VM moved to another cluster,
// or renamed with rename_from and moved in the same run, is updated rather
// than created a second time. Two managed VMs of one name stop the run. A
// VM no managed one matches is looked up as it always was, by name in its
// declared cluster (by name alone without one): one NetBox holds there
// without the tag is adopted. An untagged VM of that name in another
// cluster is not touched; it may be something unrelated.
//
// A VM skipped for an unresolved cluster and site takes part only so that
// its managed counterpart is not reported as undeclared: it gets no
// fallback lookup and no rename_from check.
func (vr *VirtualizationReconciler) matchVMs(vms []*models.VMConfig, placements []vmPlacement) ([]int, error) {
	managed, err := vr.managedVMs()
	if err != nil {
		return nil, err
	}
	index := make(map[*models.VMConfig]int, len(vms))
	for i, vm := range vms {
		index[vm] = i
	}
	name := func(vm *models.VMConfig) string { return vm.Name }
	secondary := newSecondaryMatch(vmKind)
	res, err := matchObjects(matchInput[*models.VMConfig]{
		record:    vr.client,
		kind:      vmKind,
		declared:  vms,
		managed:   managed,
		key:       name,
		objectKey: objectName,
		previous:  func(vm *models.VMConfig) string { return vm.RenameFrom },
		fallbackUnclaimed: func(vm *models.VMConfig, unclaimed []client.Object) (int, error) {
			p := placements[index[vm]]
			if id, err := renamedVM(vm, p, unclaimed, secondary); id != 0 || err != nil {
				return id, err
			}
			return vr.unmanagedVM(vm, p)
		},
	})
	if err != nil {
		return nil, err
	}
	if len(res.duplicates) > 0 {
		return nil, vmKind.duplicatesError(res.duplicates)
	}
	renamable := func(vm *models.VMConfig) string {
		if placements[index[vm]].skipped() {
			return ""
		}
		return vm.RenameFrom
	}
	if err := checkUnmanagedRenames(vr.client, vmKind, vms, res, name, renamable); err != nil {
		return nil, err
	}

	for i, vm := range vms {
		id := res.ids[i]
		if id <= 0 || placements[i].skipped() {
			continue
		}
		switch {
		case res.renamed[i]:
			vr.logger.Info("  ⟳ Renaming VM %s → %s (ID: %d)", vm.RenameFrom, vm.Name, id)
		case res.adopted[i] && secondary.taken[id] != nil:
			old, by := secondary.was(id)
			vr.logger.Info("  ⟳ VM %s (ID: %d) is called %s in NetBox (found by its %s): renamed in NetBox, reverted",
				vm.Name, id, objectName(old), by)
		case res.adopted[i]:
			vr.logger.Debug("  VM %s (ID: %d) is not tagged %s yet; it is adopted", vm.Name, id, constants.ManagedTagSlug)
		case vm.RenameFrom != "" && vm.RenameFrom != vm.Name && objectNamed(managed, vm.RenameFrom) != nil:
			vr.logger.Warning("  ⚠ VM %s declares rename_from %s, but managed VMs exist under both names;"+
				" renaming nothing. Delete the stale one in NetBox, then drop rename_from", vm.Name, vm.RenameFrom)
		}
		p := placements[i]
		if obj := objectByID(managed, id); obj != nil && p.hasCluster && p.clusterID != 0 {
			if from := utils.GetIDFromObject(obj["cluster"]); from != p.clusterID {
				vr.logger.Info("  ⟳ Moving VM %s (ID: %d) from %s to cluster %s", vm.Name, id, vmKind.placement(obj), vm.Cluster)
			}
		}
	}

	if vr.reportUndeclared {
		vmKind.reportUndeclared(vr.client)
	}
	return res.ids, nil
}

// managedVMs lists every VM that carries the managed tag. A NetBox that does
// not have the tag yet (a first --dry-run) has none.
func (vr *VirtualizationReconciler) managedVMs() ([]client.Object, error) {
	if vr.client.ManagedTagID() == 0 {
		return nil, nil
	}
	managed, err := vr.client.Filter("virtualization", "virtual-machines", map[string]interface{}{"tag": constants.ManagedTagSlug})
	if err != nil {
		return nil, fmt.Errorf("failed to list the VMs tagged %s: %w", constants.ManagedTagSlug, err)
	}
	return managed, nil
}

// renamedVM looks, for a VM whose name and rename_from matched no managed
// VM, for the managed VM no declaration claimed that is it under another
// name: renamed in the NetBox GUI, or renamed in the YAML without
// rename_from (D12 rule 2). A VM is identified so only by the vmid the YAML
// declares, within the cluster it declares: the hypervisor keeps a VMID
// unique in its cluster, not beyond. It returns the VM's ID, or 0 for none.
func renamedVM(vm *models.VMConfig, p vmPlacement, unclaimed []client.Object, s *secondaryMatch) (int, error) {
	if vm.VMID <= 0 || !p.hasCluster || p.clusterID == 0 {
		return 0, nil
	}
	var hits []client.Object
	for _, obj := range unclaimed {
		if utils.GetIDFromObject(obj["cluster"]) == p.clusterID && customFieldInt(obj, "vmid") == vm.VMID {
			hits = append(hits, obj)
		}
	}
	return s.pick(vm.Name, fmt.Sprintf("vmid %d in cluster %s", vm.VMID, vm.Cluster), hits)
}

// unmanagedVM looks a VM that no managed one matched up as it always was, by
// name in its declared cluster or by name alone without one, and returns the
// ID of the one NetBox holds there, or 0. A skipped VM is not looked up, and
// a cluster only planned in this --dry-run holds no VM.
func (vr *VirtualizationReconciler) unmanagedVM(vm *models.VMConfig, p vmPlacement) (int, error) {
	if p.skipped() || (p.hasCluster && p.clusterID == 0) {
		return 0, nil
	}
	where := "in NetBox"
	if p.hasCluster {
		where = "in cluster " + vm.Cluster
	}
	found, err := vr.client.Filter("virtualization", "virtual-machines", p.lookup(vm.Name))
	if err != nil {
		return 0, fmt.Errorf("failed to look up VM %s %s: %w", vm.Name, where, err)
	}
	return vmKind.fallbackID(vm.Name, where, found)
}

// reconcileVMInterfaces reconciles a VM's interfaces, including site-scoped
// VLAN resolution and IP assignment. It mirrors the device interface
// reconciler but cannot cable, so there is no link handling.
func (vr *VirtualizationReconciler) reconcileVMInterfaces(vmID, siteID int, vm *models.VMConfig) error {
	if len(vm.Interfaces) > 0 {
		defer preloadComponents(vr.client, "virtualization", "virtual_machine_id", vmID, "interfaces")()
	}
	for i, iface := range vm.Interfaces {
		vr.logger.Debug("    VM interface %d/%d: %s", i+1, len(vm.Interfaces), iface.Name)

		payload := map[string]interface{}{
			"virtual_machine": vmID,
			"name":            iface.Name,
			"enabled":         iface.IsEnabled(),
		}
		if iface.Description != "" {
			payload["description"] = iface.Description
		}
		if iface.MTU > 0 {
			payload["mtu"] = iface.MTU
		}
		// The MAC address is not part of the interface payload: since NetBox
		// 4.2 it is an object of its own that the interface points at (see
		// reconcileVMMAC). The interface's mac_address field is read-only.
		if iface.Mode != "" {
			payload["mode"] = iface.Mode
		}

		// VLANs are resolved with site-scoped cache keys, exactly like device
		// interfaces. A clustered VM inherits its cluster's site.
		if iface.UntaggedVLAN != "" {
			if vlanID, ok := vr.lookupSiteVLAN(siteID, iface.UntaggedVLAN); ok {
				payload["untagged_vlan"] = vlanID
			} else {
				vr.logger.Warning("      Untagged VLAN %s not found at site %d for VM %s", iface.UntaggedVLAN, siteID, vm.Name)
			}
		}
		if len(iface.TaggedVLANs) > 0 {
			var vlanIDs []int
			for _, vlanName := range iface.TaggedVLANs {
				if vlanID, ok := vr.lookupSiteVLAN(siteID, vlanName); ok {
					vlanIDs = append(vlanIDs, vlanID)
				} else {
					vr.logger.Warning("      Tagged VLAN %s not found at site %d for VM %s", vlanName, siteID, vm.Name)
				}
			}
			if len(vlanIDs) > 0 {
				payload["tagged_vlans"] = vlanIDs
			}
		}

		// A parent interface (e.g. for a sub-interface) is resolved live, as it
		// is created earlier in this same loop.
		if iface.Parent != "" {
			if parentID, ok := vr.lookupVMInterface(vmID, iface.Parent); ok {
				payload["parent"] = parentID
			} else {
				vr.logger.Warning("      Parent interface %s not found for VM %s, leaving unset", iface.Parent, vm.Name)
			}
		}

		lookup := map[string]interface{}{
			"virtual_machine_id": vmID,
			"name":               iface.Name,
		}

		lookup, err := vr.client.RenamedLookup("virtualization", "interfaces", iface.Name, lookup, "name", nonEmpty(iface.RenameFrom))
		if err != nil {
			return err
		}
		setTags(vr.client, payload, iface.Tags, "VM interface", vm.Name+" "+iface.Name)
		ifaceObj, err := vr.client.Apply("virtualization", "interfaces", lookup, payload)
		if err != nil {
			return fmt.Errorf("failed to apply VM interface %s: %w", iface.Name, err)
		}
		ifaceID := utils.GetIDFromObject(ifaceObj)

		if iface.MACAddress != "" && ifaceID > 0 {
			if err := vr.reconcileVMMAC(ifaceID, ifaceObj, vm.Name, &iface); err != nil {
				return fmt.Errorf("failed to reconcile MAC address for %s: %w", iface.Name, err)
			}
		}

		if ifaceID > 0 {
			primary := iface.PrimaryAddresses()
			for _, ip := range iface.Addresses() {
				if err := vr.reconcileVMIP(vmID, ifaceID, ip, containsAddress(primary, ip)); err != nil {
					return fmt.Errorf("failed to reconcile IP %s for %s: %w", ip.Address, iface.Name, err)
				}
			}
		}
	}

	return nil
}

// reconcileVMMAC gives a VM interface its declared MAC address. NetBox keeps
// a MAC address as an object assigned to the interface, and the interface
// names one of its MAC addresses as primary; that primary is what the
// interface shows as its mac_address. So the address is ensured as an object
// first and made primary second.
//
// A MAC address the YAML no longer declares stays assigned until a pruning
// sync removes it, like an address or an interface that is no longer
// declared. Nothing is written for an interface without mac_address.
func (vr *VirtualizationReconciler) reconcileVMMAC(ifaceID int, ifaceObj client.Object, vmName string, iface *models.VMInterfaceConfig) error {
	mac := utils.CanonicalMAC(iface.MACAddress)

	// The lookup names the interface by vminterface_id, not by
	// assigned_object_type: some NetBox releases filter assigned_object_type
	// by content type ID and answer the "virtualization.vminterface" label
	// with a 400. assigned_object_id stays in the lookup as a guard, so a
	// release that ignores vminterface_id still cannot match another
	// interface's MAC address.
	macObj, err := vr.client.Apply("dcim", "mac-addresses",
		map[string]interface{}{
			"mac_address":        mac,
			"vminterface_id":     ifaceID,
			"assigned_object_id": ifaceID,
		},
		map[string]interface{}{
			"mac_address":          mac,
			"assigned_object_type": constants.AssignedObjectVMInterface,
			"assigned_object_id":   ifaceID,
		})
	if err != nil {
		return fmt.Errorf("failed to apply MAC address %s: %w", mac, err)
	}
	macID := utils.GetIDFromObject(macObj)
	if macID == 0 {
		// Dry run: the MAC address is only planned, so there is nothing to
		// point the interface at yet. Say what the apply will do.
		vr.logger.Info("      [DRY-RUN] Would make %s the primary MAC address of %s %s", mac, vmName, iface.Name)
		return nil
	}

	// Skip the PATCH when the interface already points at this MAC address:
	// a direct Update records a change unconditionally.
	if utils.GetIDFromObject(ifaceObj["primary_mac_address"]) == macID {
		return nil
	}
	if err := vr.client.Update("virtualization", "interfaces", ifaceID, map[string]interface{}{
		"primary_mac_address": macID,
	}); err != nil {
		return fmt.Errorf("failed to set the primary MAC address: %w", err)
	}
	return nil
}

// matchAddresses pairs every address on the interfaces of the declared VMs
// with the NetBox address it is (see matchIPAddresses). matched holds the
// VMs' IDs, as matchVMs returned them.
func (vr *VirtualizationReconciler) matchAddresses(vms []*models.VMConfig, matched []int) error {
	var decls []*ipDecl
	var ips []*models.IPConfig
	for i, vm := range vms {
		for _, iface := range vm.Interfaces {
			for _, ip := range iface.Addresses() {
				ips = append(ips, ip)
				decls = append(decls, &ipDecl{
					address: ip.Address, vrf: ip.VRF, anyVRF: true,
					parent: ipParent{field: "virtual_machine", id: max(matched[i], 0)},
					where:  "on VM " + vm.Name + " " + iface.Name,
				})
			}
		}
	}
	phase, err := matchIPAddresses(vr.client, decls)
	if err != nil {
		return err
	}
	vr.addresses = phase
	vr.addressOf = make(map[*models.IPConfig]*ipMatch, len(ips))
	for i, ip := range ips {
		vr.addressOf[ip] = phase.matches[i]
	}
	return nil
}

// reconcileVMIP reconciles an IP address bound to a VM interface, and
// optionally promotes it to the VM's primary IP. Mirrors the device
// reconciler's reconcileIPAddress.
func (vr *VirtualizationReconciler) reconcileVMIP(vmID, ifaceID int, ipConfig *models.IPConfig, primary bool) error {
	m := vr.addressOf[ipConfig]
	if m == nil || m.skip {
		return nil
	}

	payload := map[string]interface{}{
		"address":              ipConfig.Address,
		"assigned_object_type": constants.AssignedObjectVMInterface,
		"assigned_object_id":   ifaceID,
	}
	if ipConfig.Status != "" {
		payload["status"] = ipConfig.Status
	}
	if ipConfig.DNSName != "" {
		payload["dns_name"] = ipConfig.DNSName
	}
	if ipConfig.Description != "" {
		payload["description"] = ipConfig.Description
	}
	if ipConfig.Role != "" {
		payload["role"] = ipConfig.Role
	}
	m.setVRF(payload)

	// A new address is named in the plan by the lookup it always had.
	lookup := map[string]interface{}{"address": ipConfig.Address}
	if m.hasVRF {
		lookup["vrf_id"] = m.vrfID
	}

	ipID, err := vr.addresses.apply(m, ipConfig.Address, nil, lookup, payload, ipConfig.Tags, &ipTarget{
		ifaceType: constants.AssignedObjectVMInterface, ifaceID: ifaceID,
		parent: ipParent{field: "virtual_machine", id: vmID},
	})
	if err != nil {
		return fmt.Errorf("failed to apply IP address: %w", err)
	}

	if primary {
		if ipID > 0 {
			if err := vr.setVMPrimaryIP(vmID, ipID); err != nil {
				return fmt.Errorf("failed to set primary IP: %w", err)
			}
		}
	}

	return nil
}

// setVMPrimaryIP sets the primary IP for a virtual machine, choosing the
// IPv4 or IPv6 field by address family. Mirrors the device setPrimaryIP.
func (vr *VirtualizationReconciler) setVMPrimaryIP(vmID, ipID int) error {
	ipObj, err := vr.client.Get("ipam", "ip-addresses", ipID)
	if err != nil {
		return fmt.Errorf("failed to get IP address: %w", err)
	}

	family := 4
	if fam, ok := ipObj["family"].(map[string]interface{}); ok {
		if val, ok := fam["value"].(float64); ok {
			family = int(val)
		}
	} else if fam, ok := ipObj["family"].(float64); ok {
		family = int(fam)
	}

	field := "primary_ip4"
	if family == 6 {
		field = "primary_ip6"
	}

	// Skip the PATCH if the VM already points at this IP. A direct Update records
	// an "update" unconditionally, so re-setting an unchanged primary IP inflates
	// the change count on every run.
	vm, err := vr.client.Get("virtualization", "virtual-machines", vmID)
	if err != nil {
		return fmt.Errorf("failed to get virtual machine: %w", err)
	}
	if utils.GetIDFromObject(vm[field]) == ipID {
		return nil
	}

	if err := vr.client.Update("virtualization", "virtual-machines", vmID, map[string]interface{}{
		field: ipID,
	}); err != nil {
		return fmt.Errorf("failed to update VM primary IP: %w", err)
	}

	vr.logger.Info("Set primary IP for VM %d", vmID)
	return nil
}

// lookupCluster resolves a cluster by name, returning its ID and the ID of
// its site (0 if the cluster has no site). A live lookup, since clusters are
// created in this same phase just before VMs.
func (vr *VirtualizationReconciler) lookupCluster(name string) (id, siteID int, ok bool) {
	clusters, err := vr.client.Filter("virtualization", "clusters", map[string]interface{}{"name": name})
	if err == nil && len(clusters) > 0 {
		cl := clusters[0]
		id = utils.GetIDFromObject(cl)
		// NetBox 4.2 reports a cluster's site via the generic scope, not a
		// `site` field; siteIDFromScope handles both representations.
		siteID = siteIDFromScope(cl)
		return id, siteID, id != 0
	}
	// Fall back to a cluster registered earlier in this same run: in --dry-run
	// the cluster was planned but never written to NetBox, so the live lookup
	// above misses. Its site id is unknown here (0), so VLAN resolution on the
	// VM's interfaces degrades to a warning — acceptable for a dry-run preview,
	// and the VM itself is still planned rather than silently skipped.
	if cid, found := vr.client.Cache().GetGlobalID("clusters", name); found {
		return cid, 0, true
	}
	return 0, 0, false
}

// lookupVMInterface resolves a VM interface by name on a given VM.
func (vr *VirtualizationReconciler) lookupVMInterface(vmID int, name string) (int, bool) {
	ifaces, err := vr.client.FindComponent("virtualization", "interfaces", map[string]interface{}{
		"virtual_machine_id": vmID,
		"name":               name,
	})
	if err != nil || len(ifaces) == 0 {
		return 0, false
	}
	id := utils.GetIDFromObject(ifaces[0])
	return id, id != 0
}

// lookupSiteVLAN resolves a VLAN name to its ID using the site-scoped cache,
// falling back to a global lookup. Returns false when no site is known.
func (vr *VirtualizationReconciler) lookupSiteVLAN(siteID int, name string) (int, bool) {
	if siteID == 0 {
		return 0, false
	}
	return vr.client.Cache().GetSiteID("vlans", siteID, name)
}

// lookupID resolves an object slug to its ID with a live API lookup, so
// objects created earlier in the same run are found (the cache is loaded
// before any reconciliation and is not updated by Apply).
func (vr *VirtualizationReconciler) lookupID(app, endpoint, slug string) (int, bool) {
	objs, err := vr.client.Filter(app, endpoint, map[string]interface{}{"slug": slug})
	if err != nil || len(objs) == 0 {
		return 0, false
	}
	id := utils.GetIDFromObject(objs[0])
	return id, id != 0
}

// lookupSiteID resolves a site by slug, falling back to its name, mirroring
// the rack/VLAN reconcilers (the site may have been created this run).
func (vr *VirtualizationReconciler) lookupSiteID(slug string) (int, bool) {
	sites, err := vr.client.Filter("dcim", "sites", map[string]interface{}{"slug": slug})
	if err != nil || len(sites) == 0 {
		sites, err = vr.client.Filter("dcim", "sites", map[string]interface{}{"name": slug})
	}
	if err != nil || len(sites) == 0 {
		return 0, false
	}
	id := utils.GetIDFromObject(sites[0])
	return id, id != 0
}
