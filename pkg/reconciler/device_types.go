// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// DeviceTypeReconciler handles device type and module type reconciliation
type DeviceTypeReconciler struct {
	client *client.NetBoxClient
	logger *utils.Logger
}

// NewDeviceTypeReconciler creates a new device type reconciler
func NewDeviceTypeReconciler(c *client.NetBoxClient) *DeviceTypeReconciler {
	return &DeviceTypeReconciler{
		client: c,
		logger: c.Logger(),
	}
}

// templateOwner identifies what a component template belongs to. NetBox hangs
// the same template endpoints off either a device type or a module type,
// differing only in which owner field carries the ID.
type templateOwner struct {
	field  string // payload key:  "device_type" or "module_type"
	filter string // lookup key:   "device_type_id" or "module_type_id"
	id     int
}

func deviceTypeOwner(id int) templateOwner {
	return templateOwner{field: "device_type", filter: "device_type_id", id: id}
}

func moduleTypeOwner(id int) templateOwner {
	return templateOwner{field: "module_type", filter: "module_type_id", id: id}
}

// payload seeds a component template payload with its owner.
func (o templateOwner) payload(name string) map[string]interface{} {
	return map[string]interface{}{o.field: o.id, "name": name}
}

// lookup builds the filter that finds an existing template by name.
func (o templateOwner) lookup(name string) map[string]interface{} {
	return map[string]interface{}{o.filter: o.id, "name": name}
}

// reconcileComponentTemplates applies every component template a device type
// or module type declares, in the order NetBox's own references require: rear
// ports before the front ports that terminate on them, and power ports before
// the outlets they feed.
func (dtr *DeviceTypeReconciler) reconcileComponentTemplates(owner templateOwner, c componentTemplates, label string) error {
	dtr.preloadTemplates(owner, c)

	if err := dtr.reconcileRearPortTemplates(owner, c.RearPorts); err != nil {
		return fmt.Errorf("failed to reconcile rear port templates for %s: %w", label, err)
	}
	if err := dtr.reconcileFrontPortTemplates(owner, c.FrontPorts); err != nil {
		return fmt.Errorf("failed to reconcile front port templates for %s: %w", label, err)
	}
	if err := dtr.reconcileInterfaceTemplates(owner, c.Interfaces); err != nil {
		return fmt.Errorf("failed to reconcile interface templates for %s: %w", label, err)
	}
	if err := dtr.reconcileConsolePortTemplates(owner, "console-port-templates", c.ConsolePorts); err != nil {
		return fmt.Errorf("failed to reconcile console port templates for %s: %w", label, err)
	}
	if err := dtr.reconcileConsolePortTemplates(owner, "console-server-port-templates", c.ConsoleServerPorts); err != nil {
		return fmt.Errorf("failed to reconcile console server port templates for %s: %w", label, err)
	}
	if err := dtr.reconcilePowerPortTemplates(owner, c.PowerPorts); err != nil {
		return fmt.Errorf("failed to reconcile power port templates for %s: %w", label, err)
	}
	if err := dtr.reconcilePowerOutletTemplates(owner, c.PowerOutlets); err != nil {
		return fmt.Errorf("failed to reconcile power outlet templates for %s: %w", label, err)
	}
	if err := dtr.reconcileModuleBayTemplates(owner, c.ModuleBays); err != nil {
		return fmt.Errorf("failed to reconcile module bay templates for %s: %w", label, err)
	}
	return nil
}

// preloadTemplates snapshots the owner's templates on every endpoint the
// declaration uses, so each template is not its own lookup request. Front
// ports resolve rear ports, and outlets power ports, through the same
// snapshots.
func (dtr *DeviceTypeReconciler) preloadTemplates(owner templateOwner, c componentTemplates) {
	loadComponents(dtr.client, "dcim", owner.filter, []int{owner.id}, templateEndpoints(c)...)
}

// templateEndpoints are the template kinds a declaration uses.
func templateEndpoints(c componentTemplates) []string {
	var endpoints []string
	add := func(endpoint string, n int) {
		if n > 0 {
			endpoints = append(endpoints, endpoint)
		}
	}
	add("rear-port-templates", len(c.RearPorts)+len(c.FrontPorts))
	add("front-port-templates", len(c.FrontPorts))
	add("interface-templates", len(c.Interfaces))
	add("console-port-templates", len(c.ConsolePorts))
	add("console-server-port-templates", len(c.ConsoleServerPorts))
	add("power-port-templates", len(c.PowerPorts)+len(c.PowerOutlets))
	add("power-outlet-templates", len(c.PowerOutlets))
	add("module-bay-templates", len(c.ModuleBays))
	return endpoints
}

// moduleTypeTemplates and deviceTypeTemplates: a type's templates.
func moduleTypeTemplates(mt *models.ModuleType) componentTemplates {
	return componentTemplates{Interfaces: mt.Interfaces, FrontPorts: mt.FrontPorts, RearPorts: mt.RearPorts,
		ConsolePorts: mt.ConsolePorts, ConsoleServerPorts: mt.ConsoleServerPorts, PowerPorts: mt.PowerPorts,
		PowerOutlets: mt.PowerOutlets, ModuleBays: mt.ModuleBays}
}

func deviceTypeTemplates(dt *models.DeviceType) componentTemplates {
	return componentTemplates{Interfaces: dt.Interfaces, FrontPorts: dt.FrontPorts, RearPorts: dt.RearPorts,
		ConsolePorts: dt.ConsolePorts, ConsoleServerPorts: dt.ConsoleServerPorts, PowerPorts: dt.PowerPorts,
		PowerOutlets: dt.PowerOutlets, ModuleBays: dt.ModuleBays}
}

// componentTemplates is the set of templates shared by device types and module
// types. Device bays are absent: NetBox only allows them on a device type.
type componentTemplates struct {
	Interfaces         []models.InterfaceTemplate
	FrontPorts         []models.PortTemplate
	RearPorts          []models.PortTemplate
	ConsolePorts       []models.ConsolePortTemplate
	ConsoleServerPorts []models.ConsolePortTemplate
	PowerPorts         []models.PowerPortTemplate
	PowerOutlets       []models.PowerOutletTemplate
	ModuleBays         []models.ModuleBayTemplate
}

// ambiguousModuleTypeSlugs returns the slugs that more than one manufacturer
// claims. NetBox identifies a module type by manufacturer and model together
// and gives it no slug of its own, so two vendors may legitimately ship the
// same model name — but the reference cache is a flat map, and registering
// both under the bare slug would let a module's `module_type` silently resolve to
// whichever happened to be reconciled last. Those slugs are registered only in
// their manufacturer-qualified form instead, so an ambiguous reference fails
// loudly rather than installing the wrong module.
func ambiguousModuleTypeSlugs(moduleTypes []*models.ModuleType) map[string][]string {
	owners := make(map[string]map[string]bool, len(moduleTypes))
	for _, mt := range moduleTypes {
		if owners[mt.Slug] == nil {
			owners[mt.Slug] = make(map[string]bool, 1)
		}
		owners[mt.Slug][mt.Manufacturer] = true
	}

	ambiguous := make(map[string][]string)
	for slug, manufacturers := range owners {
		if len(manufacturers) < 2 {
			continue
		}
		qualified := make([]string, 0, len(manufacturers))
		for mfg := range manufacturers {
			qualified = append(qualified, qualifiedModuleTypeSlug(mfg, slug))
		}
		sort.Strings(qualified)
		ambiguous[slug] = qualified
	}
	return ambiguous
}

// qualifiedModuleTypeSlug is the manufacturer-scoped cache key for a module
// type, and the form a module's `module_type` accepts to disambiguate.
func qualifiedModuleTypeSlug(manufacturer, slug string) string {
	return utils.Slugify(manufacturer) + "/" + slug
}

// ReconcileModuleTypes reconciles module type definitions
func (dtr *DeviceTypeReconciler) ReconcileModuleTypes(moduleTypes []*models.ModuleType) error {
	dtr.logger.Info("Reconciling %d module types...", len(moduleTypes))

	ambiguous := ambiguousModuleTypeSlugs(moduleTypes)
	for slug, qualified := range ambiguous {
		dtr.logger.Warning(
			"Module type slug %q is claimed by %d manufacturers; reference these by their qualified slug (%s), a bare %q will not resolve",
			slug, len(qualified), strings.Join(qualified, ", "), slug)
	}
	// A previous run left these module types in NetBox, so the cache loaded at
	// startup already holds the colliding bare keys — indexed by the raw model
	// string, not the slug. Drop both, or the warning above would be advice the
	// tool itself does not follow.
	for _, mt := range moduleTypes {
		if _, clash := ambiguous[mt.Slug]; clash {
			dtr.client.Cache().Unregister("module_types", mt.Slug, mt.Model)
		}
	}

	// The templates of the module types NetBox holds are listed together, a
	// chunk of types per request; one created in this run on its own.
	var ids []int
	var endpoints [][]string
	for _, mt := range moduleTypes {
		key := utils.Slugify(mt.Manufacturer) + "/" + utils.Slugify(mt.Model)
		if id, ok := dtr.client.Cache().GetGlobalID("module_types", key); ok {
			ids, endpoints = append(ids, id), append(endpoints, templateEndpoints(moduleTypeTemplates(mt)))
		}
	}
	loadParents(dtr.client, "dcim", "module_type_id", ids, endpoints)

	// Everything recorded for a type (its templates) is recorded for it.
	defer dtr.client.Recorder().SetSubject(nil)
	for _, mt := range moduleTypes {
		dtr.client.Recorder().SetSubject(mt)
		mfgID, err := ensureManufacturer(dtr.client, mt.Manufacturer)
		if err != nil {
			return err
		}

		// NetBox module types are identified by manufacturer + model and have no
		// `slug` field of their own; sending one is silently dropped by the API
		// and would otherwise show up as a phantom diff on every run. The slug is
		// still used locally as the lookup/cache key.
		payload := map[string]interface{}{
			"model":        mt.Model,
			"manufacturer": mfgID,
		}

		if mt.Description != "" {
			payload["description"] = mt.Description
		}
		if mt.PartNumber != "" {
			payload["part_number"] = mt.PartNumber
		}
		if mt.Airflow != "" {
			payload["airflow"] = mt.Airflow
		}
		if mt.Comments != "" {
			payload["comments"] = mt.Comments
		}
		// NetBox rejects a weight without its unit, so only send the pair.
		switch {
		case mt.Weight != 0 && mt.WeightUnit != "":
			payload["weight"] = mt.Weight
			payload["weight_unit"] = mt.WeightUnit
		case mt.Weight != 0:
			dtr.logger.Warning("Module type %s declares weight %v without weight_unit; not setting a weight", mt.Model, mt.Weight)
		case mt.WeightUnit != "":
			dtr.logger.Warning("Module type %s declares weight_unit %q without a weight; not setting a weight", mt.Model, mt.WeightUnit)
		}

		// Match on the real NetBox identity for a module type (manufacturer +
		// model); there is no slug to filter on.
		lookup := map[string]interface{}{"model": mt.Model}
		if mfgID != 0 {
			lookup["manufacturer_id"] = mfgID
		}
		// mfgID is 0 only in --dry-run, when the manufacturer itself is still
		// just planned. NetBox rejects manufacturer_id=0 as an invalid choice,
		// which used to abort the very first dry-run against an empty NetBox;
		// matching on model alone is enough to plan against.

		// Register so the device phase can resolve a module type created this
		// run. The qualified key is always available; the bare slug and model
		// are withheld when another manufacturer claims the same name, so that
		// an ambiguous reference reports "not found" instead of resolving to an
		// arbitrary vendor's module.
		identifiers := []string{qualifiedModuleTypeSlug(mt.Manufacturer, mt.Slug)}
		if _, clash := ambiguous[mt.Slug]; !clash {
			identifiers = append(identifiers, mt.Slug, mt.Model)
		}
		mtID, err := ensure(dtr.client, "dcim", "module-types", ensureSpec{
			subject:     mt,
			kind:        "module type",
			name:        mt.Model,
			lookup:      lookup,
			renameField: "model",
			renameFrom:  nonEmpty(mt.RenameFrom),
			payload:     payload,
			tags:        mt.Tags,
			register: func(id int) {
				dtr.client.Cache().Register("module_types", id, identifiers...)
			},
		})
		if err != nil {
			return err
		}
		if mtID == 0 {
			// --dry-run: nothing was written, so there is no owner to hang the
			// component templates off yet.
			continue
		}

		// A module type carries the same components as a device type. Their
		// names may contain the literal "{module}" placeholder, which NetBox
		// substitutes with the bay position when the module is installed, so
		// they are sent through unchanged.
		if err := dtr.reconcileComponentTemplates(moduleTypeOwner(mtID), moduleTypeTemplates(mt), mt.Model); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileDeviceTypes reconciles device type definitions
func (dtr *DeviceTypeReconciler) ReconcileDeviceTypes(deviceTypes []*models.DeviceType) error {
	dtr.logger.Info("Reconciling %d device types...", len(deviceTypes))

	// Everything recorded for a type (its templates) is recorded for it.
	defer dtr.client.Recorder().SetSubject(nil)
	if err := declaredOnce(dtr.client, "device type", len(deviceTypes), func(i int) string { return deviceTypes[i].Slug },
		func(i int) string { return renamedSlug(deviceTypes[i].RenameFrom) }, func(i int) any { return deviceTypes[i] }); err != nil {
		return err
	}
	declared := declaredKeys{}
	// The templates of the device types NetBox holds are listed together, a
	// chunk of types per request; one created in this run on its own.
	var ids []int
	var endpoints [][]string
	for _, dt := range deviceTypes {
		declared.add(dt.Model, dt.Slug, renamedSlug(dt.RenameFrom))
		if id, ok := dtr.client.Cache().GetGlobalID("device_types", dt.Slug); ok {
			e := templateEndpoints(deviceTypeTemplates(dt))
			if len(dt.DeviceBays) > 0 {
				e = append(e, "device-bay-templates")
			}
			ids, endpoints = append(ids, id), append(endpoints, e)
		}
	}
	loadParents(dtr.client, "dcim", "device_type_id", ids, endpoints)
	for _, dt := range deviceTypes {
		dtr.client.Recorder().SetSubject(dt)
		mfgID, err := ensureManufacturer(dtr.client, dt.Manufacturer)
		if err != nil {
			return err
		}

		payload := map[string]interface{}{
			"model":         dt.Model,
			"slug":          dt.Slug,
			"manufacturer":  mfgID,
			"u_height":      dt.UHeight,
			"is_full_depth": dt.IsFullDepth,
		}

		if dt.SubdeviceRole != "" {
			payload["subdevice_role"] = dt.SubdeviceRole
		}
		if dt.PartNumber != "" {
			payload["part_number"] = dt.PartNumber
		}
		if dt.Airflow != "" {
			payload["airflow"] = dt.Airflow
		}
		if dt.Description != "" {
			payload["description"] = dt.Description
		}
		if dt.Comments != "" {
			payload["comments"] = dt.Comments
		}
		// NetBox rejects a weight without its unit, so only send the pair —
		// but say so rather than dropping a declared value in silence.
		switch {
		case dt.Weight != 0 && dt.WeightUnit != "":
			payload["weight"] = dt.Weight
			payload["weight_unit"] = dt.WeightUnit
		case dt.Weight != 0:
			dtr.logger.Warning("Device type %s declares weight %v without weight_unit; not setting a weight", dt.Slug, dt.Weight)
		case dt.WeightUnit != "":
			dtr.logger.Warning("Device type %s declares weight_unit %q without a weight; not setting a weight", dt.Slug, dt.WeightUnit)
		}

		dtID, err := ensure(dtr.client, "dcim", "device-types", ensureSpec{
			subject:     dt,
			kind:        "device type",
			name:        dt.Model,
			lookup:      map[string]interface{}{"slug": dt.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(dt.RenameFrom),
			// NetBox keeps manufacturer + model unique as well.
			secondary: &secondaryKey{
				lookup:    map[string]interface{}{"manufacturer_id": mfgID, "model": dt.Model},
				what:      fmt.Sprintf("manufacturer and model %q", dt.Model),
				claimedBy: declared.claimedByOther(dt.Slug, objectSlug),
			},
			payload: payload,
			tags:    dt.Tags,
			// Register before the dry-run short-circuit below so the device
			// phase can resolve a device type added in this same run (id is 0
			// in --dry-run; the key's presence is what lets a dependent device
			// validate).
			register: func(id int) {
				dtr.client.Cache().Register("device_types", id, dt.Slug, dt.Model)
			},
		})
		if err != nil {
			return err
		}
		if dtID == 0 {
			continue
		}

		owner := deviceTypeOwner(dtID)
		if err := dtr.reconcileComponentTemplates(owner, deviceTypeTemplates(dt), dt.Model); err != nil {
			return err
		}

		if len(dt.DeviceBays) > 0 {
			loadComponents(dtr.client, "dcim", owner.filter, []int{owner.id}, "device-bay-templates")
		}
		if err = dtr.reconcileDeviceBayTemplates(owner, dt.DeviceBays); err != nil {
			return fmt.Errorf("failed to reconcile device bay templates for %s: %w", dt.Model, err)
		}
	}

	return nil
}

// reconcileInterfaceTemplates reconciles interface templates for a device type
func (dtr *DeviceTypeReconciler) reconcileInterfaceTemplates(owner templateOwner, templates []models.InterfaceTemplate) error {
	for _, tmpl := range templates {
		payload := owner.payload(tmpl.Name)
		payload["type"] = tmpl.Type
		payload["mgmt_only"] = tmpl.MgmtOnly
		setIfPresent(payload, map[string]string{
			"label": tmpl.Label, "description": tmpl.Description,
			"poe_mode": tmpl.PoEMode, "poe_type": tmpl.PoEType, "rf_role": tmpl.RFRole,
		})
		// NetBox defaults enabled to true, so only send an explicit choice.
		if tmpl.Enabled != nil {
			payload["enabled"] = *tmpl.Enabled
		}

		lookup := owner.lookup(tmpl.Name)

		// Remove tags from templates (they don't support tags)
		delete(payload, "tags")

		_, err := dtr.client.Apply("dcim", "interface-templates", lookup, payload)
		if err != nil {
			return fmt.Errorf("failed to reconcile interface template %s: %w", tmpl.Name, err)
		}
	}

	return nil
}

// reconcileFrontPortTemplates reconciles front port templates
func (dtr *DeviceTypeReconciler) reconcileFrontPortTemplates(owner templateOwner, templates []models.PortTemplate) error {
	// First, we need rear ports to exist
	for _, tmpl := range templates {
		payload := owner.payload(tmpl.Name)
		payload["type"] = tmpl.Type
		setIfPresent(payload, map[string]string{
			"label": tmpl.Label, "description": tmpl.Description, "color": tmpl.Color,
		})

		if tmpl.RearPort != "" {
			// Find rear port
			rearPorts, err := dtr.client.Filter("dcim", "rear-port-templates", owner.lookup(tmpl.RearPort))
			if err == nil && len(rearPorts) > 0 {
				// A multi-position rear port (e.g. an MPO trunk broken out to
				// several front ports) needs the specific position; single
				// position panels leave it unset and get 1.
				setFrontPortTermination(dtr.client, payload,
					utils.GetIDFromObject(rearPorts[0]), defaultPosition(tmpl.RearPortPosition))
			}
		}

		lookup := owner.lookup(tmpl.Name)

		delete(payload, "tags")

		_, err := dtr.client.Apply("dcim", "front-port-templates", lookup, payload)
		if err != nil {
			return fmt.Errorf("failed to reconcile front port template %s: %w", tmpl.Name, err)
		}
	}

	return nil
}

// reconcileRearPortTemplates reconciles rear port templates
func (dtr *DeviceTypeReconciler) reconcileRearPortTemplates(owner templateOwner, templates []models.PortTemplate) error {
	for _, tmpl := range templates {
		payload := owner.payload(tmpl.Name)
		payload["type"] = tmpl.Type
		payload["positions"] = defaultPosition(tmpl.Positions)
		setIfPresent(payload, map[string]string{
			"label": tmpl.Label, "description": tmpl.Description, "color": tmpl.Color,
		})

		lookup := owner.lookup(tmpl.Name)

		delete(payload, "tags")

		_, err := dtr.client.Apply("dcim", "rear-port-templates", lookup, payload)
		if err != nil {
			return fmt.Errorf("failed to reconcile rear port template %s: %w", tmpl.Name, err)
		}
	}

	return nil
}

// setFrontPortTermination writes a front port's rear-port termination in the
// shape the connected NetBox expects. NetBox 4.5 replaced the singular
// rear_port/rear_port_position fields with a rear_ports list of mappings, and
// accepts the old fields silently rather than rejecting them — so sending the
// wrong shape leaves the port created but unwired, and re-PATCHed forever.
func setFrontPortTermination(c *client.NetBoxClient, payload map[string]interface{}, rearPortID, rearPortPosition int) {
	if c.UsesPortMappings() {
		payload["positions"] = 1
		payload["rear_ports"] = []interface{}{
			map[string]interface{}{
				"position":           1,
				"rear_port":          rearPortID,
				"rear_port_position": rearPortPosition,
			},
		}
		return
	}
	payload["rear_port"] = rearPortID
	payload["rear_port_position"] = rearPortPosition
}

// setIfPresent copies the non-empty optional fields shared by every component
// template onto a payload.
func setIfPresent(payload map[string]interface{}, fields map[string]string) {
	for key, value := range fields {
		if value != "" {
			payload[key] = value
		}
	}
}

// defaultPosition maps an unset (zero) position to NetBox's default of 1.
func defaultPosition(p int) int {
	if p <= 0 {
		return 1
	}
	return p
}

// reconcileConsolePortTemplates reconciles console port or console server port
// templates, which share an identical payload shape and differ only by
// endpoint.
func (dtr *DeviceTypeReconciler) reconcileConsolePortTemplates(owner templateOwner, endpoint string, templates []models.ConsolePortTemplate) error {
	for _, tmpl := range templates {
		payload := owner.payload(tmpl.Name)
		if tmpl.Type != "" {
			payload["type"] = tmpl.Type
		}
		setIfPresent(payload, map[string]string{"label": tmpl.Label, "description": tmpl.Description})

		lookup := owner.lookup(tmpl.Name)

		if _, err := dtr.client.Apply("dcim", endpoint, lookup, payload); err != nil {
			return fmt.Errorf("failed to reconcile %s %s: %w", endpoint, tmpl.Name, err)
		}
	}

	return nil
}

// reconcilePowerPortTemplates reconciles power port (inlet) templates.
func (dtr *DeviceTypeReconciler) reconcilePowerPortTemplates(owner templateOwner, templates []models.PowerPortTemplate) error {
	for _, tmpl := range templates {
		payload := owner.payload(tmpl.Name)
		if tmpl.Type != "" {
			payload["type"] = tmpl.Type
		}
		setIfPresent(payload, map[string]string{"label": tmpl.Label, "description": tmpl.Description})
		if tmpl.MaximumDraw > 0 {
			payload["maximum_draw"] = tmpl.MaximumDraw
		}
		if tmpl.AllocatedDraw > 0 {
			payload["allocated_draw"] = tmpl.AllocatedDraw
		}

		lookup := owner.lookup(tmpl.Name)

		if _, err := dtr.client.Apply("dcim", "power-port-templates", lookup, payload); err != nil {
			return fmt.Errorf("failed to reconcile power port template %s: %w", tmpl.Name, err)
		}
	}

	return nil
}

// reconcilePowerOutletTemplates reconciles power outlet templates. An outlet
// may name the power port template that feeds it; that port is resolved by
// name on the same device type, so power ports must be reconciled first.
func (dtr *DeviceTypeReconciler) reconcilePowerOutletTemplates(owner templateOwner, templates []models.PowerOutletTemplate) error {
	for _, tmpl := range templates {
		payload := owner.payload(tmpl.Name)
		if tmpl.Type != "" {
			payload["type"] = tmpl.Type
		}
		setIfPresent(payload, map[string]string{
			"label": tmpl.Label, "description": tmpl.Description, "feed_leg": tmpl.FeedLeg,
		})

		if tmpl.PowerPort != "" {
			powerPorts, err := dtr.client.Filter("dcim", "power-port-templates", owner.lookup(tmpl.PowerPort))
			if err != nil {
				return fmt.Errorf("failed to look up power port %s for outlet %s: %w", tmpl.PowerPort, tmpl.Name, err)
			}
			if len(powerPorts) > 0 {
				payload["power_port"] = utils.GetIDFromObject(powerPorts[0])
			} else {
				dtr.logger.Warning("Power outlet %s references unknown power port %s; leaving it unfed", tmpl.Name, tmpl.PowerPort)
			}
		}

		lookup := owner.lookup(tmpl.Name)

		if _, err := dtr.client.Apply("dcim", "power-outlet-templates", lookup, payload); err != nil {
			return fmt.Errorf("failed to reconcile power outlet template %s: %w", tmpl.Name, err)
		}
	}

	return nil
}

// reconcileModuleBayTemplates reconciles module bay templates
func (dtr *DeviceTypeReconciler) reconcileModuleBayTemplates(owner templateOwner, templates []models.ModuleBayTemplate) error {
	for _, tmpl := range templates {
		payload := owner.payload(tmpl.Name)

		if tmpl.Label != "" {
			payload["label"] = tmpl.Label
		}
		if tmpl.Description != "" {
			payload["description"] = tmpl.Description
		}
		if tmpl.Position != "" {
			payload["position"] = tmpl.Position
		}

		lookup := owner.lookup(tmpl.Name)

		delete(payload, "tags")

		_, err := dtr.client.Apply("dcim", "module-bay-templates", lookup, payload)
		if err != nil {
			return fmt.Errorf("failed to reconcile module bay template %s: %w", tmpl.Name, err)
		}
	}

	return nil
}

// reconcileDeviceBayTemplates reconciles device bay templates
// Device bays exist only on device types; NetBox rejects module_type here.
func (dtr *DeviceTypeReconciler) reconcileDeviceBayTemplates(owner templateOwner, templates []models.DeviceBayTemplate) error {
	for _, tmpl := range templates {
		payload := owner.payload(tmpl.Name)

		if tmpl.Label != "" {
			payload["label"] = tmpl.Label
		}
		if tmpl.Description != "" {
			payload["description"] = tmpl.Description
		}

		lookup := owner.lookup(tmpl.Name)

		delete(payload, "tags")

		_, err := dtr.client.Apply("dcim", "device-bay-templates", lookup, payload)
		if err != nil {
			return fmt.Errorf("failed to reconcile device bay template %s: %w", tmpl.Name, err)
		}
	}

	return nil
}
