// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// DeviceReconciler handles device reconciliation
type DeviceReconciler struct {
	// bayTemplates holds the device bay templates of the device types seen
	// in this run, by device type ID.
	bayTemplates    map[int][]client.Object
	client          *client.NetBoxClient
	logger          *utils.Logger
	cableReconciler *CableReconciler
	// Track all device interfaces/ports for cable reconciliation at the end
	pendingCables []pendingCable
	// feedWishes are the devices that declare power.feeds; their power ports
	// are cabled once every device and its ports exist.
	feedWishes []feedWish
	// reconciled are the IDs of the devices this run reconciled, and
	// feedPorts the power ports it put on a feed: a port of a reconciled
	// device on any other feed cable comes off it.
	reconciled map[int]bool
	feedPorts  map[int]bool
	// pduWishes are the devices that declare power.pdus; pduPlans the ports
	// planPDUCables decided to cable, offFeeds the ports among them that
	// leave a feed first (port ID to feed ID), usedOutlets the outlets taken,
	// stayOnFeed the ports that keep their feed because their PDU is full.
	pduWishes   []pduWish
	pduPlans    []pduPlan
	offFeeds    map[int]int
	stayOnFeed  map[int]bool
	usedOutlets map[int]bool
	pduIDs      map[string]int
	// reconciledNames names the reconciled devices, and noPowerWish are
	// those among them that declare neither power.feeds nor power.pdus: a
	// power cable the sync made for one of them is no longer declared.
	reconciledNames map[int]string
	noPowerWish     map[int]bool
	// powerJobs are the devices whose power ports and outlets are reconciled
	// once every device exists; power is what was listed for them.
	powerJobs []powerJob
	// pduDrops are the outlet cables to delete before any is made; leftFeeds
	// the feeds a device without power.feeds still has a port on.
	pduDrops  []pduDrop
	leftFeeds map[int]bool
	// plannedOutlets counts, per device, the outlets a dry run would create.
	plannedOutlets map[int]int
	// toTag are the devices whose template components of each kind are
	// tagged once every device is reconciled; deviceNames names them.
	toTag       map[string][]int
	deviceNames map[int]string
	// deviceTypes, by slug, are the templates the devices were built from.
	// They say which ports are the hardware's own, so those are never pruned
	// even when the YAML stops mentioning them, and they supply a port's type
	// when a declared port of a template leaves it out.
	deviceTypes map[string]*models.DeviceType
	moduleTypes map[string]*models.ModuleType
	// newModulePorts are, per device, the interfaces of the modules this
	// run installs (see reconcileInterfaces).
	newModulePorts map[int]map[string]bool
	// laterClusters are the devices whose cluster does not exist yet when
	// they are reconciled, or is still at another site: clusters come in the
	// virtualization phase, after the devices, so a cluster new in this run,
	// or one this run moves to the device's site, is assigned there.
	laterClusters []DeviceCluster
	// clusterSites names, by cluster name, the site the YAML declares each
	// cluster at; clusterLiveSites caches the site ID NetBox holds for it.
	clusterSites     map[string]string
	clusterLiveSites map[string]int
	// matched holds, per declared device of the run, the ID of the NetBox
	// device it is, or 0 for one that is created (see matchDevices).
	matched map[*models.DeviceConfig]int
	// addresses is the match of the addresses on the devices' interfaces,
	// addressOf the match of each declared address (see matchIPAddresses).
	addresses *ipPhase
	addressOf map[*models.IPConfig]*ipMatch
	// reportUndeclared says whether the run covers every declared device,
	// so that a managed device none of them matched is truly undeclared.
	reportUndeclared bool
	// outOfScope are the declared devices this run leaves out (see
	// SetOutOfScope).
	outOfScope []*models.DeviceConfig
}

// SetOutOfScope names the declared devices a run limited in scope (--site,
// --device, a change-based sync) does not reconcile. The match gives none of
// their objects to a device in scope: not the one under their name or
// rename_from, nor one their asset tag, serial or slot finds.
func (dr *DeviceReconciler) SetOutOfScope(devices []*models.DeviceConfig) {
	dr.outOfScope = devices
}

// ReportUndeclared turns on the line that lists the managed devices the YAML
// does not declare. Only a sync that reconciles every declared device may
// turn it on: a change-based sync, or one limited with --site, --device or
// --only, leaves most declared devices out and would list them all.
func (dr *DeviceReconciler) ReportUndeclared(on bool) {
	dr.reportUndeclared = on
}

// DeviceCluster is a device whose cluster the virtualization phase assigns,
// once the clusters of the run exist. DeviceID is 0 for a device that a
// --dry-run only plans.
//
// Tags are the device's declared tag IDs. A later update sends them along,
// or the managed tag the client adds to every update would replace them.
type DeviceCluster struct {
	DeviceID int
	Device   string
	Cluster  string
	Tags     []int
}

// LaterClusters returns the devices whose cluster did not exist yet, or was
// still at another site, when they were reconciled; see
// VirtualizationReconciler.AssignDeviceClusters.
func (dr *DeviceReconciler) LaterClusters() []DeviceCluster {
	return dr.laterClusters
}

// SetClusters hands the reconciler the clusters the YAML declares, so it
// recognises a cluster this run moves to a device's site: NetBox refuses the
// device until the cluster is there, so the device is assigned after the
// clusters (see setCluster).
func (dr *DeviceReconciler) SetClusters(clusters []*models.Cluster) {
	dr.clusterSites = make(map[string]string, len(clusters))
	for _, cl := range clusters {
		dr.clusterSites[cl.Name] = cl.SiteSlug
	}
}

// SetDeviceTypes hands the reconciler the device types of the run.
func (dr *DeviceReconciler) SetDeviceTypes(types []*models.DeviceType) {
	dr.deviceTypes = make(map[string]*models.DeviceType, len(types))
	for _, dt := range types {
		dr.deviceTypes[dt.Slug] = dt
	}
}

// SetModuleTypes hands the reconciler the module types of the run, so the
// ports an installed module brings are known as the hardware's own.
func (dr *DeviceReconciler) SetModuleTypes(types []*models.ModuleType) {
	dr.moduleTypes = make(map[string]*models.ModuleType, len(types)*3)
	for _, mt := range types {
		dr.moduleTypes[utils.Slugify(mt.Manufacturer)+"/"+mt.Slug] = mt
		if mt.Slug != "" {
			dr.moduleTypes[mt.Slug] = mt
		}
		if mt.Model != "" {
			dr.moduleTypes[mt.Model] = mt
		}
	}
}

// modulePorts returns, per name, the type of each port of this kind that the
// device's declared modules bring: the module type's templates with
// {module} replaced by the bay's position, as NetBox names them.
func (dr *DeviceReconciler) modulePorts(device *models.DeviceConfig, kind string) map[string]string {
	ports := map[string]string{}
	for _, m := range device.Modules {
		for name, typ := range dr.portsOfModule(device, m, kind) {
			ports[name] = typ
		}
	}
	return ports
}

// portsOfModule is modulePorts for one of the device's modules.
func (dr *DeviceReconciler) portsOfModule(device *models.DeviceConfig, m models.ModuleConfig, kind string) map[string]string {
	ports := map[string]string{}
	mt := dr.moduleTypes[m.ModuleTypeSlug]
	if mt == nil {
		return ports
	}
	position := m.Name
	if dt := dr.deviceTypes[device.DeviceTypeSlug]; dt != nil {
		for _, bay := range dt.ModuleBays {
			if bay.Name == m.Name && bay.Position != "" {
				position = bay.Position
			}
		}
	}
	add := func(name, typ string) {
		ports[strings.ReplaceAll(name, "{module}", position)] = typ
	}
	switch kind {
	case "interfaces":
		for _, t := range mt.Interfaces {
			add(t.Name, t.Type)
		}
	case "front-ports":
		for _, t := range mt.FrontPorts {
			add(t.Name, t.Type)
		}
	case "rear-ports":
		for _, t := range mt.RearPorts {
			add(t.Name, t.Type)
		}
	}
	return ports
}

// templateType returns the type a device type's template, or the template
// of an installed module's type, gives a port of this kind and name, or "".
func (dr *DeviceReconciler) templateType(device *models.DeviceConfig, kind, name string) string {
	if t, ok := dr.modulePorts(device, kind)[name]; ok {
		return t
	}
	dt := dr.deviceTypes[device.DeviceTypeSlug]
	if dt == nil {
		return ""
	}
	switch kind {
	case "interfaces":
		for _, t := range dt.Interfaces {
			if t.Name == name {
				return t.Type
			}
		}
	case "front-ports":
		for _, t := range dt.FrontPorts {
			if t.Name == name {
				return t.Type
			}
		}
	case "rear-ports":
		for _, t := range dt.RearPorts {
			if t.Name == name {
				return t.Type
			}
		}
	}
	return ""
}

// componentEndpoints are the component kinds the device phase looks up per
// component of a device, where the YAML or the device type gives it some
// (front ports resolve their rear ports; protectTemplatePorts reads ports).
func (dr *DeviceReconciler) componentEndpoints(device *models.DeviceConfig) []string {
	var endpoints []string
	dt := dr.deviceTypes[device.DeviceTypeSlug]
	if dt == nil {
		dt = &models.DeviceType{}
	}
	add := func(endpoint string, n int) {
		if n > 0 {
			endpoints = append(endpoints, endpoint)
		}
	}
	add("interfaces", len(device.Interfaces)+len(dt.Interfaces)+len(device.Modules))
	add("rear-ports", len(device.RearPorts)+len(device.FrontPorts)+len(dt.RearPorts)+len(device.Modules))
	add("front-ports", len(device.FrontPorts)+len(dt.FrontPorts)+len(device.Modules))
	add("module-bays", len(device.Modules))
	add("modules", len(device.Modules))
	add("device-bays", len(dt.DeviceBays))
	return endpoints
}

// loadDeviceComponents lists the componentEndpoints of the devices the match
// paired, and the device bay templates of their types, a chunk per request.
func (dr *DeviceReconciler) loadDeviceComponents(devices []*models.DeviceConfig) {
	var ids []int
	var endpoints [][]string
	var types []interface{}
	for _, device := range devices {
		if id := dr.matched[device]; id > 0 {
			ids, endpoints = append(ids, id), append(endpoints, dr.componentEndpoints(device))
		}
		if typeID, ok := dr.client.Cache().GetGlobalID("device_types", device.DeviceTypeSlug); ok && dr.matched[device] > 0 {
			types = append(types, typeID)
		}
	}
	loadParents(dr.client, "dcim", "device_id", ids, endpoints)
	dr.client.Load("dcim", "device-bay-templates", "device_type_id", types...)
}

// protectTemplatePorts marks every port of the device that its device type
// template defines as seen, so prune never deletes the hardware's own ports,
// and gives it the managed tag: NetBox created it untagged with the device.
// A template port the YAML once listed carries the managed tag from that
// apply; without this, dropping it from the YAML again would delete a
// physical port from NetBox and, with it, the cable in it.
func (dr *DeviceReconciler) protectTemplatePorts(deviceID int, device *models.DeviceConfig) {
	dt := dr.deviceTypes[device.DeviceTypeSlug]
	if dt == nil {
		if len(device.Modules) == 0 {
			return
		}
		dt = &models.DeviceType{}
	}
	modules := len(device.Modules) > 0
	protect := func(endpoint string, names map[string]bool) {
		if len(names) == 0 && !modules {
			return
		}
		// The snapshot taken before the ports were reconciled serves: template
		// ports exist from the device's creation, and nothing in between
		// deletes ports. A port the YAML created is marked seen by Apply.
		ports, ok := dr.client.Listed("dcim", endpoint, "device_id", deviceID)
		var err error
		if !ok {
			ports, err = dr.client.Filter("dcim", endpoint, map[string]interface{}{"device_id": deviceID})
		}
		if err != nil {
			// Without the list we cannot tell template ports apart, and prune
			// must not guess: mark the endpoint incomplete so it is skipped.
			dr.logger.Warning("Could not list %s of %s to protect its template ports: %v", endpoint, device.Name, err)
			dr.client.MarkReconcileIncomplete("dcim", endpoint)
			return
		}
		var template []client.Object
		for _, p := range ports {
			name, _ := p["name"].(string)
			// A port of an installed module is the hardware's as much as a
			// port of the device type: NetBox made it with the module, and
			// removes it with the module.
			if !names[name] && !(modules && p["module"] != nil) {
				continue
			}
			id := utils.GetIDFromObject(p)
			// A port the YAML declares was applied, and tagged, after this
			// snapshot was taken.
			if !dr.client.IsSeen("dcim", endpoint, id) {
				template = append(template, p)
			}
			dr.client.MarkSeen("dcim", endpoint, id)
		}
		// Safe to tag: these are exactly the ports marked seen above, on
		// every run, so the tag never makes a prune take them.
		dr.tagComponents(device.Name, endpoint, template)
	}
	ifaces := make(map[string]bool, len(dt.Interfaces))
	for _, t := range dt.Interfaces {
		ifaces[t.Name] = true
	}
	fronts := make(map[string]bool, len(dt.FrontPorts))
	for _, t := range dt.FrontPorts {
		fronts[t.Name] = true
	}
	rears := make(map[string]bool, len(dt.RearPorts))
	for _, t := range dt.RearPorts {
		rears[t.Name] = true
	}
	protect("interfaces", ifaces)
	protect("front-ports", fronts)
	protect("rear-ports", rears)
}

// protectSkippedDevice keeps prune off a device this run skips, and off its
// interfaces, ports, modules and cables: none of them was reconciled, and
// the ones that carry the managed tag would otherwise be deleted although the
// device is still declared. Only this device's objects are kept, so a plan
// still shows every other deletion the apply will make. A device not in
// NetBox yet has nothing to keep. Where a list fails, that endpoint is left
// out of prune altogether.
func (dr *DeviceReconciler) protectSkippedDevice(device *models.DeviceConfig) {
	names := []string{device.Name}
	if device.RenameFrom != "" {
		names = append(names, device.RenameFrom)
	}
	var ids []int
	for _, name := range names {
		found, err := dr.client.Filter("dcim", "devices", map[string]interface{}{"name": name})
		if err != nil {
			dr.logger.Warning("Could not look up skipped device %s to keep it from prune: %v", name, err)
			for _, endpoint := range []string{"devices", "interfaces", "front-ports", "rear-ports", "modules", "cables"} {
				dr.client.MarkReconcileIncomplete("dcim", endpoint)
			}
			return
		}
		for _, d := range found {
			// Device names are unique per site; another site's device of the
			// same name is not this one.
			if site, _ := d["site"].(map[string]interface{}); device.SiteSlug != "" && site != nil &&
				site["slug"] != device.SiteSlug && site["name"] != device.SiteSlug {
				continue
			}
			ids = append(ids, utils.GetIDFromObject(d))
		}
	}
	for _, id := range ids {
		dr.client.MarkSeen("dcim", "devices", id)
		for _, endpoint := range []string{"interfaces", "front-ports", "rear-ports", "power-ports", "modules"} {
			objs, err := dr.client.Filter("dcim", endpoint, map[string]interface{}{"device_id": id})
			if err != nil {
				dr.logger.Warning("Could not list %s of skipped device %s to keep them from prune: %v", endpoint, device.Name, err)
				dr.client.MarkReconcileIncomplete("dcim", endpoint)
				if endpoint != "modules" {
					dr.client.MarkReconcileIncomplete("dcim", "cables")
				}
				continue
			}
			for _, obj := range objs {
				if endpoint != "power-ports" {
					dr.client.MarkSeen("dcim", endpoint, utils.GetIDFromObject(obj))
				}
				if cable := utils.GetIDFromObject(obj["cable"]); cable != 0 {
					dr.client.MarkSeen("dcim", "cables", cable)
				}
			}
		}
		dr.protectSkippedServices(device, id)
	}
}

// protectSkippedServices keeps prune off the services of a device this run
// skips: they are declarations skipped before they could be written. Only a
// device that declares services is looked at; where the list fails, the
// services endpoint is left out of prune altogether.
func (dr *DeviceReconciler) protectSkippedServices(device *models.DeviceConfig, id int) {
	if len(device.Services) == 0 {
		return
	}
	filter := map[string]interface{}{"device_id": id}
	if dr.client.UsesServiceParent() {
		filter = map[string]interface{}{"parent_object_type": "dcim.device", "parent_object_id": id}
	}
	objs, err := dr.client.Filter("ipam", "services", filter)
	if err != nil {
		dr.logger.Warning("Could not list services of skipped device %s to keep them from prune: %v", device.Name, err)
		dr.client.MarkReconcileIncomplete("ipam", "services")
		return
	}
	for _, obj := range objs {
		dr.client.MarkSeen("ipam", "services", utils.GetIDFromObject(obj))
	}
}

// templateComponentKinds are the component endpoints tagTemplateComponents
// looks at, in order.
var templateComponentKinds = []string{"power-ports", "power-outlets", "console-ports", "console-server-ports", "module-bays", "device-bays"}

// noteTemplateComponents records which kinds of template components a device
// has, for tagTemplateComponents to tag after every device is reconciled.
// Each kind is noted only where the device type declares it; a device with
// modules is noted for every kind a module type can bring.
func (dr *DeviceReconciler) noteTemplateComponents(deviceID int, device *models.DeviceConfig) {
	if deviceID == 0 || dr.client.ManagedTagID() == 0 {
		return
	}
	modules := len(device.Modules) > 0
	want := map[string]bool{
		"power-ports":          modules,
		"power-outlets":        modules,
		"console-ports":        modules,
		"console-server-ports": modules,
		"module-bays":          modules,
	}
	if dt := dr.deviceTypes[device.DeviceTypeSlug]; dt != nil {
		want["power-ports"] = want["power-ports"] || len(dt.PowerPorts) > 0
		want["power-outlets"] = want["power-outlets"] || len(dt.PowerOutlets) > 0
		want["console-ports"] = want["console-ports"] || len(dt.ConsolePorts) > 0
		want["console-server-ports"] = want["console-server-ports"] || len(dt.ConsoleServerPorts) > 0
		want["module-bays"] = want["module-bays"] || len(dt.ModuleBays) > 0
		want["device-bays"] = len(dt.DeviceBays) > 0
	}
	if dr.toTag == nil {
		dr.toTag = map[string][]int{}
		dr.deviceNames = map[int]string{}
	}
	dr.deviceNames[deviceID] = device.Name
	for _, endpoint := range templateComponentKinds {
		if want[endpoint] {
			dr.toTag[endpoint] = append(dr.toTag[endpoint], deviceID)
		}
	}
}

// tagTemplateComponents gives the managed tag to the components of the
// devices noted by noteTemplateComponents that are not declared one by one:
// power ports and outlets, console ports, module bays and device bays. NetBox
// creates them untagged from the templates of the device type and of
// installed module types, so without this a managed device shows objects that
// look unmanaged. None of these kinds is pruned, so the tag never makes a
// prune take one.
//
// Only components without the tag are listed, for many devices per request,
// so a run where everything is tagged costs a request per kind and 50
// devices rather than one per kind and device.
func (dr *DeviceReconciler) tagTemplateComponents() {
	for _, endpoint := range templateComponentKinds {
		ids := dr.toTag[endpoint]
		for _, chunk := range client.Chunks(ids) {
			objs, err := dr.client.Filter("dcim", endpoint, map[string]interface{}{
				"device_id": chunk, "tag__n": constants.ManagedTagSlug,
			})
			if err != nil {
				dr.logger.Warning("Could not list the untagged %s of %d devices to tag them: %v", endpoint, len(chunk), err)
				continue
			}
			byDevice := map[int][]client.Object{}
			for _, obj := range objs {
				id := utils.GetIDFromObject(obj["device"])
				byDevice[id] = append(byDevice[id], obj)
			}
			for _, id := range chunk {
				if len(byDevice[id]) > 0 {
					dr.tagComponents(dr.deviceNames[id], endpoint, byDevice[id])
				}
			}
		}
	}
	dr.toTag, dr.deviceNames = nil, nil
}

// tagComponents adds the managed tag to the fetched components that lack it.
// A failure is a warning: the tag is bookkeeping, not worth failing the device.
func (dr *DeviceReconciler) tagComponents(deviceName, endpoint string, objs []client.Object) {
	tagged := 0
	for _, obj := range objs {
		ok, err := dr.client.EnsureManagedTag("dcim", endpoint, obj)
		if err != nil {
			name, _ := obj["name"].(string)
			dr.logger.Warning("Could not tag %s %s of %s: %v", endpoint, name, deviceName, err)
			continue
		}
		if ok {
			tagged++
		}
	}
	if tagged > 0 {
		verb := "added"
		if dr.client.IsDryRun() {
			verb = "would add"
		}
		dr.logger.Info("  %s: %s the managed tag to %d %s", deviceName, verb, tagged, endpoint)
	}
}

// pendingCable tracks a cable that needs to be created after all devices are processed
type pendingCable struct {
	sourceDevice string
	deviceID     int // the source device's ID, for the bulk cable read
	sourcePort   string
	sourceType   string
	sourceID     int
	sourceRole   string // Device role slug (e.g., "patch-panel", "server", "switch")
	link         *models.LinkConfig
	// subject is the device that declares the link; the plan records the
	// cable for it.
	subject *models.DeviceConfig
}

// NewDeviceReconciler creates a new device reconciler
func NewDeviceReconciler(c *client.NetBoxClient) *DeviceReconciler {
	return &DeviceReconciler{
		client:          c,
		logger:          c.Logger(),
		cableReconciler: NewCableReconciler(c),
		pendingCables:   make([]pendingCable, 0),
		reconciled:      map[int]bool{},
		feedPorts:       map[int]bool{},
		reconciledNames: map[int]string{},
		noPowerWish:     map[int]bool{},
		plannedOutlets:  map[int]int{},
	}
}

// ReconcileDevices reconciles device configurations
func (dr *DeviceReconciler) ReconcileDevices(devices []*models.DeviceConfig) error {
	dr.logger.Info("Reconciling %d devices...", len(devices))

	// A child device is placed into a bay on its parent, which reconcileDevice
	// resolves with a live NetBox lookup — so a parent declared in this same run
	// must have been reconciled already. Order the list accordingly instead of
	// relying on the order the loader happened to read the files in.
	devices, err := sortDevicesByDependency(devices)
	if err != nil {
		return err
	}

	// A run over many devices looks each of them up by name several times
	// (itself, as a parent, as a cable or power peer) and each interface
	// address once. List the devices once instead (the addresses by host, in
	// matchIPAddresses); a change-based sync with a few devices in scope
	// keeps the single lookups.
	if len(devices) >= devicePreloadMinimum {
		dr.client.Load("dcim", "devices", "")
	}

	// Every declared device is paired with the NetBox device it is before
	// the first one is written, so a device that cannot be told apart
	// stops the run while nothing has changed yet.
	if err := dr.matchDevices(devices); err != nil {
		return err
	}
	// So is every address on their interfaces.
	if err := dr.matchAddresses(devices); err != nil {
		return err
	}
	dr.loadDeviceComponents(devices)

	// Phase 1: Reconcile all devices and their ports
	dr.logger.Debug("═══ Phase 1: Devices and Ports ═══")
	for i, device := range devices {
		dr.logger.Debug("──── Device %d/%d: %s ────", i+1, len(devices), device.Name)
		// Everything recorded while a device is reconciled (its interfaces,
		// addresses, modules) is recorded for that device.
		dr.client.Recorder().SetSubject(device)
		err := dr.reconcileDevice(device)
		dr.client.Recorder().SetSubject(nil)
		if err != nil {
			return fmt.Errorf("failed to reconcile device %s: %w", device.Name, err)
		}
	}

	// Power ports and outlets, after every device and its modules: a PSU
	// installed as a module brings its own port.
	if err := dr.reconcilePower(); err != nil {
		return err
	}

	dr.tagTemplateComponents()

	// Phase 2: Reconcile all cables (after all devices/ports exist)
	dr.logger.Debug("═══ Phase 2: Cables ═══")
	dr.logger.Info("Reconciling %d pending cable connections...", len(dr.pendingCables))
	if err := dr.reconcilePendingCables(); err != nil {
		return fmt.Errorf("failed to reconcile cables: %w", err)
	}
	// PDUs around the feeds: a port moving from a feed to a PDU outlet has
	// to be off the feed's cable before it can take a cable of its own.
	if err := dr.planPDUCables(); err != nil {
		return fmt.Errorf("failed to reconcile PDU cables: %w", err)
	}
	if err := dr.reconcileFeedCables(); err != nil {
		return fmt.Errorf("failed to reconcile power cables: %w", err)
	}
	if err := dr.applyPDUCables(); err != nil {
		return fmt.Errorf("failed to reconcile PDU cables: %w", err)
	}

	return nil
}

// devicePreloadMinimum is how many devices a run must reconcile before all
// devices are listed in one go. The listing costs a request per page of every
// device NetBox holds, so below this the single lookups are cheaper.
const devicePreloadMinimum = 10

// sortDevicesByDependency returns the devices ordered so that a parent always
// precedes the children it hosts, at any nesting depth. Devices that are not
// related by parent_device keep their original relative order, so a run's
// output stays stable and diffable.
//
// A parent_device that is not declared in this run is left alone: it must
// already exist in NetBox, and reconcileDevice looks it up there.
func sortDevicesByDependency(devices []*models.DeviceConfig) ([]*models.DeviceConfig, error) {
	// First occurrence wins; a duplicate name is a data error that stops the
	// run in the match (declaredTwice), before any device is written.
	indexByName := make(map[string]int, len(devices))
	for i, d := range devices {
		if _, seen := indexByName[d.Name]; !seen {
			indexByName[d.Name] = i
		}
	}

	const (
		unvisited = iota
		visiting
		done
	)
	state := make([]int, len(devices))
	sorted := make([]*models.DeviceConfig, 0, len(devices))

	// Depth-first emit: a device is appended only after its ancestors are.
	var visit func(i int, chain []string) error
	visit = func(i int, chain []string) error {
		switch state[i] {
		case done:
			return nil
		case visiting:
			// Includes a device naming itself as its own parent.
			return fmt.Errorf("parent_device cycle detected: %s",
				strings.Join(append(chain, devices[i].Name), " -> "))
		}

		state[i] = visiting
		if parent := devices[i].ParentDevice; parent != "" {
			if pi, ok := indexByName[parent]; ok {
				if err := visit(pi, append(chain, devices[i].Name)); err != nil {
					return err
				}
			}
		}
		state[i] = done

		sorted = append(sorted, devices[i])
		return nil
	}

	for i := range devices {
		if err := visit(i, nil); err != nil {
			return nil, err
		}
	}
	return sorted, nil
}

// reconcileDevice reconciles a single device. A missing required reference
// (site, role, device type) warns and skips the device, marking the endpoint's
// reconcile incomplete — the shared behavior of resolveRef.
func (dr *DeviceReconciler) reconcileDevice(device *models.DeviceConfig) error {
	siteID, ok := resolveRef(dr.client, reference{
		app: "dcim", endpoint: "sites", cacheKind: "sites",
		value: device.SiteSlug,
		kind:  "Site", forKind: "device", forName: device.Name,
		consumerApp: "dcim", consumerEndpoint: "devices",
	})
	if !ok {
		dr.protectSkippedDevice(device)
		return nil
	}

	roleID, ok := resolveRef(dr.client, reference{
		app: "dcim", endpoint: "device-roles", cacheKind: "roles",
		value: device.RoleSlug,
		kind:  "Role", forKind: "device", forName: device.Name,
		consumerApp: "dcim", consumerEndpoint: "devices",
	})
	if !ok {
		dr.protectSkippedDevice(device)
		return nil
	}

	deviceTypeID, ok := resolveRef(dr.client, reference{
		app: "dcim", endpoint: "device-types", cacheKind: "device_types",
		value: device.DeviceTypeSlug,
		kind:  "Device type", forKind: "device", forName: device.Name,
		consumerApp: "dcim", consumerEndpoint: "devices",
	})
	if !ok {
		dr.protectSkippedDevice(device)
		return nil
	}

	// A. Rack & Parent Logic
	var yamlRackID, parentRackID, deviceBayID int
	var finalRackID int

	// Get rack ID from YAML config if specified
	// CRITICAL: Use site-scoped lookup - racks are site-specific
	// (avoids cache collisions between same-named racks in different sites)
	if device.RackSlug != "" {
		if rackID, ok := dr.client.Cache().GetSiteID("racks", siteID, device.RackSlug); ok {
			yamlRackID = rackID
		} else {
			// Racks are only registered by the foundation phase, so a run that
			// skips it (--only devices) can miss one. Say so: placing a device
			// with no rack when the YAML asks for one is silent data loss.
			dr.logger.Warning("Rack %q not found at site %q for device %s; the device will have no rack, position or face",
				device.RackSlug, device.SiteSlug, device.Name)
		}
	}

	// Handle parent device and device bay installation
	if device.ParentDevice != "" {
		// device_bay is required to place a child into a parent.
		if device.DeviceBay == "" {
			return fmt.Errorf("device_bay must be specified when parent_device is set")
		}

		// Find parent device (live lookup: a parent declared in the same run has
		// really been created by an earlier iteration on a live apply).
		parentDevices, err := dr.client.Filter("dcim", "devices", map[string]interface{}{
			"name": device.ParentDevice,
		})
		if err != nil {
			return fmt.Errorf("failed to look up parent device %s: %w", device.ParentDevice, err)
		}
		if len(parentDevices) == 0 {
			// In --dry-run a parent added in this same run does not exist in
			// NetBox yet, so it cannot be resolved. Skip placing the child rather
			// than aborting validation; it is placed for real on the apply.
			if dr.client.IsDryRun() {
				dr.logger.Warning("Parent device %s not found yet (declared this run?); skipping %s placement in dry-run", device.ParentDevice, device.Name)
				dr.protectSkippedDevice(device)
				return nil
			}
			return fmt.Errorf("parent device %s not found", device.ParentDevice)
		}
		parentDevice := parentDevices[0]
		parentDeviceID := utils.GetIDFromObject(parentDevice)

		// Get parent's rack if it has one
		if rack, ok := parentDevice["rack"].(map[string]interface{}); ok {
			if rackID, ok := rack["id"].(float64); ok {
				parentRackID = int(rackID)
			}
		}

		bays, err := dr.client.Filter("dcim", "device-bays", map[string]interface{}{
			"device_id": parentDeviceID,
			"name":      device.DeviceBay,
		})
		if err != nil {
			return fmt.Errorf("failed to look up device bay %s on parent %s: %w", device.DeviceBay, device.ParentDevice, err)
		}
		if len(bays) == 0 {
			// The bay is self-healed from a device-bay template during the apply
			// (see reconcileDeviceBays), so in dry-run a not-yet-created parent's
			// bay is expected to be missing. Skip placement instead of failing.
			if dr.client.IsDryRun() {
				dr.logger.Warning("Device bay %s not found on parent %s yet; skipping %s placement in dry-run", device.DeviceBay, device.ParentDevice, device.Name)
				dr.protectSkippedDevice(device)
				return nil
			}
			return fmt.Errorf("device bay %s not found on parent %s", device.DeviceBay, device.ParentDevice)
		}
		deviceBayID = utils.GetIDFromObject(bays[0])
	}

	// Determine final rack ID: YAML rack takes precedence, then parent's rack.
	// A bay-mounted device is the exception: NetBox derives its location from
	// the parent and installDeviceIntoBay has to clear rack/position/face to
	// install it, so sending a rack here would be undone on install and
	// re-sent on the next run forever. Inventory files commonly set `rack`
	// in a shared `defaults` block, so a blade inherits one it must not use.
	switch {
	case deviceBayID > 0:
		finalRackID = 0
	case yamlRackID > 0:
		finalRackID = yamlRackID
	case parentRackID > 0:
		finalRackID = parentRackID
	}

	// B. Build device payload
	// Default status to "active" if not provided
	status := defaultStatus(device.Status)

	payload := map[string]interface{}{
		"name":        device.Name,
		"site":        siteID,
		"role":        roleID,
		"device_type": deviceTypeID,
		"status":      status,
	}

	// Add rack if we have one
	if finalRackID > 0 {
		payload["rack"] = finalRackID
	}

	// Handle position and face based on device type
	if deviceBayID > 0 {
		// Child device going into a bay - remove position and face
		// (will be installed into bay after creation)
	} else if finalRackID > 0 {
		// Rack-mounted device - can have position and face
		if device.Position > 0 {
			payload["position"] = device.Position
		}
		if face := device.EffectiveFace(); face != "" {
			payload["face"] = face
		}
	}
	// Else: No rack and no bay - position/face cannot be set

	if device.Serial != "" {
		payload["serial"] = device.Serial
	}

	if device.AssetTag != "" {
		payload["asset_tag"] = device.AssetTag
	}

	setTenant(dr.client, payload, device.Tenant, "device", device.Name)
	setPlatform(dr.client, payload, device.Platform, "device", device.Name)
	laterCluster := dr.setCluster(payload, device, siteID)

	// Only the custom fields the YAML declares are sent. NetBox returns every
	// defined field on an object, and the client compares the declared subset
	// against it (see mapSubsetEqual), so a field this repository says nothing
	// about keeps whatever value it has — including one a human set in the UI.
	if len(device.CustomFields) > 0 {
		payload["custom_fields"] = device.CustomFields
	}

	// C. Create or update device. A device matchDevices paired with one in
	// NetBox is that one, wherever it is and whatever it was called; any
	// other is created without a second lookup (the match has run the
	// fallback already), named in the plan by the lookup it always had.
	setTags(dr.client, payload, device.Tags, "device", device.Name)
	tags, _ := payload["tags"].([]int)
	tags = append([]int(nil), tags...)
	var deviceObj client.Object
	var err error
	if id := dr.matched[device]; id > 0 {
		deviceObj, err = dr.client.Apply("dcim", "devices", map[string]interface{}{"id": id}, payload)
	} else {
		deviceObj, err = dr.client.CreateNew("dcim", "devices", map[string]interface{}{"name": device.Name, "site_id": siteID}, payload)
	}
	if err != nil {
		return fmt.Errorf("failed to apply device: %w", err)
	}

	deviceID := utils.GetIDFromObject(deviceObj)
	if laterCluster {
		dr.laterClusters = append(dr.laterClusters, DeviceCluster{DeviceID: deviceID, Device: device.Name, Cluster: device.Cluster, Tags: tags})
	}
	if deviceID != 0 {
		dr.reconciled[deviceID] = true
		dr.reconciledNames[deviceID] = device.Name
		dr.noPowerWish[deviceID] = !device.Power.Cabled()
	}
	if deviceID == 0 {
		dr.logger.Debug("Device created in dry-run mode")
		if device.Power != nil && len(device.Power.Feeds) > 0 {
			dr.feedWishes = append(dr.feedWishes, feedWish{device: device})
		}
		if device.Power != nil && len(device.Power.PDUs) > 0 {
			dr.pduWishes = append(dr.pduWishes, pduWish{device: device})
		}
		return nil
	}

	// D. Install device into bay if specified
	if deviceBayID > 0 {
		if err := dr.installDeviceIntoBay(deviceID, deviceBayID, device); err != nil {
			return fmt.Errorf("failed to install device into bay: %w", err)
		}
	}

	// Each component lookup below would otherwise be its own request; list
	// the device's components once per kind instead (a device the match
	// paired is listed already, with others).
	loadComponents(dr.client, "dcim", "device_id", []int{deviceID}, dr.componentEndpoints(device)...)

	// Self-healing: Create missing device bays from device type templates
	dr.logger.Debug("  Reconciling device bays for %s...", device.Name)
	if err := dr.reconcileDeviceBays(deviceID, deviceTypeID); err != nil {
		return fmt.Errorf("failed to reconcile device bays: %w", err)
	}

	// Modules before the ports: an installed module brings ports of its own,
	// and a port of a module the YAML also lists must be the module's, not
	// one the sync made first (NetBox then refuses the module for good).
	dr.logger.Debug("  Reconciling modules for %s...", device.Name)
	if err := dr.reconcileModules(deviceID, device); err != nil {
		return fmt.Errorf("failed to reconcile modules: %w", err)
	}

	// Reconcile components
	dr.logger.Debug("  Reconciling interfaces for %s...", device.Name)
	if err := dr.reconcileInterfaces(deviceID, device); err != nil {
		return fmt.Errorf("failed to reconcile interfaces: %w", err)
	}

	// Rear ports must exist before front ports: front ports reference
	// them by ID (same ordering constraint as device type templates).
	dr.logger.Debug("  Reconciling rear ports for %s...", device.Name)
	if err := dr.reconcileRearPorts(deviceID, device); err != nil {
		return fmt.Errorf("failed to reconcile rear ports: %w", err)
	}

	dr.logger.Debug("  Reconciling front ports for %s...", device.Name)
	if err := dr.reconcileFrontPorts(deviceID, device); err != nil {
		return fmt.Errorf("failed to reconcile front ports: %w", err)
	}

	// The hardware's own ports are not the YAML's to delete.
	dr.protectTemplatePorts(deviceID, device)

	// The power ports and outlets wait until every device exists: see
	// reconcilePower.
	dr.powerJobs = append(dr.powerJobs, powerJob{device: device, deviceID: deviceID})
	if device.Power != nil && len(device.Power.Feeds) > 0 {
		wish := feedWish{device: device, deviceID: deviceID}
		// The rack as NetBox holds it, where the device is in the rack the
		// YAML names already; a device this run moves is read again.
		if rack, _ := deviceObj["rack"].(map[string]interface{}); finalRackID > 0 && utils.GetIDFromObject(rack) == finalRackID {
			wish.rackID = finalRackID
			wish.rackName, _ = rack["name"].(string)
		}
		dr.feedWishes = append(dr.feedWishes, wish)
	}
	if device.Power != nil && len(device.Power.PDUs) > 0 {
		dr.pduWishes = append(dr.pduWishes, pduWish{device: device, deviceID: deviceID})
	}

	// After the modules and power ports: they bring components of their own.
	dr.noteTemplateComponents(deviceID, device)

	// After the interfaces, so the addresses a service names exist.
	if err := reconcileServices(dr.client, deviceServiceParent(deviceID, device), device.Services); err != nil {
		return fmt.Errorf("failed to reconcile services: %w", err)
	}

	return nil
}

// reconcileInterfaces reconciles device interfaces
func (dr *DeviceReconciler) reconcileInterfaces(deviceID int, device *models.DeviceConfig) error {
	// Get device's site ID for site-aware VLAN lookups
	// VLANs with the same name can exist at different sites, so we use site-scoped cache
	siteID, ok := dr.client.Cache().GetGlobalID("sites", device.SiteSlug)
	if !ok {
		return fmt.Errorf("site %s not found in cache", device.SiteSlug)
	}

	for i, iface := range device.Interfaces {
		dr.logger.Debug("    Interface %d/%d: %s", i+1, len(device.Interfaces), iface.Name)

		payload := map[string]interface{}{
			"device":  deviceID,
			"name":    iface.Name,
			"enabled": iface.IsEnabled(),
		}

		// A port of a module this run installs comes with the module; in a
		// dry run the module was only planned, so the port is not planned as
		// one the sync creates.
		if dr.client.IsDryRun() {
			if brought := dr.newModulePorts[deviceID][iface.Name]; brought {
				if _, exists := dr.lookupDeviceInterface(deviceID, iface.Name); !exists {
					dr.logger.Debug("      %s comes with a module this run installs", iface.Name)
					continue
				}
			}
		}

		// Only include type if not empty (NetBox rejects empty string). A
		// template interface leaves it out, as the device type gives it. When
		// the device lacks the interface anyway — its device type was changed,
		// which NetBox does not re-apply templates for — the template's type
		// is sent so it can be created. An existing interface keeps its type.
		if iface.Type != "" {
			payload["type"] = iface.Type
		} else if t := dr.templateType(device, "interfaces", iface.Name); t != "" {
			if _, exists := dr.lookupDeviceInterface(deviceID, iface.Name); !exists {
				payload["type"] = t
			}
		}

		if iface.Label != "" {
			payload["label"] = iface.Label
		}
		if iface.Description != "" {
			payload["description"] = iface.Description
		}
		if iface.MTU > 0 {
			payload["mtu"] = iface.MTU
		}

		// VLAN configuration. VLANs are looked up per site: the same name
		// can exist at several sites.
		setInterfaceVLANs(payload, iface.Mode, iface.UntaggedVLAN, iface.TaggedVLANs, func(name string) (int, bool) {
			return dr.client.Cache().GetSiteID("vlans", siteID, name)
		}, func(kind, name string) {
			dr.logger.Warning("      %s VLAN %s not found at site %s (ID: %d)", kind, name, device.SiteSlug, siteID)
		})

		lookup := map[string]interface{}{
			"device_id": deviceID,
			"name":      iface.Name,
		}

		lookup, err := dr.client.RenamedLookup("dcim", "interfaces", iface.Name, lookup, "name", nonEmpty(iface.RenameFrom))
		if err != nil {
			return err
		}
		setTags(dr.client, payload, iface.Tags, "interface", device.Name+" "+iface.Name)
		ifaceObj, err := dr.client.Apply("dcim", "interfaces", lookup, payload)
		if err != nil {
			return fmt.Errorf("failed to apply interface %s: %w", iface.Name, err)
		}

		ifaceID := utils.GetIDFromObject(ifaceObj)

		// Reconcile every address the interface declares.
		if ifaceID > 0 {
			primary := iface.PrimaryAddresses()
			for _, ip := range iface.Addresses() {
				dr.logger.Debug("      IP Address: %s", ip.Address)
				if err := dr.reconcileIPAddress(deviceID, ifaceID, ip, containsAddress(primary, ip)); err != nil {
					return fmt.Errorf("failed to reconcile IP %s for %s: %w", ip.Address, iface.Name, err)
				}
			}
		}

		// Queue cable for later reconciliation (after all devices are processed)
		if iface.Link != nil && ifaceID > 0 {
			dr.logger.Debug("      Cable: %s → %s[%s]", iface.Name, iface.Link.PeerDevice, iface.Link.PeerPort)
			dr.pendingCables = append(dr.pendingCables, pendingCable{
				sourceDevice: device.Name,
				deviceID:     deviceID,
				subject:      device,
				sourcePort:   iface.Name,
				sourceType:   "dcim.interface",
				sourceID:     ifaceID,
				sourceRole:   device.RoleSlug, // Track device role for port type determination
				link:         iface.Link,
			})
		}
	}

	// LAG membership runs after the loop: a member points at the LAG by ID, so
	// the LAG interface must already exist, and it may be declared after its
	// members in the YAML.
	if err := dr.reconcileLAGMembers(deviceID, device); err != nil {
		return err
	}

	return nil
}

// reconcileLAGMembers binds each interface listed under a LAG's `members` to
// that LAG. Members are interfaces on the same device; one that does not exist
// is reported rather than skipped silently, since a bond missing a leg is a
// real difference from what the YAML asked for.
func (dr *DeviceReconciler) reconcileLAGMembers(deviceID int, device *models.DeviceConfig) error {
	for _, iface := range device.Interfaces {
		if len(iface.Members) == 0 {
			continue
		}

		lagID, ok := dr.lookupDeviceInterface(deviceID, iface.Name)
		if !ok {
			if dr.client.IsDryRun() {
				dr.logger.Warning("      LAG %s is only planned in this run; skipping member binding in dry-run", iface.Name)
				dr.client.MarkReconcileIncomplete("dcim", "interfaces")
				continue
			}
			return fmt.Errorf("LAG interface %s not found on device %s", iface.Name, device.Name)
		}

		for _, member := range iface.Members {
			if _, ok := dr.lookupDeviceInterface(deviceID, member); !ok {
				dr.logger.Warning("      LAG %s lists member %s, which does not exist on %s; not bound",
					iface.Name, member, device.Name)
				dr.client.MarkReconcileIncomplete("dcim", "interfaces")
				continue
			}
			dr.logger.Debug("      LAG %s ← member %s", iface.Name, member)
			payload := map[string]interface{}{"device": deviceID, "name": member, "lag": lagID}
			// The client stamps tags on every payload, so the member's own
			// declared tags must ride along or binding it would strip them.
			setTags(dr.client, payload, declaredInterfaceTags(device, member), "interface", device.Name+" "+member)
			if _, err := dr.client.Apply("dcim", "interfaces",
				map[string]interface{}{"device_id": deviceID, "name": member},
				payload,
			); err != nil {
				return fmt.Errorf("failed to bind %s into LAG %s: %w", member, iface.Name, err)
			}
		}
	}

	return nil
}

// declaredInterfaceTags returns the tags a device declares on one of its
// interfaces, nil when the interface is not listed.
func declaredInterfaceTags(device *models.DeviceConfig, name string) []string {
	for _, iface := range device.Interfaces {
		if iface.Name == name {
			return iface.Tags
		}
	}
	return nil
}

// setCluster resolves the device's declared cluster into its payload. A
// device that declares no cluster gets no `cluster` field, so a cluster
// somebody assigned in the NetBox UI survives a sync, as a tenant does.
//
// Clusters are reconciled after the devices. A cluster that does not exist
// yet is most likely new in this run, and a cluster NetBox holds at another
// site than the device's, while the YAML declares it at the device's site,
// is moved there by this run: NetBox refuses a device whose cluster belongs
// to a different site. In both cases later is true, and the virtualization
// phase assigns the cluster once it exists where it belongs
// (AssignDeviceClusters). siteID is the device's site (0 for one only
// planned in --dry-run).
func (dr *DeviceReconciler) setCluster(payload map[string]interface{}, device *models.DeviceConfig, siteID int) (later bool) {
	if device.Cluster == "" {
		return false
	}
	id, ok := lookupClusterID(dr.client, device.Cluster)
	if !ok || id == 0 {
		dr.logger.Info("Cluster %s of device %s does not exist yet; it is assigned after the clusters", device.Cluster, device.Name)
		return true
	}
	if dr.clusterMovesHere(device, siteID) {
		dr.logger.Info("Cluster %s of device %s moves to site %s in this run; it is assigned after the clusters", device.Cluster, device.Name, device.SiteSlug)
		// The device leaves the cluster for now: NetBox refuses a device at
		// another site than its cluster, so a device that moves with its
		// cluster could not move while still in it, and the cluster could
		// not move while its devices were still at the old site.
		payload["cluster"] = client.Clear
		return true
	}
	payload["cluster"] = id
	return false
}

// clusterMovesHere reports whether the device's cluster is declared at the
// device's site but NetBox still holds it at another one.
func (dr *DeviceReconciler) clusterMovesHere(device *models.DeviceConfig, siteID int) bool {
	declared, ok := dr.clusterSites[device.Cluster]
	if !ok || declared != device.SiteSlug {
		return false
	}
	live, ok := dr.clusterLiveSites[device.Cluster]
	if !ok {
		live = lookupClusterSiteID(dr.client, device.Cluster)
		if dr.clusterLiveSites == nil {
			dr.clusterLiveSites = make(map[string]int)
		}
		dr.clusterLiveSites[device.Cluster] = live
	}
	return live != 0 && live != siteID
}

// lookupDeviceInterface resolves an interface by name on a device.
func (dr *DeviceReconciler) lookupDeviceInterface(deviceID int, name string) (int, bool) {
	found, err := dr.client.Filter("dcim", "interfaces", map[string]interface{}{
		"device_id": deviceID,
		"name":      name,
	})
	if err != nil || len(found) == 0 {
		return 0, false
	}
	id := utils.GetIDFromObject(found[0])
	return id, id > 0
}

// matchAddresses pairs every address on the interfaces of the declared
// devices with the NetBox address it is (see matchInterfaceAddresses).
func (dr *DeviceReconciler) matchAddresses(devices []*models.DeviceConfig) (err error) {
	var ifaces []ifaceAddresses
	for _, device := range devices {
		for _, iface := range device.Interfaces {
			ifaces = append(ifaces, ifaceAddresses{ipParent{"device", dr.matched[device]}, "on " + device.Name + " " + iface.Name, iface.Addresses()})
		}
	}
	dr.addresses, dr.addressOf, err = matchInterfaceAddresses(dr.client, ifaces)
	return err
}

// reconcileIPAddress reconciles one IP address of an interface, and makes it
// the device's primary IP for its family when primary is set. An address
// that moves here from another device stops being that device's primary IP
// first.
func (dr *DeviceReconciler) reconcileIPAddress(deviceID, ifaceID int, ipConfig *models.IPConfig, primary bool) error {
	m := dr.addressOf[ipConfig]
	if m == nil || m.skip {
		return nil
	}

	payload := map[string]interface{}{
		"address":              ipConfig.Address,
		"assigned_object_type": constants.AssignedObjectInterface,
		"assigned_object_id":   ifaceID,
	}

	// Only include status if explicitly set (NetBox rejects empty string)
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
	lookup := map[string]interface{}{
		"address": ipConfig.Address,
	}
	if m.hasVRF {
		lookup["vrf_id"] = m.vrfID
	}

	ipID, err := dr.addresses.apply(m, ipConfig.Address, nil, lookup, payload, ipConfig.Tags, &ipTarget{
		ifaceType: constants.AssignedObjectInterface, ifaceID: ifaceID,
		parent: ipParent{field: "device", id: deviceID},
	})
	if err != nil {
		return fmt.Errorf("failed to apply IP address: %w", err)
	}

	// Set as primary IP if requested
	if primary {
		if ipID > 0 {
			if err := dr.setPrimaryIP(deviceID, ipID); err != nil {
				return fmt.Errorf("failed to set primary IP: %w", err)
			}
		}
	}

	return nil
}

// containsAddress reports whether ip is one of list, by identity: the
// addresses come from the same interface declaration.
func containsAddress(list []*models.IPConfig, ip *models.IPConfig) bool {
	for _, candidate := range list {
		if candidate == ip {
			return true
		}
	}
	return false
}

// setPrimaryIP sets the primary IP for a device
func (dr *DeviceReconciler) setPrimaryIP(deviceID, ipID int) error {
	// Get the IP address to determine family
	ipObj, err := dr.client.Get("ipam", "ip-addresses", ipID)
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

	// Skip the PATCH if the device already points at this IP. A direct Update
	// records an "update" unconditionally, so re-setting an unchanged primary
	// IP inflates the change count on every run.
	device, err := dr.client.Get("dcim", "devices", deviceID)
	if err != nil {
		return fmt.Errorf("failed to get device: %w", err)
	}
	if utils.GetIDFromObject(device[field]) == ipID {
		return nil
	}

	// Update device
	err = dr.client.Update("dcim", "devices", deviceID, map[string]interface{}{
		field: ipID,
	})

	if err != nil {
		return fmt.Errorf("failed to update device primary IP: %w", err)
	}

	dr.logger.Info("Set primary IP for device %d", deviceID)
	return nil
}

// reconcileModules reconciles device modules
func (dr *DeviceReconciler) reconcileModules(deviceID int, device *models.DeviceConfig) error {
	for _, module := range device.Modules {
		// Get module type ID
		moduleTypeID, ok := dr.client.Cache().GetGlobalID("module_types", module.ModuleTypeSlug)
		if !ok {
			dr.logger.Warning("Module type %s not found, skipping", module.ModuleTypeSlug)
			// A declared module was skipped; keep prune off this endpoint so a
			// declared-but-unreconciled module is not mistaken for an orphan.
			dr.client.MarkReconcileIncomplete("dcim", "modules")
			continue
		}

		// Find module bay
		bays, err := dr.client.Filter("dcim", "module-bays", map[string]interface{}{
			"device_id": deviceID,
			"name":      module.Name,
		})
		if err != nil {
			return fmt.Errorf("failed to find module bay: %w", err)
		}

		var bayID int
		if len(bays) > 0 {
			bayID = utils.GetIDFromObject(bays[0])
		} else {
			// NetBox adds a device type's module bays only when it creates the
			// device, so a bay added to the type later is missing on the
			// devices that already exist. Create it from the template.
			created, ok, err := dr.createTemplateModuleBay(deviceID, device, module.Name)
			if err != nil {
				return err
			}
			if !ok {
				dr.logger.Warning("Module bay %s not found on device, skipping", module.Name)
				dr.client.MarkReconcileIncomplete("dcim", "modules")
				continue
			}
			bayID = created
		}

		// Default status to "active" if not provided
		status := module.Status
		if status == "" {
			status = "active"
		}

		payload := map[string]interface{}{
			"device":      deviceID,
			"module_bay":  bayID,
			"module_type": moduleTypeID,
			"status":      status,
		}

		// Only a declared serial is sent. This used to send an explicit empty
		// string whenever the YAML omitted one, which cleared the serial of
		// every module on every sync — including one somebody had typed into
		// the NetBox UI. NetBox's module serial is an optional blank field, so
		// omitting it on create leaves it empty just the same, and omitting it
		// on update leaves whatever is there alone. Saying nothing is how this
		// controller declines to have an opinion.
		if module.Serial != "" {
			payload["serial"] = module.Serial
		}

		if module.AssetTag != "" {
			payload["asset_tag"] = module.AssetTag
		}
		if module.Description != "" {
			payload["description"] = module.Description
		}

		setTags(dr.client, payload, module.Tags, "module", device.Name+" "+module.Name)

		lookup := map[string]interface{}{
			"device_id":     deviceID,
			"module_bay_id": bayID,
		}

		installed, err := dr.installedModule(deviceID, bayID)
		if err != nil {
			return fmt.Errorf("failed to look up module %s: %w", module.Name, err)
		}
		if installed != nil && utils.GetIDFromObject(installed["module_type"]) != moduleTypeID {
			// NetBox makes a module's components only when the module is
			// installed; patching the type would leave the old type's ports
			// on the device under the new type. Install it again instead,
			// as a module of the new type would be.
			dr.logger.Warning("  %s: module %s changes type to %s; it is installed again, and the ports of its old type go with the old module",
				device.Name, module.Name, module.ModuleTypeSlug)
			if err := dr.dropModuleCables(device, module.Name, utils.GetIDFromObject(installed)); err != nil {
				return err
			}
			if err := dr.client.Delete("dcim", "modules", utils.GetIDFromObject(installed)); err != nil {
				return fmt.Errorf("failed to remove module %s to install its new type: %w", module.Name, err)
			}
			installed = nil
		}
		if installed == nil {
			// A dry run plans the module without making its ports.
			if dr.newModulePorts == nil {
				dr.newModulePorts = map[int]map[string]bool{}
			}
			if dr.newModulePorts[deviceID] == nil {
				dr.newModulePorts[deviceID] = map[string]bool{}
			}
			for name := range dr.portsOfModule(device, module, "interfaces") {
				dr.newModulePorts[deviceID][name] = true
			}
			// A port of the module that exists already, one the sync made
			// before the module was there or one left from an earlier
			// attempt, becomes the module's instead of making NetBox refuse
			// the module because of the name.
			payload["adopt_components"] = true
			_, err = dr.client.CreateNew("dcim", "modules", lookup, payload)
		} else {
			_, err = dr.client.ApplyByID("dcim", "modules", utils.GetIDFromObject(installed), device.Name+" "+module.Name, payload)
		}
		if err != nil {
			return fmt.Errorf("failed to apply module %s: %w", module.Name, err)
		}
	}

	return nil
}

// moduleComponentKinds are the components a module type can bring that take
// a cable.
var moduleComponentKinds = []string{"interfaces", "front-ports", "rear-ports", "power-ports", "power-outlets", "console-ports", "console-server-ports"}

// dropModuleCables deletes the managed cables on the ports of a module about
// to be removed. NetBox deletes the ports with the module but keeps their
// cables with one end left, which then hold the other end (a PDU outlet, a
// switch port) for good: the sync cabled the new port elsewhere, and prune
// cannot tell whose a cable with one end is. The cables the YAML declares on
// the new ports are made again in the same run. A cable without the tag is
// not the sync's to delete and is left, with a warning.
func (dr *DeviceReconciler) dropModuleCables(device *models.DeviceConfig, bay string, moduleID int) error {
	managed := dr.client.ManagedTagID()
	done := map[int]bool{}
	for _, endpoint := range moduleComponentKinds {
		ports, err := dr.client.Filter("dcim", endpoint, map[string]interface{}{"module_id": moduleID})
		if err != nil {
			return fmt.Errorf("failed to list the %s of module %s of %s: %w", endpoint, bay, device.Name, err)
		}
		for _, port := range ports {
			cableID := utils.GetIDFromObject(port["cable"])
			if cableID == 0 || done[cableID] {
				continue
			}
			done[cableID] = true
			cable, err := dr.client.Get("dcim", "cables", cableID)
			if err != nil {
				return fmt.Errorf("failed to read cable %d of module %s of %s: %w", cableID, bay, device.Name, err)
			}
			name, _ := port["name"].(string)
			if managed == 0 || !cableHasTag(cable, managed) {
				dr.logger.Warning("  %s: cable %d on %s of module %s was not made by the sync; it keeps one end when the module is installed again", device.Name, cableID, name, bay)
				continue
			}
			if err := dr.client.Delete("dcim", "cables", cableID); err != nil {
				return fmt.Errorf("failed to remove cable %d on %s of module %s of %s: %w", cableID, name, bay, device.Name, err)
			}
		}
	}
	return nil
}

// installedModule returns the module in the bay, or nil. A bay that is only
// planned in this run (dry run) has none.
func (dr *DeviceReconciler) installedModule(deviceID, bayID int) (client.Object, error) {
	if bayID == 0 {
		return nil, nil
	}
	var found []client.Object
	if listed, ok := dr.client.Listed("dcim", "modules", "device_id", deviceID); ok {
		for _, m := range listed {
			if utils.GetIDFromObject(m["module_bay"]) == bayID {
				found = append(found, m)
			}
		}
	} else {
		var err error
		found, err = dr.client.Filter("dcim", "modules", map[string]interface{}{"device_id": deviceID, "module_bay_id": bayID})
		if err != nil {
			return nil, err
		}
	}
	if len(found) == 0 {
		return nil, nil
	}
	return found[0], nil
}

// createTemplateModuleBay creates the module bay of that name the device type
// defines, with the managed tag like every other object of the device; module
// bays are not pruned. ok is false when the type defines no such bay. In a
// dry run the returned id is 0.
func (dr *DeviceReconciler) createTemplateModuleBay(deviceID int, device *models.DeviceConfig, name string) (id int, ok bool, err error) {
	dt := dr.deviceTypes[device.DeviceTypeSlug]
	if dt == nil {
		return 0, false, nil
	}
	for _, tmpl := range dt.ModuleBays {
		if tmpl.Name != name {
			continue
		}
		payload := map[string]interface{}{"device": deviceID, "name": tmpl.Name}
		if tmpl.Label != "" {
			payload["label"] = tmpl.Label
		}
		if tmpl.Position != "" {
			payload["position"] = tmpl.Position
		}
		if tmpl.Description != "" {
			payload["description"] = tmpl.Description
		}
		payload = dr.client.Tags().InjectTag(payload, dr.client.ManagedTagID())
		obj, err := dr.client.Create("dcim", "module-bays", payload)
		if err != nil {
			return 0, false, fmt.Errorf("failed to create module bay %s: %w", name, err)
		}
		if !dr.client.IsDryRun() { // a dry run has logged the request it did not send
			dr.logger.Success("  + %s: created module bay %s from device type %s", device.Name, name, device.DeviceTypeSlug)
		}
		return utils.GetIDFromObject(obj), true, nil
	}
	return 0, false, nil
}

// installDeviceIntoBay installs a device into a device bay using the bay-centric approach
func (dr *DeviceReconciler) installDeviceIntoBay(deviceID, deviceBayID int, device *models.DeviceConfig) error {
	dr.logger.Debug("  Installing device into bay...")

	// Check if the bay already holds this device. The device serializer has no
	// "device_bay" field (the relationship is exposed as the bay's
	// "installed_device"), so reading it off the device never matched and the
	// detach/install pair re-ran on every sync, inflating the change count.
	currentBay, err := dr.client.Get("dcim", "device-bays", deviceBayID)
	if err != nil {
		return fmt.Errorf("failed to get current device bay state: %w", err)
	}
	if utils.GetIDFromObject(currentBay["installed_device"]) == deviceID {
		dr.logger.Debug("  ✓ Already installed in correct device bay")
		return nil
	}

	if dr.client.IsDryRun() {
		dr.logger.Info("  [DRY-RUN] Would install into device bay %s", device.DeviceBay)
		return nil
	}

	// STEP 1: "Free" the device by removing rack/position/face
	// A device cannot go into a bay if it has these fields set
	dr.logger.Debug("    1. Detaching device from rack...")
	err = dr.client.Update("dcim", "devices", deviceID, map[string]interface{}{
		"rack":     nil,
		"position": nil,
		"face":     nil,
	})
	if err != nil {
		return fmt.Errorf("failed to detach device from rack: %w", err)
	}

	// STEP 2: Take the device out of the bay it sits in now. NetBox refuses to
	// install a device that another bay still holds ("already installed in
	// ..."), so a changed device_bay has to vacate the old bay first. Only a
	// bay that really holds this device is emptied: a bay occupied by another
	// device is that device's to leave.
	occupied, err := dr.client.Filter("dcim", "device-bays", map[string]interface{}{
		"installed_device_id": deviceID,
	})
	if err != nil {
		return fmt.Errorf("failed to look up the bay the device is installed in: %w", err)
	}
	for _, bay := range occupied {
		bayID := utils.GetIDFromObject(bay)
		if bayID == 0 || bayID == deviceBayID || utils.GetIDFromObject(bay["installed_device"]) != deviceID {
			continue
		}
		dr.logger.Info("  Removing %s from device bay %v before installing it into %s", device.Name, bay["name"], device.DeviceBay)
		if err := dr.client.Update("dcim", "device-bays", bayID, map[string]interface{}{
			"installed_device": nil,
		}); err != nil {
			return fmt.Errorf("failed to remove the device from its previous bay: %w", err)
		}
	}

	// STEP 3: Update the bay to install the device
	// This is the NetBox API way to install a device into a bay
	dr.logger.Debug("    3. Updating bay to install device...")
	err = dr.client.Update("dcim", "device-bays", deviceBayID, map[string]interface{}{
		"installed_device": deviceID,
	})
	if err != nil {
		return fmt.Errorf("failed to update device bay: %w", err)
	}

	dr.logger.Success("  ✓ Installed %s into device bay %s", device.Name, device.DeviceBay)
	return nil
}

// reconcileDeviceBays performs self-healing by creating missing device bays
// based on the device type templates
func (dr *DeviceReconciler) reconcileDeviceBays(deviceID, deviceTypeID int) error {
	// Get device bay templates for this device type
	// The device types are reconciled before the devices and nothing here
	// changes their templates, so one listing per type serves every device
	// of that type.
	templates, known := dr.bayTemplates[deviceTypeID]
	if !known {
		var err error
		templates, err = dr.client.Filter("dcim", "device-bay-templates", map[string]interface{}{
			"device_type_id": deviceTypeID,
		})
		if err != nil {
			return fmt.Errorf("failed to get device bay templates: %w", err)
		}
		if dr.bayTemplates == nil {
			dr.bayTemplates = make(map[int][]client.Object)
		}
		dr.bayTemplates[deviceTypeID] = templates
	}

	// If no templates, this device type doesn't support bays - skip silently
	if len(templates) == 0 {
		return nil
	}

	dr.logger.Debug("    Checking %d device bay template(s)", len(templates))

	// Get existing device bays on the device
	existingBays, err := dr.client.Filter("dcim", "device-bays", map[string]interface{}{
		"device_id": deviceID,
	})
	if err != nil {
		return fmt.Errorf("failed to get existing device bays: %w", err)
	}

	// Build map of existing bay names
	existingBayNames := make(map[string]bool)
	for _, bay := range existingBays {
		if name, ok := bay["name"].(string); ok {
			existingBayNames[name] = true
		}
	}

	// Check each template and create missing bays
	for _, tmpl := range templates {
		name, ok := tmpl["name"].(string)
		if !ok {
			continue
		}

		if existingBayNames[name] {
			continue // Bay already exists
		}

		// Create missing bay
		dr.logger.Debug("    Missing bay '%s' - creating...", name)

		bayPayload := map[string]interface{}{
			"device": deviceID,
			"name":   name,
		}

		// Add label if present in template
		if label, ok := tmpl["label"].(string); ok && label != "" {
			bayPayload["label"] = label
		}

		if dr.client.IsDryRun() {
			dr.logger.Info("    [DRY-RUN] Would create device bay '%s'", name)
		} else {
			bayPayload = dr.client.Tags().InjectTag(bayPayload, dr.client.ManagedTagID())
			_, err := dr.client.Create("dcim", "device-bays", bayPayload)
			if err != nil {
				return fmt.Errorf("failed to create device bay %s: %w", name, err)
			}
			dr.logger.Success("    + Created device bay '%s'", name)
		}
	}

	return nil
}

// reconcileFrontPorts reconciles device front ports
func (dr *DeviceReconciler) reconcileFrontPorts(deviceID int, device *models.DeviceConfig) error {
	if len(device.FrontPorts) == 0 {
		return nil
	}

	for i, port := range device.FrontPorts {
		dr.logger.Debug("    Front Port %d/%d: %s", i+1, len(device.FrontPorts), port.Name)

		// Find rear port ID
		rearPorts, err := dr.client.Filter("dcim", "rear-ports", map[string]interface{}{
			"device_id": deviceID,
			"name":      port.RearPort,
		})
		if err != nil {
			return fmt.Errorf("failed to find rear port %s: %w", port.RearPort, err)
		}

		if len(rearPorts) == 0 {
			dr.logger.Warning("      Rear port %s not found, skipping front port", port.RearPort)
			// A declared front port was skipped; do not let prune treat the
			// existing one (if any) as an orphan.
			dr.client.MarkReconcileIncomplete("dcim", "front-ports")
			continue
		}

		rearPortID := utils.GetIDFromObject(rearPorts[0])

		payload := map[string]interface{}{
			"device": deviceID,
			"name":   port.Name,
		}
		setFrontPortTermination(dr.client, payload, rearPortID, defaultPosition(port.RearPortPosition))

		// Only include type if not empty (NetBox rejects empty string). A
		// template port leaves it out; the template supplies it, so the port
		// can be created again should it ever be missing.
		if port.Type != "" {
			payload["type"] = port.Type
		} else if t := dr.templateType(device, "front-ports", port.Name); t != "" {
			payload["type"] = t
		}
		if port.Label != "" {
			payload["label"] = port.Label
		}
		if port.Description != "" {
			payload["description"] = port.Description
		}

		lookup := map[string]interface{}{
			"device_id": deviceID,
			"name":      port.Name,
		}

		setTags(dr.client, payload, port.Tags, "front port", device.Name+" "+port.Name)
		portObj, err := dr.client.Apply("dcim", "front-ports", lookup, payload)
		if err != nil {
			return fmt.Errorf("failed to apply front port %s: %w", port.Name, err)
		}

		// Queue cable for later reconciliation
		portID := utils.GetIDFromObject(portObj)
		if port.Link != nil && portID > 0 {
			dr.logger.Debug("      Cable: %s → %s[%s]", port.Name, port.Link.PeerDevice, port.Link.PeerPort)
			dr.pendingCables = append(dr.pendingCables, pendingCable{
				sourceDevice: device.Name,
				deviceID:     deviceID,
				subject:      device,
				sourcePort:   port.Name,
				sourceType:   "dcim.frontport",
				sourceID:     portID,
				sourceRole:   device.RoleSlug, // Track device role for port type determination
				link:         port.Link,
			})
		}
	}

	return nil
}

// reconcileRearPorts reconciles device rear ports
func (dr *DeviceReconciler) reconcileRearPorts(deviceID int, device *models.DeviceConfig) error {
	if len(device.RearPorts) == 0 {
		return nil
	}

	for i, port := range device.RearPorts {
		dr.logger.Debug("    Rear Port %d/%d: %s", i+1, len(device.RearPorts), port.Name)

		payload := map[string]interface{}{
			"device": deviceID,
			"name":   port.Name,
		}

		// Only include type if not empty (NetBox rejects empty string); a
		// template port's type comes from the template.
		if port.Type != "" {
			payload["type"] = port.Type
		} else if t := dr.templateType(device, "rear-ports", port.Name); t != "" {
			payload["type"] = t
		}

		if port.Positions > 0 {
			payload["positions"] = port.Positions
		}
		if port.Label != "" {
			payload["label"] = port.Label
		}
		if port.Description != "" {
			payload["description"] = port.Description
		}

		lookup := map[string]interface{}{
			"device_id": deviceID,
			"name":      port.Name,
		}

		setTags(dr.client, payload, port.Tags, "rear port", device.Name+" "+port.Name)
		portObj, err := dr.client.Apply("dcim", "rear-ports", lookup, payload)
		if err != nil {
			return fmt.Errorf("failed to apply rear port %s: %w", port.Name, err)
		}

		// Queue cable for later reconciliation
		portID := utils.GetIDFromObject(portObj)
		if port.Link != nil && portID > 0 {
			dr.logger.Debug("      Cable: %s → %s[%s]", port.Name, port.Link.PeerDevice, port.Link.PeerPort)
			dr.pendingCables = append(dr.pendingCables, pendingCable{
				sourceDevice: device.Name,
				deviceID:     deviceID,
				subject:      device,
				sourcePort:   port.Name,
				sourceType:   "dcim.rearport",
				sourceID:     portID,
				sourceRole:   device.RoleSlug, // Track device role for port type determination
				link:         port.Link,
			})
		}
	}

	return nil
}

// reconcilePendingCables processes all pending cable connections
func (dr *DeviceReconciler) reconcilePendingCables() error {
	// Each pending cable carries its own source port, resolved when the
	// device was reconciled. They used to go through a map keyed by device
	// and port name, where a panel's front port "1" overwrote its rear port
	// "1": the rear port's link was then laid on the front port. Peer ports
	// are looked up per cable by role (findPort): the same name on a panel
	// is a front port from a server and a rear port from another panel.
	// First resolve both ends of every cable, then read the cables of all
	// their devices in bulk, then reconcile: a run that changes nothing
	// reads no cable port by port.
	type resolvedCable struct {
		pc         pendingCable
		aEnd, bEnd *CableEndpoint
	}
	var resolved []resolvedCable
	var deviceIDs []int

	defer dr.client.Recorder().SetSubject(nil)
	for _, pc := range dr.pendingCables {
		dr.client.Recorder().SetSubject(pc.subject)
		sourceKey := fmt.Sprintf("%s::%s", pc.sourceDevice, pc.sourcePort)
		source := portInfo{
			objectType: pc.sourceType,
			objectID:   pc.sourceID,
			deviceID:   pc.deviceID,
			device:     pc.sourceDevice,
			port:       pc.sourcePort,
		}

		// Look up peer port dynamically using role-based logic (NOT from cached lookup)
		// This ensures pp-rack-a-01[2] is found as frontport when source is server,
		// but as rearport when source is patch-panel (for backbone cables)
		peerInfo := dr.findPort(pc.link.PeerDevice, pc.link.PeerPort, pc.sourceRole)
		if peerInfo == nil {
			dr.logger.Warning("Peer port not found: %s::%s (from %s, role=%s)",
				pc.link.PeerDevice, pc.link.PeerPort, sourceKey, pc.sourceRole)
			// A declared cable that was not wired must not look like an
			// orphan to prune: the one it would have claimed may be it.
			dr.client.MarkReconcileIncomplete("dcim", "cables")
			continue
		}

		// Create cable endpoints
		aEnd := &CableEndpoint{
			DeviceName: source.device,
			PortName:   source.port,
			ObjectType: source.objectType,
			ObjectID:   source.objectID,
			DeviceID:   source.deviceID,
		}

		bEnd := &CableEndpoint{
			DeviceName: peerInfo.device,
			PortName:   peerInfo.port,
			ObjectType: peerInfo.objectType,
			ObjectID:   peerInfo.objectID,
			DeviceID:   peerInfo.deviceID,
		}

		resolved = append(resolved, resolvedCable{pc: pc, aEnd: aEnd, bEnd: bEnd})
		deviceIDs = append(deviceIDs, aEnd.DeviceID, bEnd.DeviceID)
	}

	dr.cableReconciler.LoadCables(deviceIDs)

	for _, rc := range resolved {
		dr.client.Recorder().SetSubject(rc.pc.subject)
		if err := dr.cableReconciler.ReconcileCable(rc.aEnd, rc.bEnd, rc.pc.link); err != nil {
			return fmt.Errorf("failed to reconcile cable %s[%s] <-> %s[%s]: %w",
				rc.aEnd.DeviceName, rc.aEnd.PortName, rc.bEnd.DeviceName, rc.bEnd.PortName, err)
		}
	}

	return nil
}

// portInfo stores port information for cable reconciliation
type portInfo struct {
	objectType string
	objectID   int
	deviceID   int
	device     string
	port       string
}

// findPort searches for a port by device and port name, using role-based logic to determine port type
func (dr *DeviceReconciler) findPort(deviceName, portName, sourceRole string) *portInfo {
	// Get device ID using LIVE lookup (not cache)
	// Devices are not loaded into cache, so we must query NetBox directly
	devices, err := dr.client.Filter("dcim", "devices", map[string]interface{}{
		"name": deviceName,
	})
	if err != nil || len(devices) == 0 {
		dr.logger.Debug("    Device %s not found", deviceName)
		return nil
	}

	device := devices[0]
	deviceID := utils.GetIDFromObject(device)
	if deviceID == 0 {
		dr.logger.Debug("    Device %s has invalid ID", deviceName)
		return nil
	}

	// Get peer device role
	peerRole := ""
	if roleMap, ok := device["role"].(map[string]interface{}); ok {
		if slug, ok := roleMap["slug"].(string); ok {
			peerRole = slug
		}
	}

	// Determine port type based on device roles
	isSourcePP := sourceRole == models.PatchPanelRole
	isPeerPP := peerRole == models.PatchPanelRole

	// Debug logging to trace role-based port type selection
	dr.logger.Debug("    findPort(%s, %s, sourceRole=%s): peerRole=%s, isSourcePP=%v, isPeerPP=%v",
		deviceName, portName, sourceRole, peerRole, isSourcePP, isPeerPP)

	// Port selection rules:
	// - Both patch panels: use rearport (backbone cable)
	// - Only peer is patch panel: use frontport (access cable)
	// - Otherwise: use interface (device-to-device)

	if isSourcePP && isPeerPP {
		dr.logger.Debug("    → Searching for REARPORT (both devices are patch-panels)")
		// Patchpanel ↔ Patchpanel = Rear ↔ Rear (Backbone)
		rearPorts, err := dr.client.Filter("dcim", "rear-ports", map[string]interface{}{
			"device_id": deviceID,
			"name":      portName,
		})
		if err == nil && len(rearPorts) > 0 {
			dr.logger.Debug("    ✓ Found rearport ID %d", utils.GetIDFromObject(rearPorts[0]))
			return &portInfo{
				objectType: "dcim.rearport",
				objectID:   utils.GetIDFromObject(rearPorts[0]),
				deviceID:   deviceID,
				device:     deviceName,
				port:       portName,
			}
		}
		dr.logger.Debug("    ✗ Rearport not found (err=%v, count=%d)", err, len(rearPorts))
	} else if isPeerPP {
		dr.logger.Debug("    → Searching for FRONTPORT (only peer is patch-panel)")
		// Device → Patchpanel = FrontPort (Server/Switch Access)
		frontPorts, err := dr.client.Filter("dcim", "front-ports", map[string]interface{}{
			"device_id": deviceID,
			"name":      portName,
		})
		if err == nil && len(frontPorts) > 0 {
			dr.logger.Debug("    ✓ Found frontport ID %d", utils.GetIDFromObject(frontPorts[0]))
			return &portInfo{
				objectType: "dcim.frontport",
				objectID:   utils.GetIDFromObject(frontPorts[0]),
				deviceID:   deviceID,
				device:     deviceName,
				port:       portName,
			}
		}
		dr.logger.Debug("    ✗ Frontport not found (err=%v, count=%d)", err, len(frontPorts))
	} else {
		dr.logger.Debug("    → Searching for INTERFACE (neither device is patch-panel)")
		// Device → Device (Interface)
		interfaces, err := dr.client.Filter("dcim", "interfaces", map[string]interface{}{
			"device_id": deviceID,
			"name":      portName,
		})
		if err == nil && len(interfaces) > 0 {
			dr.logger.Debug("    ✓ Found interface ID %d", utils.GetIDFromObject(interfaces[0]))
			return &portInfo{
				objectType: "dcim.interface",
				objectID:   utils.GetIDFromObject(interfaces[0]),
				deviceID:   deviceID,
				device:     deviceName,
				port:       portName,
			}
		}
		dr.logger.Debug("    ✗ Interface not found (err=%v, count=%d)", err, len(interfaces))
	}

	dr.logger.Warning("    ✗ Port not found with any type (interface/frontport/rearport)")
	return nil
}

// deviceKind names devices in what the match tells the operator.
var deviceKind = matchKind{
	label: "device", app: "dcim", endpoint: "devices",
	placement: func(obj client.Object) string {
		site := nestedRef(obj, "site", "slug")
		if site == "" {
			site = "0"
		}
		return "site " + site
	},
}

// matchDevices pairs every declared device with the NetBox device it is,
// before any device is written (see decide). The key is the name, unique in
// the repository, at whatever site. A device renamed in the GUI or in the
// YAML without rename_from is found by what the YAML declares of its asset
// tag, else serial, else slot (D12); a device whose type, serial or asset
// tag differs is another device. Adopted: an untagged device of the name at
// the declared site, not elsewhere.
func (dr *DeviceReconciler) matchDevices(devices []*models.DeviceConfig) error {
	name := func(d *models.DeviceConfig) string { return d.Name }
	rename := func(d *models.DeviceConfig) string { return d.RenameFrom }
	cache := dr.client.Cache()
	differs := func(obj client.Object, field, declared string) bool {
		have, _ := obj[field].(string)
		return declared != "" && have != "" && have != declared
	}
	in := matchInput[*models.DeviceConfig]{
		record: dr.client, kind: deviceKind, declared: devices, others: dr.outOfScope, list: true, report: dr.reportUndeclared,
		key: name, objectKey: objectName, previous: rename, name: name, renameFrom: rename,
		identities: []identity[*models.DeviceConfig]{
			func(d *models.DeviceConfig) (string, objectTest) {
				if d.AssetTag == "" {
					return "", nil
				}
				return "asset tag " + d.AssetTag, func(obj client.Object) (bool, error) { return obj["asset_tag"] == d.AssetTag, nil }
			},
			func(d *models.DeviceConfig) (string, objectTest) {
				if d.Serial == "" {
					return "", nil
				}
				return "serial " + d.Serial, func(obj client.Object) (bool, error) {
					return obj["serial"] == d.Serial && !differs(obj, "asset_tag", d.AssetTag), nil
				}
			},
			func(d *models.DeviceConfig) (string, objectTest) {
				siteID, _ := cache.GetGlobalID("sites", d.SiteSlug)
				rackID, _ := cache.GetSiteID("racks", siteID, d.RackSlug)
				if d.RackSlug == "" || d.Position <= 0 || d.ParentDevice != "" || siteID == 0 || rackID == 0 {
					return "", nil
				}
				typeID, _ := cache.GetGlobalID("device_types", d.DeviceTypeSlug)
				face := d.EffectiveFace()
				return fmt.Sprintf("slot (rack %s, position %d, %s)", d.RackSlug, d.Position, face), func(obj client.Object) (bool, error) {
					if utils.GetIDFromObject(obj["site"]) != siteID || utils.GetIDFromObject(obj["rack"]) != rackID ||
						objectPosition(obj) != float64(d.Position) || choiceValue(obj["face"]) != face {
						return false, nil
					}
					why := ""
					switch {
					case typeID == 0 || utils.GetIDFromObject(obj["device_type"]) != typeID:
						why = "its device type is not " + d.DeviceTypeSlug
					case differs(obj, "serial", d.Serial):
						why = "its serial is not " + d.Serial
					case differs(obj, "asset_tag", d.AssetTag):
						why = "its asset tag is not " + d.AssetTag
					}
					if why != "" {
						dr.logger.Warning("  ⚠ Device %s: the device %s tagged %s in its slot is not taken for it: %s, so it is another device",
							d.Name, deviceKind.describe([]client.Object{obj}), constants.ManagedTagSlug, why)
					}
					return why == "", nil
				}
			},
		},
		adopt: func(d *models.DeviceConfig) []adoptLookup {
			if siteID, _ := cache.GetGlobalID("sites", d.SiteSlug); siteID != 0 {
				return []adoptLookup{{filter: map[string]interface{}{"name": d.Name, "site_id": siteID}, where: "at site " + d.SiteSlug}}
			}
			return nil
		},
		previousLookup: func(d *models.DeviceConfig) map[string]interface{} {
			if d.RenameFrom != "" && d.RenameFrom != d.Name {
				return map[string]interface{}{"name": d.RenameFrom}
			}
			return nil
		},
		placed: func(d *models.DeviceConfig) string {
			if d.SiteSlug == "" {
				return ""
			}
			return "site " + d.SiteSlug
		},
	}
	res, err := in.decide()
	if err != nil {
		return err
	}
	dr.matched = make(map[*models.DeviceConfig]int, len(devices))
	for i, device := range devices {
		dr.matched[device] = res.ids[i]
	}
	return nil
}

// objectPosition reads a device's rack position as NetBox renders it (a
// decimal, 10.0 or "10.0"); 0 for none.
func objectPosition(obj client.Object) float64 {
	switch v := obj["position"].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err == nil {
			return f
		}
	}
	return 0
}

// choiceValue reads a NetBox choice field, rendered as {"value": ...} or as
// the bare value.
func choiceValue(v interface{}) string {
	if m, ok := v.(map[string]interface{}); ok {
		v = m["value"]
	}
	s, _ := v.(string)
	return s
}
