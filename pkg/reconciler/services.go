// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"net/netip"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// serviceParent is the device or VM a service belongs to.
type serviceParent struct {
	// objectType is the content type, "dcim.device" or
	// "virtualization.virtualmachine"; legacyField is the field older
	// NetBox releases take instead, "device" or "virtual_machine".
	objectType, legacyField string
	id                      int
	name                    string
	// addresses are the object's declared interface addresses, which a
	// service's ip_addresses must name.
	addresses []*models.IPConfig
}

func deviceServiceParent(id int, d *models.DeviceConfig) serviceParent {
	p := serviceParent{objectType: "dcim.device", legacyField: "device", id: id, name: d.Name}
	for _, iface := range d.Interfaces {
		p.addresses = append(p.addresses, iface.Addresses()...)
	}
	return p
}

func vmServiceParent(id int, vm *models.VMConfig) serviceParent {
	p := serviceParent{objectType: "virtualization.virtualmachine", legacyField: "virtual_machine", id: id, name: vm.Name}
	for _, iface := range vm.Interfaces {
		p.addresses = append(p.addresses, iface.Addresses()...)
	}
	return p
}

// reconcileServices applies an object's services after its interfaces and
// addresses, so the addresses a service names exist. A service is found by
// its name on its parent.
func reconcileServices(c *client.NetBoxClient, parent serviceParent, services []models.ServiceConfig) error {
	if len(services) == 0 {
		return nil
	}
	if parent.id == 0 {
		// A device or VM only planned in --dry-run has no ID to hang the
		// services off; the apply creates them.
		c.Logger().Info("%d service(s) of %s are created once it exists", len(services), parent.name)
		return nil
	}
	for _, s := range services {
		payload := map[string]interface{}{
			"name":     s.Name,
			"protocol": s.Protocol,
			"ports":    s.Ports,
		}
		lookup := map[string]interface{}{"name": s.Name}
		if c.UsesServiceParent() {
			payload["parent_object_type"] = parent.objectType
			payload["parent_object_id"] = parent.id
			lookup["parent_object_type"] = parent.objectType
			lookup["parent_object_id"] = parent.id
		} else {
			payload[parent.legacyField] = parent.id
			lookup[parent.legacyField+"_id"] = parent.id
		}
		if s.Description != "" {
			payload["description"] = s.Description
		}
		ids, ok := serviceAddressIDs(c, parent, s)
		if !ok {
			c.MarkReconcileIncomplete("ipam", "services")
			continue
		}
		payload["ipaddresses"] = ids

		if _, err := ensure(c, "ipam", "services", ensureSpec{
			kind: "service", name: parent.name + " " + s.Name,
			lookup: lookup, payload: payload, tags: s.Tags,
		}); err != nil {
			return err
		}
	}
	return nil
}

// serviceAddressIDs resolves the addresses a service listens on. Each must
// be one the parent declares; it is looked up in its VRF.
func serviceAddressIDs(c *client.NetBoxClient, parent serviceParent, s models.ServiceConfig) ([]int, bool) {
	ids := []int{}
	for _, want := range s.IPAddresses {
		declared := declaredAddress(parent.addresses, want)
		if declared == nil {
			c.Logger().Warning("Service %s of %s names address %s, which %s does not declare; skipping the service",
				s.Name, parent.name, want, parent.name)
			return nil, false
		}
		filter := map[string]interface{}{"address": declared.Address}
		if declared.VRF != "" {
			if vrfID, ok := c.Cache().GetGlobalID("vrfs", declared.VRF); ok && vrfID != 0 {
				filter["vrf_id"] = vrfID
			}
		}
		found, err := c.Filter("ipam", "ip-addresses", filter)
		if err != nil || len(found) == 0 {
			c.Logger().Warning("Address %s of service %s on %s is not in NetBox yet; skipping the service", want, s.Name, parent.name)
			return nil, false
		}
		// The filter can match the address in more than one routing table
		// (an address declared without a VRF is not scoped). Taking the first
		// would bind the service to whichever NetBox lists first.
		if len(found) > 1 {
			c.Logger().Warning("Address %s of service %s on %s exists %d times in NetBox (in different VRFs); declare its vrf so the right one is bound. Skipping the service",
				want, s.Name, parent.name, len(found))
			return nil, false
		}
		ids = append(ids, utils.GetIDFromObject(found[0]))
	}
	return ids, true
}

// declaredAddress finds want ("10.0.0.5/24" or "10.0.0.5") among an object's
// addresses by host address.
func declaredAddress(addrs []*models.IPConfig, want string) *models.IPConfig {
	host := func(s string) string {
		s = strings.TrimSpace(s)
		if p, err := netip.ParsePrefix(s); err == nil {
			return p.Addr().String()
		}
		if a, err := netip.ParseAddr(s); err == nil {
			return a.String()
		}
		return s
	}
	for _, ip := range addrs {
		if host(ip.Address) == host(want) {
			return ip
		}
	}
	return nil
}
