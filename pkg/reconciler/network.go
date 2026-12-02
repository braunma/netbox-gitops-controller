// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// NetworkReconciler handles network resources (VLANs, VRFs, Prefixes)
type NetworkReconciler struct {
	client *client.NetBoxClient
	logger *utils.Logger
}

// NewNetworkReconciler creates a new network reconciler
func NewNetworkReconciler(c *client.NetBoxClient) *NetworkReconciler {
	return &NetworkReconciler{
		client: c,
		logger: c.Logger(),
	}
}

// ReconcileVRFs reconciles VRF definitions
func (nr *NetworkReconciler) ReconcileVRFs(vrfs []*models.VRF) error {
	nr.logger.Info("Reconciling %d VRFs...", len(vrfs))

	for _, vrf := range vrfs {
		payload := map[string]interface{}{
			"name":           vrf.Name,
			"enforce_unique": vrf.EnforceUnique,
		}

		if vrf.RD != "" {
			payload["rd"] = vrf.RD
		}
		if vrf.Description != "" {
			payload["description"] = vrf.Description
		}
		setTenant(nr.client, payload, vrf.Tenant, "VRF", vrf.Name)
		for field, names := range map[string][]string{"import_targets": vrf.ImportTargets, "export_targets": vrf.ExportTargets} {
			// A list the YAML does not write is left as NetBox has it, like
			// every key the YAML says nothing about. An explicit empty list
			// (`import_targets: []`) is a statement, and removes them.
			if names == nil {
				continue
			}
			if ids, ok := nr.routeTargetIDs(vrf.Name, names); ok {
				payload[field] = ids
			}
		}

		if _, err := ensure(nr.client, "ipam", "vrfs", ensureSpec{
			subject:     vrf,
			kind:        "VRF",
			name:        vrf.Name,
			lookup:      map[string]interface{}{"name": vrf.Name},
			renameField: "name",
			renameFrom:  nonEmpty(vrf.RenameFrom),
			payload:     payload,
			tags:        vrf.Tags,
			// Register so a VRF created in this same run resolves for the
			// prefixes and interfaces that reference it later. Without this,
			// the global cache — loaded once, before any phase — still has no
			// entry, so on a fresh NetBox a VRF-scoped prefix was created in
			// the global table and the next run created a second, correctly
			// scoped copy beside it.
			register: func(id int) {
				nr.client.Cache().Register("vrfs", id, vrf.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileVLANGroups reconciles VLAN group definitions
func (nr *NetworkReconciler) ReconcileVLANGroups(groups []*models.VLANGroup) error {
	nr.logger.Info("Reconciling %d VLAN groups...", len(groups))

	for _, group := range groups {
		payload := map[string]interface{}{
			"name": group.Name,
			"slug": group.Slug,
		}

		if group.SiteSlug != "" {
			siteID, ok := nr.client.Cache().GetGlobalID("sites", group.SiteSlug)
			if ok {
				setSiteScope(payload, siteID)
			}
		}

		if group.Description != "" {
			payload["description"] = group.Description
		}
		// NetBox 4.2 replaced the scalar min_vid/max_vid fields with vid_ranges,
		// a list of [min, max] pairs. Sending the old fields is silently dropped
		// and re-PATCHed every run; emit a single range covering the configured
		// bounds instead.
		if group.MinVID > 0 && group.MaxVID > 0 {
			payload["vid_ranges"] = []interface{}{
				[]interface{}{group.MinVID, group.MaxVID},
			}
		}

		if _, err := ensure(nr.client, "ipam", "vlan-groups", ensureSpec{
			subject:     group,
			kind:        "VLAN group",
			name:        group.Name,
			lookup:      map[string]interface{}{"slug": group.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(group.RenameFrom),
			payload:     payload,
			tags:        group.Tags,
			// Seed the cache so VLANs reconciled later in this phase can
			// resolve their group. Site caches (which hold vlan_groups) are
			// not loaded until the device phase, so without this the group
			// lookup in ReconcileVLANs misses and the association is silently
			// dropped. Mirror loadResource's key scheme: site-scoped groups go
			// under the composite site key, global groups under the plain key.
			// Skip dry-run creates (id 0).
			register: func(id int) {
				if id <= 0 {
					return
				}
				if siteID, ok := nr.client.Cache().GetGlobalID("sites", group.SiteSlug); group.SiteSlug != "" && ok {
					nr.client.Cache().RegisterSite("vlan_groups", siteID, id, group.Slug, group.Name)
				} else {
					nr.client.Cache().Register("vlan_groups", id, group.Slug, group.Name)
				}
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileVLANs reconciles VLAN definitions
func (nr *NetworkReconciler) ReconcileVLANs(vlans []*models.VLAN) error {
	nr.logger.Info("Reconciling %d VLANs...", len(vlans))

	for _, vlan := range vlans {
		siteID, ok := resolveRef(nr.client, reference{
			app: "dcim", endpoint: "sites", cacheKind: "sites",
			value: vlan.SiteSlug,
			kind:  "Site", forKind: "VLAN", forName: vlan.Name,
			consumerApp: "ipam", consumerEndpoint: "vlans",
		})
		if !ok {
			continue
		}

		payload := map[string]interface{}{
			"name":   vlan.Name,
			"vid":    vlan.VID,
			"site":   siteID,
			"status": defaultStatus(vlan.Status),
		}

		lookup := map[string]interface{}{
			"site_id": siteID,
			"vid":     vlan.VID,
		}
		if vlan.GroupSlug != "" {
			// VLAN groups can be site-specific OR global
			// Try site-scoped lookup first (most common), then global fallback
			groupID, ok := nr.client.Cache().GetSiteID("vlan_groups", siteID, vlan.GroupSlug)
			if !ok {
				// Fallback: try global VLAN group (no site)
				groupID, ok = nr.client.Cache().GetGlobalID("vlan_groups", vlan.GroupSlug)
			}
			if ok {
				payload["group"] = groupID
				lookup = nr.vlanLookupInGroup(groupID, vlan.VID, lookup)
			} else {
				nr.logger.Warning("VLAN group %s not found for VLAN %s", vlan.GroupSlug, vlan.Name)
			}
		}

		if vlan.Role != "" {
			id, ok := nr.ipamRoleID(vlan.Role, "VLAN", vlan.Name, "vlans")
			if !ok {
				continue
			}
			payload["role"] = id
		}
		if vlan.Description != "" {
			payload["description"] = vlan.Description
		}
		setTenant(nr.client, payload, vlan.Tenant, "VLAN", vlan.Name)

		if _, err := ensure(nr.client, "ipam", "vlans", ensureSpec{
			subject: vlan,
			kind:    "VLAN",
			name:    vlan.Name,
			lookup:  lookup,
			// A VLAN is identified by its VID, so rename_from carries the
			// previous VID; correcting the *name* alone needs no declaration.
			renameField: "vid",
			renameFrom:  nonEmpty(vlan.RenameFrom),
			payload:     payload,
			tags:        vlan.Tags,
			// Seed the cache so prefixes reconciled later in this phase can
			// resolve their VLAN. VLANs are site-scoped and not loaded into
			// the cache until the device phase, so without this the site-aware
			// VLAN lookup in ReconcilePrefixes misses and the association is
			// silently dropped. Index by name under the composite site key,
			// matching loadResource. Skip dry-run creates (id 0).
			register: func(id int) {
				if id > 0 {
					nr.client.Cache().RegisterSite("vlans", siteID, id, vlan.Name)
				}
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// vlanLookupInGroup returns the lookup for a VLAN declared in a group. NetBox
// keeps a VID unique within its group, so a VLAN already in the group is the
// declared one even when its site differs — for example after the site was
// merged into another. Looking it up by site alone would miss it, and the
// create would then fail on the group's uniqueness. A VLAN not yet in the
// group keeps the site lookup, so a VLAN that only gains its group is updated,
// not created twice.
func (nr *NetworkReconciler) vlanLookupInGroup(groupID, vid int, siteLookup map[string]interface{}) map[string]interface{} {
	byGroup := map[string]interface{}{"group_id": groupID, "vid": vid}
	found, err := nr.client.Filter("ipam", "vlans", byGroup)
	if err != nil || len(found) == 0 {
		return siteLookup
	}
	return byGroup
}

// ReconcilePrefixes reconciles prefix definitions
func (nr *NetworkReconciler) ReconcilePrefixes(prefixes []*models.Prefix) error {
	nr.logger.Info("Reconciling %d prefixes...", len(prefixes))

	for _, prefix := range prefixes {
		payload := map[string]interface{}{
			"prefix":  prefix.Prefix,
			"status":  defaultStatus(prefix.Status),
			"is_pool": prefix.IsPool,
		}

		if prefix.SiteSlug != "" {
			siteID, ok := nr.client.Cache().GetGlobalID("sites", prefix.SiteSlug)
			if ok {
				setSiteScope(payload, siteID)
			}
		}

		if prefix.VRFName != "" {
			// A VRF registered during a --dry-run has id 0 (nothing was
			// written), and NetBox rejects 0 both as a value and as a filter.
			if vrfID, ok := nr.client.Cache().GetGlobalID("vrfs", prefix.VRFName); ok && vrfID != 0 {
				payload["vrf"] = vrfID
			}
		}

		if prefix.VLANName != "" {
			// CRITICAL: VLAN lookup must be site-aware to avoid cache collisions
			// If prefix has a site, use site-scoped VLAN lookup
			if prefix.SiteSlug != "" {
				siteID, ok := nr.client.Cache().GetGlobalID("sites", prefix.SiteSlug)
				if ok {
					vlanID, ok := nr.client.Cache().GetSiteID("vlans", siteID, prefix.VLANName)
					if ok {
						payload["vlan"] = vlanID
					} else {
						nr.logger.Warning("VLAN %s not found at site %s for prefix %s", prefix.VLANName, prefix.SiteSlug, prefix.Prefix)
					}
				}
			} else {
				// Fallback: prefix has no site, try legacy lookup (rare case)
				nr.logger.Warning("Prefix %s has VLAN but no site - using legacy lookup", prefix.Prefix)
				vlanID, ok := nr.client.Cache().GetGlobalID("vlans", prefix.VLANName)
				if ok {
					payload["vlan"] = vlanID
				}
			}
		}

		if prefix.Role != "" {
			id, ok := nr.ipamRoleID(prefix.Role, "prefix", prefix.Prefix, "prefixes")
			if !ok {
				continue
			}
			payload["role"] = id
		}
		if prefix.Description != "" {
			payload["description"] = prefix.Description
		}
		setTenant(nr.client, payload, prefix.Tenant, "prefix", prefix.Prefix)

		lookup := map[string]interface{}{"prefix": prefix.Prefix}
		if prefix.VRFName != "" {
			if vrfID, ok := nr.client.Cache().GetGlobalID("vrfs", prefix.VRFName); ok && vrfID != 0 {
				lookup["vrf_id"] = vrfID
			}
		}

		// A prefix is identified by the prefix itself, so rename_from carries
		// the previous CIDR — the case where the network was typed wrong.
		if _, err := ensure(nr.client, "ipam", "prefixes", ensureSpec{
			subject:     prefix,
			kind:        "prefix",
			name:        prefix.Prefix,
			lookup:      lookup,
			renameField: "prefix",
			renameFrom:  nonEmpty(prefix.RenameFrom),
			payload:     payload,
			tags:        prefix.Tags,
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileIPAddresses reconciles the addresses that sit on no interface
// (definitions/ip_addresses): VIPs, gateways, reservations. An address is
// found by its address within its VRF. Its assignment is never touched, so
// an address NetBox has on an interface keeps it; the lint rejects declaring
// one address both here and on an interface.
//
// Finding each address costs a request of its own, which for a thousand
// addresses is most of a run that changes nothing. So a routing table with
// addressPreloadMinimum or more declared addresses is listed once up front and
// the lookups are answered from that list (see client.PreloadAddresses).
func (nr *NetworkReconciler) ReconcileIPAddresses(addresses []*models.IPAddress) error {
	nr.logger.Info("Reconciling %d IP addresses...", len(addresses))

	declared := make(map[string]int)
	for _, a := range addresses {
		declared[a.VRF]++
	}
	preloaded := make(map[string]bool)

	for _, a := range addresses {
		payload := map[string]interface{}{
			"address": a.Address,
			"status":  defaultStatus(a.Status),
		}
		lookup := map[string]interface{}{"address": a.Address}
		if !nr.scopeToVRF(a.VRF, payload, lookup, "IP address", a.Address, "ip-addresses") {
			continue
		}
		if !preloaded[a.VRF] && declared[a.VRF] >= addressPreloadMinimum {
			preloaded[a.VRF] = true
			defer nr.client.PreloadAddresses(lookup["vrf_id"])()
		}
		if a.Role != "" {
			payload["role"] = a.Role
		}
		if a.DNSName != "" {
			payload["dns_name"] = a.DNSName
		}
		if a.Description != "" {
			payload["description"] = a.Description
		}
		setTenant(nr.client, payload, a.Tenant, "IP address", a.Address)

		if _, err := ensure(nr.client, "ipam", "ip-addresses", ensureSpec{
			subject: a,
			kind:    "IP address",
			name:    a.Address,
			lookup:  lookup,
			payload: payload,
			tags:    a.Tags,
		}); err != nil {
			return err
		}
	}
	return nil
}

// addressPreloadMinimum is how many addresses a routing table must declare
// before its addresses are listed in one go. Listing costs one request per
// page of the whole table, however few of its addresses are declared, so below
// this the single lookups are cheaper — the case of a change-based sync that
// has a handful of addresses in scope.
const addressPreloadMinimum = 10

// scopeToVRF ties an address or range to the routing table it is declared
// in, in both the payload and the lookup, and reports false when the object
// must be skipped.
//
// NetBox scopes these objects per VRF, and a filter without vrf_id matches
// every table. So an object declared without a VRF is looked up with
// vrf_id=null, the global table: left unscoped, the lookup would find the same
// address in some VRF and update that one instead of creating the global one.
//
// A VRF that is only planned in this --dry-run has ID 0. NetBox rejects 0 as
// a value, so it stays out of the payload; in the lookup it tells Apply that
// nothing can exist there yet, and the object is planned as new. A VRF that
// does not resolve at all skips the object with a warning and keeps its
// endpoint out of pruning, rather than filing it in the global table.
func (nr *NetworkReconciler) scopeToVRF(vrf string, payload, lookup map[string]interface{}, forKind, forName, endpoint string) bool {
	if vrf == "" {
		lookup["vrf_id"] = "null"
		return true
	}
	vrfID, ok := nr.client.Cache().GetGlobalID("vrfs", vrf)
	if !ok {
		nr.logger.Warning("VRF %s not found for %s %s, skipping", vrf, forKind, forName)
		nr.client.MarkReconcileIncomplete("ipam", endpoint)
		return false
	}
	if vrfID != 0 {
		payload["vrf"] = vrfID
	}
	lookup["vrf_id"] = vrfID
	return true
}

// ReconcileRIRs reconciles regional Internet registries. They come first in
// the network phase: aggregates and ASNs are allocated from one.
func (nr *NetworkReconciler) ReconcileRIRs(rirs []*models.RIR) error {
	nr.logger.Info("Reconciling %d RIRs...", len(rirs))
	for _, rir := range rirs {
		payload := map[string]interface{}{"name": rir.Name, "slug": rir.Slug, "is_private": rir.IsPrivate}
		if rir.Description != "" {
			payload["description"] = rir.Description
		}
		if _, err := ensure(nr.client, "ipam", "rirs", ensureSpec{
			subject: rir,
			kind:    "RIR", name: rir.Slug,
			lookup:      map[string]interface{}{"slug": rir.Slug},
			renameField: "slug", renameFrom: nonEmpty(rir.RenameFrom),
			payload: payload, tags: rir.Tags,
			register: func(id int) { nr.client.Cache().Register("rirs", id, rir.Slug, rir.Name) },
		}); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileRouteTargets reconciles route targets, before the VRFs that
// import and export them.
func (nr *NetworkReconciler) ReconcileRouteTargets(targets []*models.RouteTarget) error {
	nr.logger.Info("Reconciling %d route targets...", len(targets))
	for _, rt := range targets {
		payload := map[string]interface{}{"name": rt.Name}
		if rt.Description != "" {
			payload["description"] = rt.Description
		}
		setTenant(nr.client, payload, rt.Tenant, "route target", rt.Name)
		if _, err := ensure(nr.client, "ipam", "route-targets", ensureSpec{
			subject: rt,
			kind:    "route target", name: rt.Name,
			lookup:  map[string]interface{}{"name": rt.Name},
			payload: payload, tags: rt.Tags,
			register: func(id int) { nr.client.Cache().Register("route_targets", id, rt.Name) },
		}); err != nil {
			return err
		}
	}
	return nil
}

// routeTargetIDs resolves a VRF's import or export targets. It returns false
// when one does not resolve, or is only planned in this --dry-run; the field
// is then left out of the payload rather than written short of a target.
func (nr *NetworkReconciler) routeTargetIDs(vrf string, names []string) ([]int, bool) {
	ids := make([]int, 0, len(names))
	for _, name := range names {
		id, ok := resolveRef(nr.client, reference{
			app: "ipam", endpoint: "route-targets", cacheKind: "route_targets", value: name,
			kind: "Route target", forKind: "VRF", forName: vrf,
			consumerApp: "ipam", consumerEndpoint: "vrfs",
		})
		if !ok || id == 0 {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, true
}

// ipamRoleID resolves an IPAM role (ipam/roles) by slug, or by name, for a
// VLAN, prefix or IP range. NetBox takes it as an ID; the slug sent as it was
// is a 400 that stopped the whole sync. On a miss the object is skipped with
// a warning and its endpoint kept out of pruning.
//
// The client's reference bookkeeping reads a payload's "role" as a device
// role; at worst that keeps one orphaned device role of the same ID from
// being pruned in this run.
func (nr *NetworkReconciler) ipamRoleID(role, forKind, forName, consumer string) (int, bool) {
	return resolveRef(nr.client, reference{
		app: "ipam", endpoint: "roles", cacheKind: "ipam_roles", value: role,
		kind: "IPAM role", forKind: forKind, forName: forName,
		consumerApp: "ipam", consumerEndpoint: consumer,
	})
}

// rirID resolves the RIR an aggregate or ASN is allocated from.
func (nr *NetworkReconciler) rirID(rir, forKind, forName, consumer string) (int, bool) {
	return resolveRef(nr.client, reference{
		app: "ipam", endpoint: "rirs", cacheKind: "rirs", value: rir,
		kind: "RIR", forKind: forKind, forName: forName,
		consumerApp: "ipam", consumerEndpoint: consumer,
	})
}

// ReconcileAggregates reconciles aggregates, identified by their prefix.
func (nr *NetworkReconciler) ReconcileAggregates(aggregates []*models.Aggregate) error {
	nr.logger.Info("Reconciling %d aggregates...", len(aggregates))
	for _, a := range aggregates {
		rirID, ok := nr.rirID(a.RIR, "aggregate", a.Prefix, "aggregates")
		if !ok {
			continue
		}
		payload := map[string]interface{}{"prefix": a.Prefix}
		if rirID != 0 {
			payload["rir"] = rirID
		}
		if a.DateAdded != "" {
			payload["date_added"] = a.DateAdded
		}
		if a.Description != "" {
			payload["description"] = a.Description
		}
		setTenant(nr.client, payload, a.Tenant, "aggregate", a.Prefix)
		if _, err := ensure(nr.client, "ipam", "aggregates", ensureSpec{
			subject: a,
			kind:    "aggregate", name: a.Prefix,
			lookup:  map[string]interface{}{"prefix": a.Prefix},
			payload: payload, tags: a.Tags,
		}); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileASNs reconciles autonomous system numbers, identified by the
// number.
func (nr *NetworkReconciler) ReconcileASNs(asns []*models.ASN) error {
	nr.logger.Info("Reconciling %d ASNs...", len(asns))
	// Where an ASN's sites are written depends on the NetBox release: newer
	// ones take `sites` on the ASN, older ones (4.2) only `asns` on the
	// site, and drop a `sites` sent to the ASN without a word — the sync
	// then planned the same update for ever. The endpoint says which fields
	// it takes; where it does not list `sites`, they are set from the
	// site's side after the ASN.
	sitesOnASN := true
	if schema, err := nr.client.Schema("ipam", "asns"); err == nil && schema.Lacks("sites") {
		sitesOnASN = false
	}
	for _, a := range asns {
		name := strconv.FormatInt(a.ASN, 10)
		rirID, ok := nr.rirID(a.RIR, "ASN", name, "asns")
		if !ok {
			continue
		}
		payload := map[string]interface{}{"asn": int(a.ASN)}
		if rirID != 0 {
			payload["rir"] = rirID
		}
		if a.Description != "" {
			payload["description"] = a.Description
		}
		setTenant(nr.client, payload, a.Tenant, "ASN", name)
		// As for a VRF's targets: no `sites` key leaves them alone, an
		// explicit `sites: []` removes them.
		var declaredSites []int
		if a.Sites != nil {
			sites := make([]int, 0, len(a.Sites))
			complete := true
			for _, slug := range a.Sites {
				id, ok := nr.client.Cache().GetGlobalID("sites", slug)
				if !ok || id == 0 {
					nr.logger.Warning("Site %s not found for ASN %s; its sites are left as they are", slug, name)
					complete = false
					break
				}
				sites = append(sites, id)
			}
			if complete && sitesOnASN {
				payload["sites"] = sites
			}
			if !complete {
				sites = nil
			}
			declaredSites = sites
		}
		id, err := ensure(nr.client, "ipam", "asns", ensureSpec{
			subject: a,
			kind:    "ASN", name: name,
			lookup:  map[string]interface{}{"asn": int(a.ASN)},
			payload: payload, tags: a.Tags,
		})
		if err != nil {
			return err
		}
		if declaredSites != nil && !sitesOnASN && id != 0 {
			previous := nr.client.Recorder().SetSubject(a)
			err := nr.assignASNSites(id, name, declaredSites)
			nr.client.Recorder().SetSubject(previous)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// assignASNSites makes the sites of an ASN the declared ones, from whichever
// side this NetBox keeps the assignment on.
func (nr *NetworkReconciler) assignASNSites(asnID int, name string, want []int) error {
	asn, err := nr.client.Get("ipam", "asns", asnID)
	if err != nil {
		return fmt.Errorf("failed to read ASN %s: %w", name, err)
	}
	wanted := map[int]bool{}
	for _, id := range want {
		wanted[id] = true
	}
	if list, onASN := asn["sites"]; onASN {
		have := idSet(list)
		if sameIDSet(have, wanted) {
			return nil
		}
		return nr.client.Update("ipam", "asns", asnID, map[string]interface{}{"sites": want})
	}
	// On the site's side: add the ASN to the declared sites that lack it,
	// and take it off the sites that hold it and are not declared.
	holding, err := nr.client.Filter("dcim", "sites", map[string]interface{}{"asn_id": asnID})
	if err != nil {
		return fmt.Errorf("failed to read the sites of ASN %s: %w", name, err)
	}
	held := map[int]bool{}
	for _, site := range holding {
		siteID := utils.GetIDFromObject(site)
		held[siteID] = true
		if wanted[siteID] {
			continue
		}
		rest := idSet(site["asns"])
		delete(rest, asnID)
		if err := nr.client.Update("dcim", "sites", siteID, map[string]interface{}{"asns": sortedIDs(rest)}); err != nil {
			return fmt.Errorf("failed to take ASN %s off a site: %w", name, err)
		}
	}
	for _, siteID := range want {
		if held[siteID] {
			continue
		}
		site, err := nr.client.Get("dcim", "sites", siteID)
		if err != nil {
			return fmt.Errorf("failed to read a site of ASN %s: %w", name, err)
		}
		asns := idSet(site["asns"])
		asns[asnID] = true
		if err := nr.client.Update("dcim", "sites", siteID, map[string]interface{}{"asns": sortedIDs(asns)}); err != nil {
			return fmt.Errorf("failed to assign ASN %s to a site: %w", name, err)
		}
	}
	return nil
}

// idSet reads the IDs out of a list of nested objects or bare IDs.
func idSet(list interface{}) map[int]bool {
	out := map[int]bool{}
	items, _ := list.([]interface{})
	for _, item := range items {
		if id := utils.GetIDFromObject(item); id != 0 {
			out[id] = true
		}
	}
	return out
}

func sameIDSet(a, b map[int]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for id := range a {
		if !b[id] {
			return false
		}
	}
	return true
}

func sortedIDs(set map[int]bool) []int {
	out := make([]int, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

// ReconcileIPRanges reconciles IP ranges, identified by their two ends
// within their VRF.
func (nr *NetworkReconciler) ReconcileIPRanges(ranges []*models.IPRange) error {
	nr.logger.Info("Reconciling %d IP ranges...", len(ranges))
	declared := map[string]bool{}
	for _, r := range ranges {
		declared[r.VRF+"|"+r.StartAddress+"-"+r.EndAddress] = true
	}
	for _, r := range ranges {
		name := r.StartAddress + "-" + r.EndAddress
		payload := map[string]interface{}{
			"start_address": r.StartAddress,
			"end_address":   r.EndAddress,
			"status":        defaultStatus(r.Status),
			"mark_utilized": r.MarkUtilized,
		}
		lookup := map[string]interface{}{"start_address": r.StartAddress, "end_address": r.EndAddress}
		if !nr.scopeToVRF(r.VRF, payload, lookup, "IP range", name, "ip-ranges") {
			continue
		}
		if r.Role != "" {
			id, ok := nr.ipamRoleID(r.Role, "IP range", name, "ip-ranges")
			if !ok {
				continue
			}
			payload["role"] = id
		}
		if r.Description != "" {
			payload["description"] = r.Description
		}
		setTenant(nr.client, payload, r.Tenant, "IP range", name)
		lookup = nr.rangeLookupByOverlap(r, lookup, declared)
		if _, err := ensure(nr.client, "ipam", "ip-ranges", ensureSpec{
			subject: r,
			kind:    "IP range", name: name, lookup: lookup, payload: payload, tags: r.Tags,
		}); err != nil {
			return err
		}
	}
	return nil
}

// rangeLookupByOverlap finds the range a declared range replaces when its
// start or end address changed. NetBox refuses a range that overlaps another
// one in the same VRF, so creating the new range first and pruning the old
// one later fails the whole sync. When no range has the declared addresses
// but exactly one managed range of the same VRF overlaps them, and no other
// declaration keeps that range, it is moved to the declared addresses in
// place. Otherwise the lookup by addresses stands.
func (nr *NetworkReconciler) rangeLookupByOverlap(r *models.IPRange, lookup map[string]interface{}, declared map[string]bool) map[string]interface{} {
	start, errS := netip.ParsePrefix(r.StartAddress)
	end, errE := netip.ParsePrefix(r.EndAddress)
	if errS != nil || errE != nil {
		return lookup
	}
	found, err := nr.client.Filter("ipam", "ip-ranges", map[string]interface{}{"vrf_id": lookup["vrf_id"]})
	if err != nil {
		return lookup
	}
	var candidates []client.Object
	for _, existing := range found {
		s, _ := existing["start_address"].(string)
		e, _ := existing["end_address"].(string)
		if s == r.StartAddress && e == r.EndAddress {
			return lookup
		}
		es, err1 := netip.ParsePrefix(s)
		ee, err2 := netip.ParsePrefix(e)
		if err1 != nil || err2 != nil || declared[r.VRF+"|"+s+"-"+e] || !nr.client.HasManagedTag(existing) {
			continue
		}
		if es.Addr().Compare(end.Addr()) <= 0 && start.Addr().Compare(ee.Addr()) <= 0 {
			candidates = append(candidates, existing)
		}
	}
	if len(candidates) != 1 {
		return lookup
	}
	id := utils.GetIDFromObject(candidates[0])
	nr.logger.Info("  ⟳ Moving IP range %v-%v to %s-%s (ID: %d)",
		candidates[0]["start_address"], candidates[0]["end_address"], r.StartAddress, r.EndAddress, id)
	return map[string]interface{}{"id": id}
}
