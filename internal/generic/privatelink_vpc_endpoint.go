package generic

import (
	"encoding/json"
	"maps"
	"strings"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	volcenginePrivateLinkVpcEndpointType = "Volcengine::PrivateLink::VpcEndpoint"

	plVpcEndpointZonesAttr             = "zones"
	plVpcEndpointIPAddressVersionsAttr = "ip_address_versions"
	plVpcEndpointZoneIDAttr            = "zone_id"
	plVpcEndpointSubnetIDAttr          = "subnet_id"
	plVpcEndpointPrivateIPv4Attr       = "private_ip_address"
	plVpcEndpointPrivateIPv6Attr       = "private_ipv_6_address"

	plVpcEndpointCCZones       = "Zones"
	plVpcEndpointCCZoneID      = "ZoneId"
	plVpcEndpointCCSubnetID    = "SubnetId"
	plVpcEndpointCCPrivateIPv4 = "PrivateIpAddress"
	plVpcEndpointCCPrivateIPv6 = "PrivateIpv6Address"
)

type vpcEndpointZoneKey struct {
	zoneID   string
	subnetID string
}

// normalizePrivateLinkVpcEndpointZonesPlan pairs VpcEndpoint zones by their
// composite (zone_id, subnet_id) identity during ModifyPlan. Both Upjet's
// set correlation and Terraform Plugin Framework's SetNestedAttribute attribute
// plan modifiers can otherwise copy prior private_ip_address/private_ipv_6_address
// values across different AZs by slice index when cloud readback order differs
// from configuration order or when a zone is added/replaced.
func normalizePrivateLinkVpcEndpointZonesPlan(config, state, plan tftypes.Value) (tftypes.Value, error) {
	if config.IsNull() || !config.IsKnown() || state.IsNull() || !state.IsKnown() || plan.IsNull() || !plan.IsKnown() {
		return plan, nil
	}
	configZones, ok := privateLinkObjectAttr(config, plVpcEndpointZonesAttr)
	if !ok || configZones.IsNull() || !configZones.IsKnown() {
		return plan, nil
	}
	planZones, ok := privateLinkObjectAttr(plan, plVpcEndpointZonesAttr)
	if !ok || planZones.IsNull() || !planZones.IsKnown() {
		return plan, nil
	}

	var configElements []tftypes.Value
	if err := configZones.As(&configElements); err != nil {
		return plan, err
	}
	if len(configElements) == 0 {
		return plan, nil
	}

	stateZones, hasStateZones := privateLinkObjectAttr(state, plVpcEndpointZonesAttr)
	var stateElements []tftypes.Value
	if hasStateZones && !stateZones.IsNull() && stateZones.IsKnown() {
		if err := stateZones.As(&stateElements); err != nil {
			return plan, err
		}
	}

	stateByKey, stateAmbiguous := indexVpcEndpointZones(stateElements)
	stateBySubnet, stateSubnetAmbiguous := indexVpcEndpointZonesBySubnet(stateElements)
	configKeyCounts := countVpcEndpointZoneKeys(configElements)
	configSubnetCounts := countVpcEndpointZoneSubnets(configElements)
	ipv6AllocationPossible := vpcEndpointIPv6MayBeEnabled(plan) && !vpcEndpointIPv6Enabled(state)

	normalizedElements := make([]tftypes.Value, 0, len(configElements))
	for _, cfgElem := range configElements {
		if cfgElem.IsNull() || !cfgElem.IsKnown() {
			normalizedElements = append(normalizedElements, cfgElem)
			continue
		}
		var cfgObj map[string]tftypes.Value
		if err := cfgElem.As(&cfgObj); err != nil {
			return plan, err
		}
		// Copy the element map so config is never mutated in place.
		elemObj := make(map[string]tftypes.Value, len(cfgObj))
		maps.Copy(elemObj, cfgObj)

		key, hasKey := vpcEndpointZoneKeyFromObject(cfgObj)
		var priorObj map[string]tftypes.Value
		matchedPrior := hasKey && configKeyCounts[key] == 1 && !stateAmbiguous[key]
		if matchedPrior {
			priorObj, matchedPrior = stateByKey[key]
		} else if !hasKey {
			// A Volcengine VPC subnet belongs to one immutable AZ. When config
			// omits zone_id and specifies a unique unchanged subnet_id, match
			// that prior element instead of turning zone_id and IPs unknown.
			cfgZoneID, hasZoneAttr := cfgObj[plVpcEndpointZoneIDAttr]
			subnetID, hasSubnet := vpcEndpointKnownString(cfgObj[plVpcEndpointSubnetIDAttr])
			if hasZoneAttr && cfgZoneID.IsNull() && hasSubnet && subnetID != "" &&
				configSubnetCounts[subnetID] == 1 && !stateSubnetAmbiguous[subnetID] {
				priorObj, matchedPrior = stateBySubnet[subnetID]
			}
		}

		if matchedPrior {
			if cfgZoneID, ok := cfgObj[plVpcEndpointZoneIDAttr]; ok && cfgZoneID.IsNull() {
				if priorZoneID, ok := priorObj[plVpcEndpointZoneIDAttr]; ok && priorZoneID.IsKnown() {
					elemObj[plVpcEndpointZoneIDAttr] = priorZoneID
				} else {
					elemObj[plVpcEndpointZoneIDAttr] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
				}
			}
			if cfgIPv4, ok := cfgObj[plVpcEndpointPrivateIPv4Attr]; ok && cfgIPv4.IsNull() {
				if priorIPv4, ok := priorObj[plVpcEndpointPrivateIPv4Attr]; ok && priorIPv4.IsKnown() {
					elemObj[plVpcEndpointPrivateIPv4Attr] = priorIPv4
				} else {
					elemObj[plVpcEndpointPrivateIPv4Attr] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
				}
			}
			if cfgIPv6, ok := cfgObj[plVpcEndpointPrivateIPv6Attr]; ok && cfgIPv6.IsNull() {
				priorIPv6, hasPriorIPv6 := priorObj[plVpcEndpointPrivateIPv6Attr]
				if ipv6AllocationPossible && (!hasPriorIPv6 || vpcEndpointStringNullOrEmpty(priorIPv6)) {
					elemObj[plVpcEndpointPrivateIPv6Attr] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
				} else if hasPriorIPv6 && priorIPv6.IsKnown() {
					elemObj[plVpcEndpointPrivateIPv6Attr] = priorIPv6
				} else {
					elemObj[plVpcEndpointPrivateIPv6Attr] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
				}
			}
		} else {
			// Unmatched, new, subnet-changed, or ambiguous zone: never inherit
			// computed attributes from another zone by slice index.
			for _, field := range []string{
				plVpcEndpointZoneIDAttr,
				plVpcEndpointSubnetIDAttr,
				plVpcEndpointPrivateIPv4Attr,
				plVpcEndpointPrivateIPv6Attr,
			} {
				if cfgVal, ok := cfgObj[field]; ok && cfgVal.IsNull() {
					elemObj[field] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
				}
			}
		}

		normalizedElements = append(normalizedElements, tftypes.NewValue(cfgElem.Type(), elemObj))
	}

	normalizedZones := tftypes.NewValue(planZones.Type(), normalizedElements)
	if hasStateZones && !stateZones.IsNull() && stateZones.IsKnown() && normalizedZones.Equal(stateZones) {
		return setVpcEndpointRootAttr(plan, plVpcEndpointZonesAttr, stateZones)
	}
	return setVpcEndpointRootAttr(plan, plVpcEndpointZonesAttr, normalizedZones)
}

// suppressPrivateLinkVpcEndpointZones replaces planned Zones with current Zones
// when both describe the exact same unordered set of complete writable zone
// objects (including IPv4/IPv6 addresses). This keeps order-only differences
// out of JSON Patches during legitimate metadata/tag/SG updates without masking
// real zone additions, removals, or explicit IP edits.
func suppressPrivateLinkVpcEndpointZones(current, planned string) (string, string, bool, error) {
	currentDocument := map[string]any{}
	if err := json.Unmarshal([]byte(current), &currentDocument); err != nil {
		return "", "", false, err
	}
	plannedDocument := map[string]any{}
	if err := json.Unmarshal([]byte(planned), &plannedDocument); err != nil {
		return "", "", false, err
	}

	currentZones, okCurrent := currentDocument[plVpcEndpointCCZones].([]any)
	plannedZones, okPlanned := plannedDocument[plVpcEndpointCCZones].([]any)
	if !okCurrent || !okPlanned || len(currentZones) != len(plannedZones) {
		return current, planned, false, nil
	}
	if !vpcEndpointZonesJSONEquivalent(currentZones, plannedZones) {
		return current, planned, false, nil
	}
	if vpcEndpointRawJSONEqual(currentZones, plannedZones) {
		return current, planned, false, nil
	}

	plannedDocument[plVpcEndpointCCZones] = currentDocument[plVpcEndpointCCZones]
	plannedBytes, err := json.Marshal(plannedDocument)
	if err != nil {
		return "", "", false, err
	}
	return current, string(plannedBytes), true, nil
}

func indexVpcEndpointZones(elements []tftypes.Value) (map[vpcEndpointZoneKey]map[string]tftypes.Value, map[vpcEndpointZoneKey]bool) {
	byKey := make(map[vpcEndpointZoneKey]map[string]tftypes.Value, len(elements))
	ambiguous := make(map[vpcEndpointZoneKey]bool)
	for _, elem := range elements {
		if elem.IsNull() || !elem.IsKnown() {
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			continue
		}
		key, ok := vpcEndpointZoneKeyFromObject(obj)
		if !ok {
			continue
		}
		if _, exists := byKey[key]; exists {
			ambiguous[key] = true
			delete(byKey, key)
			continue
		}
		if ambiguous[key] {
			continue
		}
		copied := make(map[string]tftypes.Value, len(obj))
		maps.Copy(copied, obj)
		byKey[key] = copied
	}
	return byKey, ambiguous
}

func countVpcEndpointZoneKeys(elements []tftypes.Value) map[vpcEndpointZoneKey]int {
	counts := make(map[vpcEndpointZoneKey]int, len(elements))
	for _, elem := range elements {
		if elem.IsNull() || !elem.IsKnown() {
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			continue
		}
		if key, ok := vpcEndpointZoneKeyFromObject(obj); ok {
			counts[key]++
		}
	}
	return counts
}

func indexVpcEndpointZonesBySubnet(elements []tftypes.Value) (map[string]map[string]tftypes.Value, map[string]bool) {
	bySubnet := make(map[string]map[string]tftypes.Value, len(elements))
	ambiguous := make(map[string]bool)
	for _, elem := range elements {
		if elem.IsNull() || !elem.IsKnown() {
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			continue
		}
		subnetID, ok := vpcEndpointKnownString(obj[plVpcEndpointSubnetIDAttr])
		if !ok || subnetID == "" {
			continue
		}
		if _, exists := bySubnet[subnetID]; exists {
			ambiguous[subnetID] = true
			delete(bySubnet, subnetID)
			continue
		}
		if ambiguous[subnetID] {
			continue
		}
		copied := make(map[string]tftypes.Value, len(obj))
		maps.Copy(copied, obj)
		bySubnet[subnetID] = copied
	}
	return bySubnet, ambiguous
}

func countVpcEndpointZoneSubnets(elements []tftypes.Value) map[string]int {
	counts := make(map[string]int, len(elements))
	for _, elem := range elements {
		if elem.IsNull() || !elem.IsKnown() {
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			continue
		}
		if subnetID, ok := vpcEndpointKnownString(obj[plVpcEndpointSubnetIDAttr]); ok && subnetID != "" {
			counts[subnetID]++
		}
	}
	return counts
}

func vpcEndpointZoneKeyFromObject(obj map[string]tftypes.Value) (vpcEndpointZoneKey, bool) {
	zoneID, ok := vpcEndpointKnownString(obj[plVpcEndpointZoneIDAttr])
	if !ok || zoneID == "" {
		return vpcEndpointZoneKey{}, false
	}
	subnetID, ok := vpcEndpointKnownString(obj[plVpcEndpointSubnetIDAttr])
	if !ok || subnetID == "" {
		return vpcEndpointZoneKey{}, false
	}
	return vpcEndpointZoneKey{zoneID: zoneID, subnetID: subnetID}, true
}

func vpcEndpointKnownString(v tftypes.Value) (string, bool) {
	if v.Type() == nil || v.IsNull() || !v.IsKnown() {
		return "", false
	}
	var s string
	if err := v.As(&s); err != nil {
		return "", false
	}
	return s, true
}

func vpcEndpointStringNullOrEmpty(v tftypes.Value) bool {
	if v.Type() == nil || v.IsNull() {
		return true
	}
	if !v.IsKnown() {
		return false
	}
	var s string
	if err := v.As(&s); err != nil {
		return false
	}
	return s == ""
}

func vpcEndpointIPv6Enabled(root tftypes.Value) bool {
	versions, ok := privateLinkObjectAttr(root, plVpcEndpointIPAddressVersionsAttr)
	if !ok || versions.IsNull() || !versions.IsKnown() {
		return false
	}
	var items []tftypes.Value
	if err := versions.As(&items); err != nil {
		return false
	}
	for _, item := range items {
		if s, ok := vpcEndpointKnownString(item); ok && strings.EqualFold(s, "ipv6") {
			return true
		}
	}
	return false
}

// vpcEndpointIPv6MayBeEnabled reports whether planned ip_address_versions
// enables IPv6 or is not yet fully known (so IPv6 could still be enabled at
// apply time without violating Terraform's known-to-unknown planning contract).
func vpcEndpointIPv6MayBeEnabled(root tftypes.Value) bool {
	versions, ok := privateLinkObjectAttr(root, plVpcEndpointIPAddressVersionsAttr)
	if !ok || versions.IsNull() {
		return false
	}
	if !versions.IsKnown() {
		return true
	}
	var items []tftypes.Value
	if err := versions.As(&items); err != nil {
		return false
	}
	for _, item := range items {
		if !item.IsKnown() {
			return true
		}
		if s, ok := vpcEndpointKnownString(item); ok && strings.EqualFold(s, "ipv6") {
			return true
		}
	}
	return false
}

func setVpcEndpointRootAttr(root tftypes.Value, name string, value tftypes.Value) (tftypes.Value, error) {
	var object map[string]tftypes.Value
	if err := root.As(&object); err != nil {
		return root, err
	}
	copied := make(map[string]tftypes.Value, len(object))
	maps.Copy(copied, object)
	copied[name] = value
	return tftypes.NewValue(root.Type(), copied), nil
}

func vpcEndpointZonesJSONEquivalent(left, right []any) bool {
	if len(left) != len(right) {
		return false
	}
	leftByKey, ok := indexVpcEndpointZonesJSON(left)
	if !ok {
		return false
	}
	rightByKey, ok := indexVpcEndpointZonesJSON(right)
	if !ok || len(leftByKey) != len(rightByKey) {
		return false
	}
	for key, leftEncoded := range leftByKey {
		rightEncoded, exists := rightByKey[key]
		if !exists || leftEncoded != rightEncoded {
			return false
		}
	}
	return true
}

func indexVpcEndpointZonesJSON(items []any) (map[vpcEndpointZoneKey]string, bool) {
	indexed := make(map[vpcEndpointZoneKey]string, len(items))
	for _, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, false
		}
		zoneID, ok := m[plVpcEndpointCCZoneID].(string)
		if !ok || zoneID == "" {
			return nil, false
		}
		subnetID, ok := m[plVpcEndpointCCSubnetID].(string)
		if !ok || subnetID == "" {
			return nil, false
		}
		key := vpcEndpointZoneKey{zoneID: zoneID, subnetID: subnetID}
		if _, exists := indexed[key]; exists {
			return nil, false
		}
		normalized := make(map[string]any, len(m))
		for k, v := range m {
			if v == nil {
				continue
			}
			normalized[k] = v
		}
		encoded, err := json.Marshal(normalized)
		if err != nil {
			return nil, false
		}
		indexed[key] = string(encoded)
	}
	return indexed, true
}

func vpcEndpointRawJSONEqual(left, right any) bool {
	leftBytes, err := json.Marshal(left)
	if err != nil {
		return false
	}
	rightBytes, err := json.Marshal(right)
	if err != nil {
		return false
	}
	return string(leftBytes) == string(rightBytes)
}
