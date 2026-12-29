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

// normalizePrivateLinkVpcEndpointZonesPlan correlates VpcEndpoint zones by
// identity during ModifyPlan using three sequential reservation passes:
//  1. Composite (zone_id, subnet_id) when both are configured and unique.
//  2. Unique subnet_id fallback when zone_id is omitted (null).
//  3. Unique zone_id fallback when subnet_id is omitted (null).
//
// Both Upjet's set correlation and Terraform Plugin Framework's attribute plan
// modifiers can otherwise copy prior private_ip_address/private_ipv_6_address
// values across different AZs by slice index when cloud readback order differs
// from configuration order or when zones are added/replaced.
func normalizePrivateLinkVpcEndpointZonesPlan(config, state, plan tftypes.Value) (tftypes.Value, error) {
	if config.IsNull() || !config.IsKnown() || state.IsNull() || !state.IsKnown() || plan.IsNull() || !plan.IsKnown() {
		return plan, nil
	}
	planZones, ok := privateLinkObjectAttr(plan, plVpcEndpointZonesAttr)
	if !ok || planZones.IsNull() || !planZones.IsKnown() {
		return plan, nil
	}

	ipv6AllocationPossible := vpcEndpointIPv6MayBeEnabled(plan) && !vpcEndpointIPv6Enabled(state)

	configZones, hasConfigZones := privateLinkObjectAttr(config, plVpcEndpointZonesAttr)
	if !hasConfigZones || !configZones.IsKnown() {
		return plan, nil
	}
	// When configuration omits the entire zones collection while enabling IPv6,
	// UseStateForUnknown restores prior zones with empty/null IPv6 addresses;
	// mark those empty/null IPv6 addresses unknown so Cloud Control allocation
	// triggers readback rather than retaining stale "".
	if configZones.IsNull() {
		if !ipv6AllocationPossible {
			return plan, nil
		}
		return markVpcEndpointPlanEmptyIPv6Unknown(plan, planZones)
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

	cfgObjs := make([]map[string]tftypes.Value, len(configElements))
	for i, elem := range configElements {
		if elem.IsNull() || !elem.IsKnown() {
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			return plan, err
		}
		cfgObjs[i] = obj
	}
	stateObjs := make([]map[string]tftypes.Value, len(stateElements))
	for i, elem := range stateElements {
		if elem.IsNull() || !elem.IsKnown() {
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			return plan, err
		}
		stateObjs[i] = obj
	}

	matchedPrior := matchVpcEndpointTFZones(cfgObjs, stateObjs)

	normalizedElements := make([]tftypes.Value, 0, len(configElements))
	for ci, cfgElem := range configElements {
		if cfgElem.IsNull() || !cfgElem.IsKnown() || cfgObjs[ci] == nil {
			normalizedElements = append(normalizedElements, cfgElem)
			continue
		}
		cfgObj := cfgObjs[ci]
		// Copy the element map so config is never mutated in place.
		elemObj := make(map[string]tftypes.Value, len(cfgObj))
		maps.Copy(elemObj, cfgObj)

		if pi := matchedPrior[ci]; pi >= 0 {
			priorObj := stateObjs[pi]
			for _, field := range []string{
				plVpcEndpointZoneIDAttr,
				plVpcEndpointSubnetIDAttr,
				plVpcEndpointPrivateIPv4Attr,
			} {
				if cfgVal, ok := cfgObj[field]; ok && cfgVal.IsNull() {
					if priorVal, ok := priorObj[field]; ok && priorVal.IsKnown() {
						elemObj[field] = priorVal
					} else {
						elemObj[field] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
					}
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

func markVpcEndpointPlanEmptyIPv6Unknown(plan, planZones tftypes.Value) (tftypes.Value, error) {
	var elements []tftypes.Value
	if err := planZones.As(&elements); err != nil {
		return plan, err
	}
	if len(elements) == 0 {
		return plan, nil
	}
	changed := false
	updated := make([]tftypes.Value, 0, len(elements))
	for _, elem := range elements {
		if elem.IsNull() || !elem.IsKnown() {
			updated = append(updated, elem)
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			return plan, err
		}
		copied := make(map[string]tftypes.Value, len(obj))
		maps.Copy(copied, obj)
		if ipv6Val, ok := copied[plVpcEndpointPrivateIPv6Attr]; ok && ipv6Val.IsKnown() && vpcEndpointStringNullOrEmpty(ipv6Val) {
			copied[plVpcEndpointPrivateIPv6Attr] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
			changed = true
		}
		updated = append(updated, tftypes.NewValue(elem.Type(), copied))
	}
	if !changed {
		return plan, nil
	}
	return setVpcEndpointRootAttr(plan, plVpcEndpointZonesAttr, tftypes.NewValue(planZones.Type(), updated))
}

// matchVpcEndpointTFZones performs three complete reservation passes over
// config objects against prior state objects so matching never depends on
// config iteration order and no prior element can be matched twice.
func matchVpcEndpointTFZones(cfgObjs, stateObjs []map[string]tftypes.Value) []int {
	matched := make([]int, len(cfgObjs))
	for i := range matched {
		matched[i] = -1
	}
	usedPrior := make([]bool, len(stateObjs))

	// Pass 1: exact composite (zone_id, subnet_id) when unique in both config and state.
	cfgKeyCounts := make(map[vpcEndpointZoneKey]int, len(cfgObjs))
	for _, obj := range cfgObjs {
		if obj == nil {
			continue
		}
		if key, ok := vpcEndpointZoneKeyFromObject(obj); ok {
			cfgKeyCounts[key]++
		}
	}
	stateByKey := make(map[vpcEndpointZoneKey]int, len(stateObjs))
	stateKeyAmbiguous := make(map[vpcEndpointZoneKey]bool)
	for pi, obj := range stateObjs {
		if obj == nil {
			continue
		}
		key, ok := vpcEndpointZoneKeyFromObject(obj)
		if !ok {
			continue
		}
		if _, exists := stateByKey[key]; exists {
			stateKeyAmbiguous[key] = true
			delete(stateByKey, key)
			continue
		}
		if !stateKeyAmbiguous[key] {
			stateByKey[key] = pi
		}
	}
	for ci, obj := range cfgObjs {
		if obj == nil {
			continue
		}
		key, ok := vpcEndpointZoneKeyFromObject(obj)
		if !ok || cfgKeyCounts[key] != 1 || stateKeyAmbiguous[key] {
			continue
		}
		if pi, exists := stateByKey[key]; exists && !usedPrior[pi] {
			matched[ci] = pi
			usedPrior[pi] = true
		}
	}

	// Pass 2: subnet-only fallback when zone_id is null in config and subnet_id
	// is unique across config and among remaining unused prior elements.
	// Skip fallback if another unmatched config element has an unknown subnet_id
	// that could resolve to the same subnet during apply.
	cfgSubnetCounts := make(map[string]int, len(cfgObjs))
	hasUnknownUnmatchedSubnet := false
	for ci, obj := range cfgObjs {
		if obj == nil {
			continue
		}
		subnetVal, hasSubnetAttr := obj[plVpcEndpointSubnetIDAttr]
		if matched[ci] < 0 && hasSubnetAttr && !subnetVal.IsKnown() {
			hasUnknownUnmatchedSubnet = true
		}
		if subnetID, ok := vpcEndpointKnownString(subnetVal); ok && subnetID != "" {
			cfgSubnetCounts[subnetID]++
		}
	}
	if !hasUnknownUnmatchedSubnet {
		unusedPriorBySubnet := make(map[string]int, len(stateObjs))
		unusedPriorSubnetAmbiguous := make(map[string]bool)
		for pi, obj := range stateObjs {
			if usedPrior[pi] || obj == nil {
				continue
			}
			subnetID, ok := vpcEndpointKnownString(obj[plVpcEndpointSubnetIDAttr])
			if !ok || subnetID == "" {
				continue
			}
			if _, exists := unusedPriorBySubnet[subnetID]; exists {
				unusedPriorSubnetAmbiguous[subnetID] = true
				delete(unusedPriorBySubnet, subnetID)
				continue
			}
			if !unusedPriorSubnetAmbiguous[subnetID] {
				unusedPriorBySubnet[subnetID] = pi
			}
		}
		for ci, obj := range cfgObjs {
			if matched[ci] >= 0 || obj == nil {
				continue
			}
			zoneVal, hasZoneAttr := obj[plVpcEndpointZoneIDAttr]
			if !hasZoneAttr || !zoneVal.IsNull() {
				continue
			}
			subnetID, ok := vpcEndpointKnownString(obj[plVpcEndpointSubnetIDAttr])
			if !ok || subnetID == "" || cfgSubnetCounts[subnetID] != 1 || unusedPriorSubnetAmbiguous[subnetID] {
				continue
			}
			if pi, exists := unusedPriorBySubnet[subnetID]; exists && !usedPrior[pi] {
				matched[ci] = pi
				usedPrior[pi] = true
			}
		}
	}

	// Pass 3: zone-only fallback when subnet_id is null in config and zone_id
	// is unique across config and among remaining unused prior elements.
	// Skip fallback if another unmatched config element has an unknown zone_id
	// that could resolve to the same zone during apply.
	cfgZoneCounts := make(map[string]int, len(cfgObjs))
	hasUnknownUnmatchedZone := false
	for ci, obj := range cfgObjs {
		if obj == nil {
			continue
		}
		zoneVal, hasZoneAttr := obj[plVpcEndpointZoneIDAttr]
		if matched[ci] < 0 && hasZoneAttr && !zoneVal.IsKnown() {
			hasUnknownUnmatchedZone = true
		}
		if zoneID, ok := vpcEndpointKnownString(zoneVal); ok && zoneID != "" {
			cfgZoneCounts[zoneID]++
		}
	}
	if !hasUnknownUnmatchedZone {
		unusedPriorByZone := make(map[string]int, len(stateObjs))
		unusedPriorZoneAmbiguous := make(map[string]bool)
		for pi, obj := range stateObjs {
			if usedPrior[pi] || obj == nil {
				continue
			}
			zoneID, ok := vpcEndpointKnownString(obj[plVpcEndpointZoneIDAttr])
			if !ok || zoneID == "" {
				continue
			}
			if _, exists := unusedPriorByZone[zoneID]; exists {
				unusedPriorZoneAmbiguous[zoneID] = true
				delete(unusedPriorByZone, zoneID)
				continue
			}
			if !unusedPriorZoneAmbiguous[zoneID] {
				unusedPriorByZone[zoneID] = pi
			}
		}
		for ci, obj := range cfgObjs {
			if matched[ci] >= 0 || obj == nil {
				continue
			}
			subnetVal, hasSubnetAttr := obj[plVpcEndpointSubnetIDAttr]
			if !hasSubnetAttr || !subnetVal.IsNull() {
				continue
			}
			zoneID, ok := vpcEndpointKnownString(obj[plVpcEndpointZoneIDAttr])
			if !ok || zoneID == "" || cfgZoneCounts[zoneID] != 1 || unusedPriorZoneAmbiguous[zoneID] {
				continue
			}
			if pi, exists := unusedPriorByZone[zoneID]; exists && !usedPrior[pi] {
				matched[ci] = pi
				usedPrior[pi] = true
			}
		}
	}

	return matched
}

// alignPrivateLinkVpcEndpointZones aligns planned Zones against current's live
// cloud order without ever reordering current Zones, and strips JSON nil fields
// from Zone objects so live null vs absent properties do not trigger false diffs.
//
//   - Equal-length arrays: places matched planned elements at their exact
//     current index and fills vacated slots with unmatched elements in order,
//     minimizing index-based replacements in mattbaird/jsonpatch.
//   - Unequal-length arrays: keeps matched surviving elements in current's
//     relative order and appends unmatched new elements at the end.
func alignPrivateLinkVpcEndpointZones(current, planned string) (string, string, bool, error) {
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
	if !okCurrent || !okPlanned {
		return current, planned, false, nil
	}

	currentChanged := stripNilZoneFields(currentZones)
	plannedChanged := stripNilZoneFields(plannedZones)

	matchedCurrent := matchVpcEndpointJSONZones(plannedZones, currentZones)

	var aligned []any
	if len(plannedZones) == len(currentZones) {
		aligned = make([]any, len(plannedZones))
		var unmatched []any
		for pi, elem := range plannedZones {
			if ci := matchedCurrent[pi]; ci >= 0 {
				aligned[ci] = elem
			} else {
				unmatched = append(unmatched, elem)
			}
		}
		ui := 0
		for i := range aligned {
			if aligned[i] == nil {
				aligned[i] = unmatched[ui]
				ui++
			}
		}
	} else {
		// Place matched survivors in current's relative order, then append new zones.
		matchedByCurrent := make(map[int]any, len(currentZones))
		var unmatched []any
		for pi, elem := range plannedZones {
			if ci := matchedCurrent[pi]; ci >= 0 {
				matchedByCurrent[ci] = elem
			} else {
				unmatched = append(unmatched, elem)
			}
		}
		aligned = make([]any, 0, len(plannedZones))
		for ci := range currentZones {
			if elem, ok := matchedByCurrent[ci]; ok {
				aligned = append(aligned, elem)
			}
		}
		aligned = append(aligned, unmatched...)
	}

	if !vpcEndpointRawJSONEqual(plannedZones, aligned) {
		plannedDocument[plVpcEndpointCCZones] = aligned
		plannedChanged = true
	}

	outCurrent := current
	if currentChanged {
		b, err := json.Marshal(currentDocument)
		if err != nil {
			return "", "", false, err
		}
		outCurrent = string(b)
	}
	outPlanned := planned
	if plannedChanged {
		b, err := json.Marshal(plannedDocument)
		if err != nil {
			return "", "", false, err
		}
		outPlanned = string(b)
	}
	return outCurrent, outPlanned, currentChanged || plannedChanged, nil
}

// patchPrivateLinkVpcEndpointDocument builds the Cloud Control JSON Patch for
// Volcengine::PrivateLink::VpcEndpoint without mutating the caller's replay
// comparison documents. It handles two mattbaird/jsonpatch pitfalls:
//  1. When ModifyPlan marked a matched existing zone's private_ipv_6_address
//     Unknown (for IPv6 auto-allocation) while live cloud state has
//     "PrivateIpv6Address": "", align the local patch copy to "" so the zone
//     is not removed and re-added.
//  2. When an update combines matched-survivor field edits with zone additions
//     or removals (len(current) != len(planned)), mattbaird/jsonpatch compares
//     unequal-length arrays by whole-object reflect.DeepEqual and would emit
//     remove+add for edited survivors. Emit a two-stage patch (edit survivors
//     in place first, then apply membership changes) concatenated into one
//     UpdateResource request.
func patchPrivateLinkVpcEndpointDocument(current, planned string, planRaw tftypes.Value) (string, error) {
	currentDocument := map[string]any{}
	if err := json.Unmarshal([]byte(current), &currentDocument); err != nil {
		return "", err
	}
	plannedDocument := map[string]any{}
	if err := json.Unmarshal([]byte(planned), &plannedDocument); err != nil {
		return "", err
	}

	currentZones, okCurrent := currentDocument[plVpcEndpointCCZones].([]any)
	plannedZones, okPlanned := plannedDocument[plVpcEndpointCCZones].([]any)
	if !okCurrent || !okPlanned {
		return patchDocument(current, planned)
	}

	matchedCurrent := matchVpcEndpointJSONZones(plannedZones, currentZones)
	unknownIPv6Keys, unknownIPv6Subnets, unknownIPv6Zones := extractPlanUnknownIPv6Zones(planRaw)

	// Align empty live PrivateIpv6Address ("") with omitted auto-allocated IPv6
	// only in the local patch copy so replay verification keeps unpadded target.
	for pi, rawPlanned := range plannedZones {
		ci := matchedCurrent[pi]
		if ci < 0 {
			continue
		}
		curMap, ok1 := currentZones[ci].(map[string]any)
		planMap, ok2 := rawPlanned.(map[string]any)
		if !ok1 || !ok2 {
			continue
		}
		curIPv6, hasCurIPv6 := curMap[plVpcEndpointCCPrivateIPv6].(string)
		_, hasPlanIPv6 := planMap[plVpcEndpointCCPrivateIPv6]
		if hasCurIPv6 && curIPv6 == "" && !hasPlanIPv6 &&
			planZoneHasUnknownIPv6(planMap, unknownIPv6Keys, unknownIPv6Subnets, unknownIPv6Zones) {
			planMap[plVpcEndpointCCPrivateIPv6] = ""
		}
	}

	if len(currentZones) == len(plannedZones) {
		finalBytes, err := json.Marshal(plannedDocument)
		if err != nil {
			return "", err
		}
		return patchDocument(current, string(finalBytes))
	}

	// Check whether any matched survivor differs from its current state.
	survivorEdited := false
	matchedByCurrent := make(map[int]any, len(currentZones))
	for pi, elem := range plannedZones {
		ci := matchedCurrent[pi]
		if ci < 0 {
			continue
		}
		matchedByCurrent[ci] = elem
		if !vpcEndpointRawJSONEqual(currentZones[ci], elem) {
			survivorEdited = true
		}
	}

	finalBytes, err := json.Marshal(plannedDocument)
	if err != nil {
		return "", err
	}
	if !survivorEdited {
		return patchDocument(current, string(finalBytes))
	}

	// Stage 1: apply non-Zones changes and in-place edits to matched survivors
	// while keeping current's exact Zones length and order.
	intermediateDocument := make(map[string]any, len(plannedDocument))
	for k, v := range plannedDocument {
		intermediateDocument[k] = v
	}
	intermediateZones := make([]any, len(currentZones))
	for ci, curElem := range currentZones {
		if updated, ok := matchedByCurrent[ci]; ok {
			intermediateZones[ci] = updated
		} else {
			intermediateZones[ci] = curElem
		}
	}
	intermediateDocument[plVpcEndpointCCZones] = intermediateZones

	intermediateBytes, err := json.Marshal(intermediateDocument)
	if err != nil {
		return "", err
	}
	stage1Str, err := patchDocument(current, string(intermediateBytes))
	if err != nil {
		return "", err
	}
	// Stage 2: apply membership removals/additions against the updated survivors.
	stage2Str, err := patchDocument(string(intermediateBytes), string(finalBytes))
	if err != nil {
		return "", err
	}
	var stage1Ops, stage2Ops []any
	if err := json.Unmarshal([]byte(stage1Str), &stage1Ops); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(stage2Str), &stage2Ops); err != nil {
		return "", err
	}
	combined := append(stage1Ops, stage2Ops...)
	out, err := json.Marshal(combined)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func matchVpcEndpointJSONZones(plannedZones, currentZones []any) []int {
	matched := make([]int, len(plannedZones))
	for i := range matched {
		matched[i] = -1
	}
	usedCurrent := make([]bool, len(currentZones))

	planMaps := make([]map[string]any, len(plannedZones))
	for i, raw := range plannedZones {
		if m, ok := raw.(map[string]any); ok {
			planMaps[i] = m
		}
	}
	curMaps := make([]map[string]any, len(currentZones))
	for i, raw := range currentZones {
		if m, ok := raw.(map[string]any); ok {
			curMaps[i] = m
		}
	}

	// Pass 1: composite (ZoneId, SubnetId) when unique in both planned and current.
	planKeyCounts := make(map[vpcEndpointZoneKey]int, len(planMaps))
	for _, m := range planMaps {
		if key, ok := vpcEndpointJSONZoneKey(m); ok {
			planKeyCounts[key]++
		}
	}
	curByKey := make(map[vpcEndpointZoneKey]int, len(curMaps))
	curKeyAmbiguous := make(map[vpcEndpointZoneKey]bool)
	for ci, m := range curMaps {
		key, ok := vpcEndpointJSONZoneKey(m)
		if !ok {
			continue
		}
		if _, exists := curByKey[key]; exists {
			curKeyAmbiguous[key] = true
			delete(curByKey, key)
			continue
		}
		if !curKeyAmbiguous[key] {
			curByKey[key] = ci
		}
	}
	for pi, m := range planMaps {
		key, ok := vpcEndpointJSONZoneKey(m)
		if !ok || planKeyCounts[key] != 1 || curKeyAmbiguous[key] {
			continue
		}
		if ci, exists := curByKey[key]; exists && !usedCurrent[ci] {
			matched[pi] = ci
			usedCurrent[ci] = true
		}
	}

	// Pass 2: unique SubnetId when ZoneId is absent.
	planSubnetCounts := make(map[string]int, len(planMaps))
	for _, m := range planMaps {
		if s, ok := vpcEndpointJSONNonEmptyString(m, plVpcEndpointCCSubnetID); ok {
			planSubnetCounts[s]++
		}
	}
	curBySubnet := make(map[string]int, len(curMaps))
	curSubnetAmbiguous := make(map[string]bool)
	for ci, m := range curMaps {
		if usedCurrent[ci] {
			continue
		}
		s, ok := vpcEndpointJSONNonEmptyString(m, plVpcEndpointCCSubnetID)
		if !ok {
			continue
		}
		if _, exists := curBySubnet[s]; exists {
			curSubnetAmbiguous[s] = true
			delete(curBySubnet, s)
			continue
		}
		if !curSubnetAmbiguous[s] {
			curBySubnet[s] = ci
		}
	}
	for pi, m := range planMaps {
		if matched[pi] >= 0 || m == nil {
			continue
		}
		if _, hasZone := m[plVpcEndpointCCZoneID]; hasZone {
			continue
		}
		s, ok := vpcEndpointJSONNonEmptyString(m, plVpcEndpointCCSubnetID)
		if !ok || planSubnetCounts[s] != 1 || curSubnetAmbiguous[s] {
			continue
		}
		if ci, exists := curBySubnet[s]; exists && !usedCurrent[ci] {
			matched[pi] = ci
			usedCurrent[ci] = true
		}
	}

	// Pass 3: unique ZoneId when SubnetId is absent.
	planZoneCounts := make(map[string]int, len(planMaps))
	for _, m := range planMaps {
		if z, ok := vpcEndpointJSONNonEmptyString(m, plVpcEndpointCCZoneID); ok {
			planZoneCounts[z]++
		}
	}
	curByZone := make(map[string]int, len(curMaps))
	curZoneAmbiguous := make(map[string]bool)
	for ci, m := range curMaps {
		if usedCurrent[ci] {
			continue
		}
		z, ok := vpcEndpointJSONNonEmptyString(m, plVpcEndpointCCZoneID)
		if !ok {
			continue
		}
		if _, exists := curByZone[z]; exists {
			curZoneAmbiguous[z] = true
			delete(curByZone, z)
			continue
		}
		if !curZoneAmbiguous[z] {
			curByZone[z] = ci
		}
	}
	for pi, m := range planMaps {
		if matched[pi] >= 0 || m == nil {
			continue
		}
		if _, hasSubnet := m[plVpcEndpointCCSubnetID]; hasSubnet {
			continue
		}
		z, ok := vpcEndpointJSONNonEmptyString(m, plVpcEndpointCCZoneID)
		if !ok || planZoneCounts[z] != 1 || curZoneAmbiguous[z] {
			continue
		}
		if ci, exists := curByZone[z]; exists && !usedCurrent[ci] {
			matched[pi] = ci
			usedCurrent[ci] = true
		}
	}

	return matched
}

func stripNilZoneFields(zones []any) bool {
	changed := false
	for _, raw := range zones {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		for k, v := range m {
			if v == nil {
				delete(m, k)
				changed = true
			}
		}
	}
	return changed
}

func extractPlanUnknownIPv6Zones(planRaw tftypes.Value) (map[vpcEndpointZoneKey]bool, map[string]bool, map[string]bool) {
	keys := make(map[vpcEndpointZoneKey]bool)
	subnets := make(map[string]bool)
	zones := make(map[string]bool)
	planZones, ok := privateLinkObjectAttr(planRaw, plVpcEndpointZonesAttr)
	if !ok || planZones.IsNull() || !planZones.IsKnown() {
		return keys, subnets, zones
	}
	var elements []tftypes.Value
	if err := planZones.As(&elements); err != nil {
		return keys, subnets, zones
	}
	for _, elem := range elements {
		if elem.IsNull() || !elem.IsKnown() {
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			continue
		}
		ipv6Val, hasIPv6 := obj[plVpcEndpointPrivateIPv6Attr]
		if !hasIPv6 || ipv6Val.IsKnown() {
			continue
		}
		if key, ok := vpcEndpointZoneKeyFromObject(obj); ok {
			keys[key] = true
			continue
		}
		if s, ok := vpcEndpointKnownString(obj[plVpcEndpointSubnetIDAttr]); ok && s != "" {
			subnets[s] = true
		}
		if z, ok := vpcEndpointKnownString(obj[plVpcEndpointZoneIDAttr]); ok && z != "" {
			zones[z] = true
		}
	}
	return keys, subnets, zones
}

func planZoneHasUnknownIPv6(planMap map[string]any, keys map[vpcEndpointZoneKey]bool, subnets, zones map[string]bool) bool {
	if key, ok := vpcEndpointJSONZoneKey(planMap); ok && keys[key] {
		return true
	}
	if _, hasZone := planMap[plVpcEndpointCCZoneID]; !hasZone {
		if s, ok := vpcEndpointJSONNonEmptyString(planMap, plVpcEndpointCCSubnetID); ok && subnets[s] {
			return true
		}
	}
	if _, hasSubnet := planMap[plVpcEndpointCCSubnetID]; !hasSubnet {
		if z, ok := vpcEndpointJSONNonEmptyString(planMap, plVpcEndpointCCZoneID); ok && zones[z] {
			return true
		}
	}
	return false
}

func vpcEndpointJSONZoneKey(m map[string]any) (vpcEndpointZoneKey, bool) {
	if m == nil {
		return vpcEndpointZoneKey{}, false
	}
	zoneID, ok1 := vpcEndpointJSONNonEmptyString(m, plVpcEndpointCCZoneID)
	subnetID, ok2 := vpcEndpointJSONNonEmptyString(m, plVpcEndpointCCSubnetID)
	if !ok1 || !ok2 {
		return vpcEndpointZoneKey{}, false
	}
	return vpcEndpointZoneKey{zoneID: zoneID, subnetID: subnetID}, true
}

func vpcEndpointJSONNonEmptyString(m map[string]any, key string) (string, bool) {
	if m == nil {
		return "", false
	}
	s, ok := m[key].(string)
	if !ok || s == "" {
		return "", false
	}
	return s, true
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
