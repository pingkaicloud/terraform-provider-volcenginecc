package generic

import (
	"encoding/json"
	"fmt"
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

var vpcEndpointZoneAttrToCC = [][2]string{
	{plVpcEndpointZoneIDAttr, plVpcEndpointCCZoneID},
	{plVpcEndpointSubnetIDAttr, plVpcEndpointCCSubnetID},
	{plVpcEndpointPrivateIPv4Attr, plVpcEndpointCCPrivateIPv4},
	{plVpcEndpointPrivateIPv6Attr, plVpcEndpointCCPrivateIPv6},
}

// normalizePrivateLinkVpcEndpointZonesPlan correlates VpcEndpoint zones by
// identity during ModifyPlan using monotonic reservation passes:
//  1. Composite (zone_id, subnet_id) when both are configured and unique.
//  2. Unique subnet_id fallback when zone_id is null.
//  3. Unique zone_id fallback when subnet_id is null.
//  4. Unique private_ip_address fallback when zone_id and subnet_id are null.
//  5. Unique private_ipv_6_address fallback when zone_id, subnet_id, and
//     private_ip_address are null.
//  6. Sole remaining no-identity element (both zone_id and subnet_id null)
//     against the sole remaining unused prior element when all zone attributes
//     are known.
//
// Each pass guards against unknown attributes that could resolve during apply
// to steal or collide with a committed match, preserving Terraform's two-pass
// planning monotonicity. Destructive-patch rejection for ambiguous elements
// omitting both zone_id and subnet_id is enforced in Update (not ModifyPlan)
// so deletion-time observation in Crossplane/Upjet is never blocked.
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

	hasUnknownElement := false
	cfgObjs := make([]map[string]tftypes.Value, len(configElements))
	for i, elem := range configElements {
		if elem.IsNull() {
			continue
		}
		if !elem.IsKnown() {
			hasUnknownElement = true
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

	matchedPrior := matchVpcEndpointTFZones(cfgObjs, stateObjs, hasUnknownElement)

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

// matchVpcEndpointTFZones performs monotonic reservation passes over config
// objects against prior state objects so matching never depends on iteration
// order, never matches a prior element twice, and never commits a match that
// could be invalidated when unknown config values resolve at apply time.
func matchVpcEndpointTFZones(cfgObjs, stateObjs []map[string]tftypes.Value, hasUnknownElement bool) []int {
	matched := make([]int, len(cfgObjs))
	for i := range matched {
		matched[i] = -1
	}

	hasUnknownZone := false
	hasUnknownSubnet := false
	hasUnknownIPv4 := false
	hasUnknownIPv6 := false
	for _, obj := range cfgObjs {
		if obj == nil {
			continue
		}
		if vpcEndpointAttrIsUnknown(obj, plVpcEndpointZoneIDAttr) {
			hasUnknownZone = true
		}
		if vpcEndpointAttrIsUnknown(obj, plVpcEndpointSubnetIDAttr) {
			hasUnknownSubnet = true
		}
		if vpcEndpointAttrIsUnknown(obj, plVpcEndpointPrivateIPv4Attr) {
			hasUnknownIPv4 = true
		}
		if vpcEndpointAttrIsUnknown(obj, plVpcEndpointPrivateIPv6Attr) {
			hasUnknownIPv6 = true
		}
	}
	hasAnyUnknown := hasUnknownElement || hasUnknownZone || hasUnknownSubnet || hasUnknownIPv4 || hasUnknownIPv6
	if hasUnknownElement {
		return matched
	}

	usedPrior := make([]bool, len(stateObjs))

	// Pass 1: exact composite (zone_id, subnet_id) when unique in both config
	// and state, and no other config element with an unknown zone_id/subnet_id
	// could resolve to the same key at apply time.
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
		if vpcEndpointAnyOtherConfigCouldResolveToKey(cfgObjs, ci, key) {
			continue
		}
		if pi, exists := stateByKey[key]; exists && !usedPrior[pi] {
			matched[ci] = pi
			usedPrior[pi] = true
		}
	}

	// Pass 2: subnet-only fallback when zone_id is null. Safe iff no config
	// element has an unknown subnet_id (known duplicate subnet_ids are already
	// blocked by cfgSubnetCounts).
	if !hasUnknownSubnet {
		matchVpcEndpointTFZonesBySingleAttr(cfgObjs, stateObjs, matched, usedPrior,
			plVpcEndpointSubnetIDAttr, []string{plVpcEndpointZoneIDAttr})
	}

	// Pass 3: zone-only fallback when subnet_id is null. Requires both zone_id
	// and subnet_id to be fully known across config so an unknown subnet_id in
	// Pass 2 cannot later steal the prior matched here.
	if !hasUnknownZone && !hasUnknownSubnet {
		matchVpcEndpointTFZonesBySingleAttr(cfgObjs, stateObjs, matched, usedPrior,
			plVpcEndpointZoneIDAttr, []string{plVpcEndpointSubnetIDAttr})
	}

	// Pass 4: private_ip_address fallback when both zone_id and subnet_id are null.
	if !hasUnknownZone && !hasUnknownSubnet && !hasUnknownIPv4 {
		matchVpcEndpointTFZonesBySingleAttr(cfgObjs, stateObjs, matched, usedPrior,
			plVpcEndpointPrivateIPv4Attr, []string{plVpcEndpointZoneIDAttr, plVpcEndpointSubnetIDAttr})
	}

	// Pass 5: private_ipv_6_address fallback when zone_id, subnet_id, and
	// private_ip_address are all null.
	if !hasAnyUnknown {
		matchVpcEndpointTFZonesBySingleAttr(cfgObjs, stateObjs, matched, usedPrior,
			plVpcEndpointPrivateIPv6Attr, []string{plVpcEndpointZoneIDAttr, plVpcEndpointSubnetIDAttr, plVpcEndpointPrivateIPv4Attr})
	}

	// Pass 6: sole remaining no-identity element (both zone_id and subnet_id
	// null) matches the sole remaining unused prior element when all zone
	// attributes are fully known (e.g. zones = [{}] on a single-zone endpoint).
	if !hasAnyUnknown {
		unmatchedNoIdentity := -1
		unmatchedNoIdentityCount := 0
		for ci, obj := range cfgObjs {
			if matched[ci] >= 0 || obj == nil {
				continue
			}
			if vpcEndpointAttrIsNull(obj, plVpcEndpointZoneIDAttr) && vpcEndpointAttrIsNull(obj, plVpcEndpointSubnetIDAttr) {
				unmatchedNoIdentity = ci
				unmatchedNoIdentityCount++
			}
		}
		unusedPrior := -1
		unusedPriorCount := 0
		for pi, obj := range stateObjs {
			if usedPrior[pi] || obj == nil {
				continue
			}
			unusedPrior = pi
			unusedPriorCount++
		}
		if unmatchedNoIdentityCount == 1 && unusedPriorCount == 1 {
			matched[unmatchedNoIdentity] = unusedPrior
			usedPrior[unusedPrior] = true
		}
	}

	return matched
}

func matchVpcEndpointTFZonesBySingleAttr(
	cfgObjs, stateObjs []map[string]tftypes.Value,
	matched []int,
	usedPrior []bool,
	matchAttr string,
	requireNullAttrs []string,
) {
	cfgCounts := make(map[string]int, len(cfgObjs))
	for _, obj := range cfgObjs {
		if obj == nil {
			continue
		}
		if val, ok := vpcEndpointKnownString(obj[matchAttr]); ok && val != "" {
			cfgCounts[val]++
		}
	}
	unusedPriorByVal := make(map[string]int, len(stateObjs))
	unusedPriorAmbiguous := make(map[string]bool)
	for pi, obj := range stateObjs {
		if usedPrior[pi] || obj == nil {
			continue
		}
		val, ok := vpcEndpointKnownString(obj[matchAttr])
		if !ok || val == "" {
			continue
		}
		if _, exists := unusedPriorByVal[val]; exists {
			unusedPriorAmbiguous[val] = true
			delete(unusedPriorByVal, val)
			continue
		}
		if !unusedPriorAmbiguous[val] {
			unusedPriorByVal[val] = pi
		}
	}
	for ci, obj := range cfgObjs {
		if matched[ci] >= 0 || obj == nil {
			continue
		}
		allNull := true
		for _, nullAttr := range requireNullAttrs {
			if !vpcEndpointAttrIsNull(obj, nullAttr) {
				allNull = false
				break
			}
		}
		if !allNull {
			continue
		}
		val, ok := vpcEndpointKnownString(obj[matchAttr])
		if !ok || val == "" || cfgCounts[val] != 1 || unusedPriorAmbiguous[val] {
			continue
		}
		if pi, exists := unusedPriorByVal[val]; exists && !usedPrior[pi] {
			matched[ci] = pi
			usedPrior[pi] = true
		}
	}
}

func vpcEndpointAnyOtherConfigCouldResolveToKey(cfgObjs []map[string]tftypes.Value, skipIdx int, key vpcEndpointZoneKey) bool {
	for j, obj := range cfgObjs {
		if j == skipIdx || obj == nil {
			continue
		}
		zoneVal, hasZone := obj[plVpcEndpointZoneIDAttr]
		subnetVal, hasSubnet := obj[plVpcEndpointSubnetIDAttr]
		if !hasZone || !hasSubnet || zoneVal.IsNull() || subnetVal.IsNull() {
			continue
		}
		if zoneVal.IsKnown() && subnetVal.IsKnown() {
			continue
		}
		if zoneVal.IsKnown() {
			if z, ok := vpcEndpointKnownString(zoneVal); !ok || z != key.zoneID {
				continue
			}
		}
		if subnetVal.IsKnown() {
			if s, ok := vpcEndpointKnownString(subnetVal); !ok || s != key.subnetID {
				continue
			}
		}
		return true
	}
	return false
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
//  1. When ModifyPlan marked a matched existing zone's omitted computed field
//     Unknown (e.g. private_ipv_6_address for auto-allocation, whether live
//     cloud currently holds "" or an already-allocated address from a stale
//     plan), align the local patch copy to the live value so Update never emits
//     spurious remove/replace patches on cloud-allocated fields.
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
	if okCurrent && len(currentZones) > 0 {
		if err := validateVpcEndpointPlanZonesIdentity(planRaw); err != nil {
			return "", err
		}
	}
	plannedZones, okPlanned := plannedDocument[plVpcEndpointCCZones].([]any)
	if !okCurrent || !okPlanned {
		return patchDocument(current, planned)
	}

	matchedCurrent := matchVpcEndpointJSONZones(plannedZones, currentZones)
	planUnknowns := extractPlanUnknownZoneFields(planRaw)

	// Align omitted Unknown fields on matched zones with their live cloud value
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
		for ccField := range planUnknowns.fieldsFor(planMap) {
			if _, hasPlan := planMap[ccField]; hasPlan {
				continue
			}
			if curVal, hasCur := curMap[ccField]; hasCur {
				planMap[ccField] = curVal
			}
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

// stripPrivateLinkVpcEndpointUnknownZoneFields prepares a copy of cmpRemote
// for target-state equality checking during handleReplayedUpdate. Any zone
// field explicitly marked Unknown in planRaw (and therefore omitted from
// cmpTarget for cloud auto-allocation, e.g. PrivateIpv6Address during dual-stack
// enablement or PrivateIpAddress on an added zone) is ignored on matched zones
// in cmpRemote, while all explicitly configured/known fields remain strictly
// verified.
func stripPrivateLinkVpcEndpointUnknownZoneFields(cmpRemote, cmpTarget string, planRaw tftypes.Value) (string, error) {
	planUnknowns := extractPlanUnknownZoneFields(planRaw)
	if planUnknowns.empty() {
		return cmpRemote, nil
	}

	remoteDoc := map[string]any{}
	if err := json.Unmarshal([]byte(cmpRemote), &remoteDoc); err != nil {
		return "", err
	}
	targetDoc := map[string]any{}
	if err := json.Unmarshal([]byte(cmpTarget), &targetDoc); err != nil {
		return "", err
	}

	remoteZones, okRemote := remoteDoc[plVpcEndpointCCZones].([]any)
	targetZones, okTarget := targetDoc[plVpcEndpointCCZones].([]any)
	if !okRemote || !okTarget {
		return cmpRemote, nil
	}

	matchedRemote := matchVpcEndpointJSONZones(targetZones, remoteZones)
	changed := false
	for ti, rawTarget := range targetZones {
		ri := matchedRemote[ti]
		if ri < 0 {
			continue
		}
		targetMap, ok1 := rawTarget.(map[string]any)
		remoteMap, ok2 := remoteZones[ri].(map[string]any)
		if !ok1 || !ok2 {
			continue
		}
		for ccField := range planUnknowns.fieldsFor(targetMap) {
			if _, hasTarget := targetMap[ccField]; hasTarget {
				continue
			}
			if _, hasRemote := remoteMap[ccField]; hasRemote {
				delete(remoteMap, ccField)
				changed = true
			}
		}
	}
	if !changed {
		return cmpRemote, nil
	}
	b, err := json.Marshal(remoteDoc)
	if err != nil {
		return "", err
	}
	return string(b), nil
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
	matchVpcEndpointJSONZonesBySingleKey(planMaps, curMaps, matched, usedCurrent,
		plVpcEndpointCCSubnetID, []string{plVpcEndpointCCZoneID})
	// Pass 3: unique ZoneId when SubnetId is absent.
	matchVpcEndpointJSONZonesBySingleKey(planMaps, curMaps, matched, usedCurrent,
		plVpcEndpointCCZoneID, []string{plVpcEndpointCCSubnetID})
	// Pass 4: unique PrivateIpAddress when ZoneId and SubnetId are absent.
	matchVpcEndpointJSONZonesBySingleKey(planMaps, curMaps, matched, usedCurrent,
		plVpcEndpointCCPrivateIPv4, []string{plVpcEndpointCCZoneID, plVpcEndpointCCSubnetID})
	// Pass 5: unique PrivateIpv6Address when ZoneId, SubnetId, and PrivateIpAddress are absent.
	matchVpcEndpointJSONZonesBySingleKey(planMaps, curMaps, matched, usedCurrent,
		plVpcEndpointCCPrivateIPv6, []string{plVpcEndpointCCZoneID, plVpcEndpointCCSubnetID, plVpcEndpointCCPrivateIPv4})

	return matched
}

func matchVpcEndpointJSONZonesBySingleKey(
	planMaps, curMaps []map[string]any,
	matched []int,
	usedCurrent []bool,
	matchKey string,
	requireAbsentKeys []string,
) {
	planCounts := make(map[string]int, len(planMaps))
	for _, m := range planMaps {
		if v, ok := vpcEndpointJSONNonEmptyString(m, matchKey); ok {
			planCounts[v]++
		}
	}
	curByVal := make(map[string]int, len(curMaps))
	curAmbiguous := make(map[string]bool)
	for ci, m := range curMaps {
		if usedCurrent[ci] {
			continue
		}
		v, ok := vpcEndpointJSONNonEmptyString(m, matchKey)
		if !ok {
			continue
		}
		if _, exists := curByVal[v]; exists {
			curAmbiguous[v] = true
			delete(curByVal, v)
			continue
		}
		if !curAmbiguous[v] {
			curByVal[v] = ci
		}
	}
	for pi, m := range planMaps {
		if matched[pi] >= 0 || m == nil {
			continue
		}
		allAbsent := true
		for _, absentKey := range requireAbsentKeys {
			if _, exists := m[absentKey]; exists {
				allAbsent = false
				break
			}
		}
		if !allAbsent {
			continue
		}
		v, ok := vpcEndpointJSONNonEmptyString(m, matchKey)
		if !ok || planCounts[v] != 1 || curAmbiguous[v] {
			continue
		}
		if ci, exists := curByVal[v]; exists && !usedCurrent[ci] {
			matched[pi] = ci
			usedCurrent[ci] = true
		}
	}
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

// validateVpcEndpointPlanZonesIdentity rejects Update patches when existing
// cloud zones are present and a planned zone element has neither a known
// zone_id nor a known subnet_id (e.g. ambiguous zones = [{}] against a
// multi-zone endpoint). Enforcing this in Update rather than ModifyPlan
// prevents destructive remove /Zones patches without blocking Crossplane
// deletion-time Observe().
func validateVpcEndpointPlanZonesIdentity(planRaw tftypes.Value) error {
	planZones, ok := privateLinkObjectAttr(planRaw, plVpcEndpointZonesAttr)
	if !ok || planZones.IsNull() || !planZones.IsKnown() {
		return nil
	}
	var elements []tftypes.Value
	if err := planZones.As(&elements); err != nil {
		return err
	}
	for _, elem := range elements {
		if elem.IsNull() || !elem.IsKnown() {
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			return err
		}
		zoneVal, hasZone := obj[plVpcEndpointZoneIDAttr]
		subnetVal, hasSubnet := obj[plVpcEndpointSubnetIDAttr]
		zoneUnresolved := !hasZone || zoneVal.IsNull() || !zoneVal.IsKnown()
		subnetUnresolved := !hasSubnet || subnetVal.IsNull() || !subnetVal.IsKnown()
		if zoneUnresolved && subnetUnresolved {
			return fmt.Errorf("zones element omits both zone_id and subnet_id and cannot be uniquely matched to an existing zone; specify zone_id or subnet_id")
		}
	}
	return nil
}

type vpcEndpointPlanZoneUnknowns struct {
	byKey           map[vpcEndpointZoneKey]map[string]bool
	ambiguousKey    map[vpcEndpointZoneKey]bool
	bySubnet        map[string]map[string]bool
	ambiguousSubnet map[string]bool
	byZone          map[string]map[string]bool
	ambiguousZone   map[string]bool
	byIPv4          map[string]map[string]bool
	ambiguousIPv4   map[string]bool
	byIPv6          map[string]map[string]bool
	ambiguousIPv6   map[string]bool
	hasAny          bool
}

func (u vpcEndpointPlanZoneUnknowns) empty() bool {
	return !u.hasAny
}

func (u vpcEndpointPlanZoneUnknowns) fieldsFor(zoneMap map[string]any) map[string]bool {
	if !u.hasAny || zoneMap == nil {
		return nil
	}
	if key, ok := vpcEndpointJSONZoneKey(zoneMap); ok {
		if u.ambiguousKey[key] {
			return nil
		}
		return u.byKey[key]
	}
	_, hasZone := zoneMap[plVpcEndpointCCZoneID]
	_, hasSubnet := zoneMap[plVpcEndpointCCSubnetID]
	if !hasZone {
		if s, ok := vpcEndpointJSONNonEmptyString(zoneMap, plVpcEndpointCCSubnetID); ok {
			if u.ambiguousSubnet[s] {
				return nil
			}
			return u.bySubnet[s]
		}
	}
	if !hasSubnet {
		if z, ok := vpcEndpointJSONNonEmptyString(zoneMap, plVpcEndpointCCZoneID); ok {
			if u.ambiguousZone[z] {
				return nil
			}
			return u.byZone[z]
		}
	}
	if !hasZone && !hasSubnet {
		if ip4, ok := vpcEndpointJSONNonEmptyString(zoneMap, plVpcEndpointCCPrivateIPv4); ok {
			if u.ambiguousIPv4[ip4] {
				return nil
			}
			return u.byIPv4[ip4]
		}
		if _, hasIPv4 := zoneMap[plVpcEndpointCCPrivateIPv4]; !hasIPv4 {
			if ip6, ok := vpcEndpointJSONNonEmptyString(zoneMap, plVpcEndpointCCPrivateIPv6); ok {
				if u.ambiguousIPv6[ip6] {
					return nil
				}
				return u.byIPv6[ip6]
			}
		}
	}
	return nil
}

func extractPlanUnknownZoneFields(planRaw tftypes.Value) vpcEndpointPlanZoneUnknowns {
	u := vpcEndpointPlanZoneUnknowns{
		byKey:           make(map[vpcEndpointZoneKey]map[string]bool),
		ambiguousKey:    make(map[vpcEndpointZoneKey]bool),
		bySubnet:        make(map[string]map[string]bool),
		ambiguousSubnet: make(map[string]bool),
		byZone:          make(map[string]map[string]bool),
		ambiguousZone:   make(map[string]bool),
		byIPv4:          make(map[string]map[string]bool),
		ambiguousIPv4:   make(map[string]bool),
		byIPv6:          make(map[string]map[string]bool),
		ambiguousIPv6:   make(map[string]bool),
	}
	planZones, ok := privateLinkObjectAttr(planRaw, plVpcEndpointZonesAttr)
	if !ok || planZones.IsNull() || !planZones.IsKnown() {
		return u
	}
	var elements []tftypes.Value
	if err := planZones.As(&elements); err != nil {
		return u
	}

	seenKey := make(map[vpcEndpointZoneKey]bool)
	seenSubnet := make(map[string]bool)
	seenZone := make(map[string]bool)
	seenIPv4 := make(map[string]bool)
	seenIPv6 := make(map[string]bool)

	for _, elem := range elements {
		if elem.IsNull() || !elem.IsKnown() {
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			continue
		}
		var unknowns map[string]bool
		for _, pair := range vpcEndpointZoneAttrToCC {
			if val, exists := obj[pair[0]]; exists && !val.IsKnown() {
				if unknowns == nil {
					unknowns = make(map[string]bool)
				}
				unknowns[pair[1]] = true
				u.hasAny = true
			}
		}

		if key, ok := vpcEndpointZoneKeyFromObject(obj); ok {
			if seenKey[key] {
				u.ambiguousKey[key] = true
				delete(u.byKey, key)
			} else {
				seenKey[key] = true
				if len(unknowns) > 0 {
					u.byKey[key] = unknowns
				}
			}
			continue
		}
		zoneKnown, hasKnownZone := vpcEndpointKnownString(obj[plVpcEndpointZoneIDAttr])
		subnetKnown, hasKnownSubnet := vpcEndpointKnownString(obj[plVpcEndpointSubnetIDAttr])
		if (!hasKnownZone || zoneKnown == "") && hasKnownSubnet && subnetKnown != "" {
			if seenSubnet[subnetKnown] {
				u.ambiguousSubnet[subnetKnown] = true
				delete(u.bySubnet, subnetKnown)
			} else {
				seenSubnet[subnetKnown] = true
				if len(unknowns) > 0 {
					u.bySubnet[subnetKnown] = unknowns
				}
			}
			continue
		}
		if (!hasKnownSubnet || subnetKnown == "") && hasKnownZone && zoneKnown != "" {
			if seenZone[zoneKnown] {
				u.ambiguousZone[zoneKnown] = true
				delete(u.byZone, zoneKnown)
			} else {
				seenZone[zoneKnown] = true
				if len(unknowns) > 0 {
					u.byZone[zoneKnown] = unknowns
				}
			}
			continue
		}
		if (!hasKnownZone || zoneKnown == "") && (!hasKnownSubnet || subnetKnown == "") {
			if ip4, ok := vpcEndpointKnownString(obj[plVpcEndpointPrivateIPv4Attr]); ok && ip4 != "" {
				if seenIPv4[ip4] {
					u.ambiguousIPv4[ip4] = true
					delete(u.byIPv4, ip4)
				} else {
					seenIPv4[ip4] = true
					if len(unknowns) > 0 {
						u.byIPv4[ip4] = unknowns
					}
				}
				continue
			}
			if ip6, ok := vpcEndpointKnownString(obj[plVpcEndpointPrivateIPv6Attr]); ok && ip6 != "" {
				if seenIPv6[ip6] {
					u.ambiguousIPv6[ip6] = true
					delete(u.byIPv6, ip6)
				} else {
					seenIPv6[ip6] = true
					if len(unknowns) > 0 {
						u.byIPv6[ip6] = unknowns
					}
				}
			}
		}
	}
	return u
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

func vpcEndpointAttrIsNull(obj map[string]tftypes.Value, attr string) bool {
	val, ok := obj[attr]
	return ok && val.IsNull()
}

func vpcEndpointAttrIsUnknown(obj map[string]tftypes.Value, attr string) bool {
	val, ok := obj[attr]
	return ok && !val.IsKnown()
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
