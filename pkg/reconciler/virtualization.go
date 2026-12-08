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
	// outOfScope are the declared VMs this run leaves out (see
	// SetOutOfScope).
	outOfScope []*models.VMConfig
}

// SetOutOfScope names the declared VMs a run limited in scope (--site, --vm,
// a change-based sync) does not reconcile. The match gives none of their
// objects to a VM in scope: not the one under their name or rename_from, nor
// one their vmid finds.
func (vr *VirtualizationReconciler) SetOutOfScope(vms []*models.VMConfig) {
	vr.outOfScope = vms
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

	if err := declaredOnce(vr.client, "cluster type", len(types), func(i int) string { return types[i].Slug },
		func(i int) string { return renamedSlug(types[i].RenameFrom) }, func(i int) any { return types[i] }); err != nil {
		return err
	}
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

	if err := declaredOnce(vr.client, "cluster group", len(groups), func(i int) string { return groups[i].Slug },
		func(i int) string { return renamedSlug(groups[i].RenameFrom) }, func(i int) any { return groups[i] }); err != nil {
		return err
	}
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
	// The interfaces of the VMs the match paired are listed together, a
	// chunk of VMs per request; a VM created in this run on its own.
	var withIfaces []int
	for i, vm := range vms {
		if len(vm.Interfaces) > 0 {
			withIfaces = append(withIfaces, matched[i])
		}
	}
	loadComponents(vr.client, "virtualization", "virtual_machine_id", withIfaces, "interfaces")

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

// matchVMs pairs every declared VM with the NetBox VM it is, before any VM
// is written (see decide), and returns per VM its ID, 0 for a new one. The
// key is the name, unique in the repository, in whatever cluster. A VM
// renamed in the GUI or in the YAML without rename_from is found by its
// vmid within its declared cluster (D12). Adopted: an untagged VM of the
// name in its declared cluster (anywhere without one). A VM skipped for an
// unresolved cluster and site only keeps its object from the report.
func (vr *VirtualizationReconciler) matchVMs(vms []*models.VMConfig, placements []vmPlacement) ([]int, error) {
	// The VMs out of scope follow those in scope, by index. Only their
	// cluster is resolved (once per cluster, without a warning): their vmid
	// is looked for there.
	inScope := len(vms)
	vms = append(vms[:inScope:inScope], vr.outOfScope...)
	placements = append(placements[:inScope:inScope], make([]vmPlacement, len(vr.outOfScope))...)
	clusters := map[string]vmPlacement{}
	for i := inScope; i < len(vms); i++ {
		if cl := vms[i].Cluster; cl != "" {
			p, ok := clusters[cl]
			if !ok {
				p.clusterID, p.clusterSiteID, p.hasCluster = vr.lookupCluster(cl)
				clusters[cl] = p
			}
			placements[i] = p
		}
	}
	others := make([]int, 0, len(vr.outOfScope))
	for i := inScope; i < len(vms); i++ {
		others = append(others, i)
	}
	name := func(i int) string { return vms[i].Name }
	rename := func(i int) string { return vms[i].RenameFrom }
	// A cluster only planned in this --dry-run holds no VM.
	inCluster := func(i int) bool { return placements[i].hasCluster && placements[i].clusterID != 0 }
	res, err := matchInput[int]{
		record: vr.client, kind: vmKind, declared: seq(inScope), others: others, list: true, report: vr.reportUndeclared,
		key: name, objectKey: objectName, previous: rename, name: name, renameFrom: rename,
		skipped: func(i int) bool { return placements[i].skipped() },
		origin:  func(i int) any { return vms[i] },
		identities: []identity[int]{func(i int) (string, objectTest) {
			vm, p := vms[i], placements[i]
			if vm.VMID <= 0 || !inCluster(i) {
				return "", nil
			}
			return fmt.Sprintf("vmid %d in cluster %s", vm.VMID, vm.Cluster), func(obj client.Object) (bool, error) {
				return utils.GetIDFromObject(obj["cluster"]) == p.clusterID && customFieldInt(obj, "vmid") == vm.VMID, nil
			}
		}},
		adopt: func(i int) []adoptLookup {
			switch {
			case inCluster(i):
				return []adoptLookup{{filter: placements[i].lookup(vms[i].Name), where: "in cluster " + vms[i].Cluster}}
			case !placements[i].hasCluster:
				return []adoptLookup{{filter: placements[i].lookup(vms[i].Name), where: "in NetBox"}}
			}
			return nil
		},
		previousLookup: func(i int) map[string]interface{} {
			if prev := vms[i].RenameFrom; prev != "" && prev != vms[i].Name {
				return map[string]interface{}{"name": prev}
			}
			return nil
		},
		placed: func(i int) string {
			if !inCluster(i) {
				return ""
			}
			return "cluster " + vms[i].Cluster
		},
	}.decide()
	return res.ids, err
}

// reconcileVMInterfaces reconciles a VM's interfaces, including site-scoped
// VLAN resolution and IP assignment. It mirrors the device interface
// reconciler but cannot cable, so there is no link handling.
func (vr *VirtualizationReconciler) reconcileVMInterfaces(vmID, siteID int, vm *models.VMConfig) error {
	if len(vm.Interfaces) > 0 {
		loadComponents(vr.client, "virtualization", "virtual_machine_id", []int{vmID}, "interfaces")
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
func (vr *VirtualizationReconciler) matchAddresses(vms []*models.VMConfig, matched []int) (err error) {
	var ifaces []ifaceAddresses
	for i, vm := range vms {
		for _, iface := range vm.Interfaces {
			ifaces = append(ifaces, ifaceAddresses{ipParent{"virtual_machine", max(matched[i], 0)}, "on VM " + vm.Name + " " + iface.Name, iface.Addresses()})
		}
	}
	vr.addresses, vr.addressOf, err = matchInterfaceAddresses(vr.client, ifaces)
	return err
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
	ifaces, err := vr.client.Filter("virtualization", "interfaces", map[string]interface{}{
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
	return lookupRef(vr.client, "", app, endpoint, slug, "slug")
}

// lookupSiteID resolves a site by slug, falling back to its name, mirroring
// the rack/VLAN reconcilers (the site may have been created this run).
func (vr *VirtualizationReconciler) lookupSiteID(slug string) (int, bool) {
	return lookupRef(vr.client, "", "dcim", "sites", slug, "slug", "name")
}
