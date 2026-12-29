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

var vpcEndpointZoneIPAttrToCC = [][2]string{
	{plVpcEndpointPrivateIPv4Attr, plVpcEndpointCCPrivateIPv4},
	{plVpcEndpointPrivateIPv6Attr, plVpcEndpointCCPrivateIPv6},
}

// normalizePrivateLinkVpcEndpointZonesPlan correlates VpcEndpoint zones by
// explicit (zone_id, subnet_id) identity during ModifyPlan so cloud readback
// order differences or zone additions/replacements never cross-wire prior
// private IPs across AZs.
//
// Following collection_identity_plan.go's safe-degradation contract:
//   - If any configured zone element is null, omits or sets an empty zone_id or
//     subnet_id, or duplicates a (zone_id, subnet_id) key, preserve the
//     Framework plan untouched rather than guessing.
//   - If all elements have non-null/non-empty identity shape but any element or
//     identity field is Unknown at plan time, mark omitted IP fields Unknown so
//     apply-time refinement is always monotonic regardless of how unknowns
//     resolve (including to duplicates, empty strings, or null).
func normalizePrivateLinkVpcEndpointZonesPlan(config, state, plan tftypes.Value) (tftypes.Value, error) {
	if config.IsNull() || !config.IsKnown() || state.IsNull() || !state.IsKnown() || plan.IsNull() || !plan.IsKnown() {
		return plan, nil
	}
	planZones, ok := privateLinkObjectAttr(plan, plVpcEndpointZonesAttr)
	if !ok || planZones.IsNull() || !planZones.IsKnown() {
		return plan, nil
	}

	ipv6AllocationPossible := vpcEndpointHasIPv6(plan, true) && !vpcEndpointHasIPv6(state, false)

	configZones, hasConfigZones := privateLinkObjectAttr(config, plVpcEndpointZonesAttr)
	if !hasConfigZones || !configZones.IsKnown() {
		return plan, nil
	}
	// When configuration omits zones completely while enabling IPv6,
	// UseStateForUnknown restores prior zones with empty/null IPv6 addresses;
	// mark those empty/null IPv6 addresses Unknown so allocation reads back.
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

	hasUnknownIdentity := false
	cfgObjs := make([]map[string]tftypes.Value, len(configElements))
	for i, elem := range configElements {
		if elem.IsNull() {
			return plan, nil
		}
		if !elem.IsKnown() {
			hasUnknownIdentity = true
			continue
		}
		var obj map[string]tftypes.Value
		if err := elem.As(&obj); err != nil {
			return plan, err
		}
		zoneVal, hasZone := obj[plVpcEndpointZoneIDAttr]
		subnetVal, hasSubnet := obj[plVpcEndpointSubnetIDAttr]
		if !hasZone || !hasSubnet ||
			vpcEndpointStringNullOrEmpty(zoneVal) ||
			vpcEndpointStringNullOrEmpty(subnetVal) {
			return plan, nil
		}
		if !zoneVal.IsKnown() || !subnetVal.IsKnown() {
			hasUnknownIdentity = true
		}
		cfgObjs[i] = obj
	}

	if hasUnknownIdentity {
		return markVpcEndpointConfigOmittedIPsUnknown(plan, planZones, configElements, cfgObjs)
	}

	// Verify unique (zone_id, subnet_id) across config; degrade safely on duplicates.
	cfgKeys := make([]vpcEndpointZoneKey, len(cfgObjs))
	cfgSeen := make(map[vpcEndpointZoneKey]bool, len(cfgObjs))
	for i, obj := range cfgObjs {
		key, ok := vpcEndpointZoneKeyFromObject(obj)
		if !ok || cfgSeen[key] {
			return plan, nil
		}
		cfgSeen[key] = true
		cfgKeys[i] = key
	}

	stateZones, hasStateZones := privateLinkObjectAttr(state, plVpcEndpointZonesAttr)
	stateByKey := make(map[vpcEndpointZoneKey]map[string]tftypes.Value)
	stateAmbiguous := make(map[vpcEndpointZoneKey]bool)
	if hasStateZones && !stateZones.IsNull() && stateZones.IsKnown() {
		var stateElements []tftypes.Value
		if err := stateZones.As(&stateElements); err != nil {
			return plan, err
		}
		for _, elem := range stateElements {
			if elem.IsNull() || !elem.IsKnown() {
				continue
			}
			var obj map[string]tftypes.Value
			if err := elem.As(&obj); err != nil {
				return plan, err
			}
			key, ok := vpcEndpointZoneKeyFromObject(obj)
			if !ok {
				continue
			}
			if _, exists := stateByKey[key]; exists {
				stateAmbiguous[key] = true
				delete(stateByKey, key)
				continue
			}
			if !stateAmbiguous[key] {
				stateByKey[key] = obj
			}
		}
	}

	normalizedElements := make([]tftypes.Value, 0, len(configElements))
	for i, cfgElem := range configElements {
		cfgObj := cfgObjs[i]
		elemObj := make(map[string]tftypes.Value, len(cfgObj))
		maps.Copy(elemObj, cfgObj)

		priorObj, matched := stateByKey[cfgKeys[i]]
		if matched {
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
			// New zone, replaced subnet, or ambiguous prior key: never inherit
			// IPs from another zone by slice index.
			for _, field := range []string{plVpcEndpointPrivateIPv4Attr, plVpcEndpointPrivateIPv6Attr} {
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

func markVpcEndpointConfigOmittedIPsUnknown(
	plan, planZones tftypes.Value,
	configElements []tftypes.Value,
	cfgObjs []map[string]tftypes.Value,
) (tftypes.Value, error) {
	updated := make([]tftypes.Value, 0, len(configElements))
	for i, elem := range configElements {
		if cfgObjs[i] == nil {
			updated = append(updated, elem)
			continue
		}
		copied := make(map[string]tftypes.Value, len(cfgObjs[i]))
		maps.Copy(copied, cfgObjs[i])
		for _, field := range []string{plVpcEndpointPrivateIPv4Attr, plVpcEndpointPrivateIPv6Attr} {
			if val, ok := copied[field]; ok && val.IsNull() {
				copied[field] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
			}
		}
		updated = append(updated, tftypes.NewValue(elem.Type(), copied))
	}
	return setVpcEndpointRootAttr(plan, plVpcEndpointZonesAttr, tftypes.NewValue(planZones.Type(), updated))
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

// alignPrivateLinkVpcEndpointZones aligns planned Zones against current's live
// cloud order by unique (ZoneId, SubnetId) without ever reordering current
// Zones, and strips JSON nil fields inside Zone objects so live null vs absent
// properties do not trigger false diffs.
func alignPrivateLinkVpcEndpointZones(current, planned string) (string, string, bool, error) {
	currentDocument, plannedDocument, currentZones, plannedZones, ok, err := parseVpcEndpointZoneDocs(current, planned)
	if err != nil {
		return "", "", false, err
	}
	if !ok {
		return current, planned, false, nil
	}

	currentChanged := stripNilZoneFields(currentZones)
	plannedChanged := stripNilZoneFields(plannedZones)
	matchedCurrent := matchVpcEndpointJSONZonesByKey(plannedZones, currentZones)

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
// comparison documents:
//  1. Aligns omitted Unknown IP fields from planRaw with the live cloud value
//     (whether "" or an already-allocated address on a stale plan) in the local
//     patch copy so Update never emits spurious remove patches.
//  2. When an update combines matched-survivor edits with zone membership
//     changes (len(current) != len(planned)), emits a two-stage concatenated
//     patch so mattbaird/jsonpatch edits survivors in place instead of removing
//     and re-adding them.
func patchPrivateLinkVpcEndpointDocument(current, planned string, planRaw tftypes.Value) (string, error) {
	_, plannedDocument, currentZones, plannedZones, ok, err := parseVpcEndpointZoneDocs(current, planned)
	if err != nil {
		return "", err
	}
	if !ok {
		return patchDocument(current, planned)
	}

	matchedCurrent := matchVpcEndpointJSONZonesByKey(plannedZones, currentZones)
	unknownsByKey := extractPlanUnknownZoneFields(planRaw)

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
		key, ok := vpcEndpointJSONZoneKey(planMap)
		if !ok {
			continue
		}
		for ccField := range unknownsByKey[key] {
			if _, hasPlan := planMap[ccField]; hasPlan {
				continue
			}
			if curVal, hasCur := curMap[ccField]; hasCur {
				planMap[ccField] = curVal
			}
		}
	}

	finalBytes, err := json.Marshal(plannedDocument)
	if err != nil {
		return "", err
	}
	if len(currentZones) == len(plannedZones) {
		return patchDocument(current, string(finalBytes))
	}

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
	if !survivorEdited {
		return patchDocument(current, string(finalBytes))
	}

	intermediateDocument := make(map[string]any, len(plannedDocument))
	maps.Copy(intermediateDocument, plannedDocument)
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
	out, err := json.Marshal(append(stage1Ops, stage2Ops...))
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// stripPrivateLinkVpcEndpointUnknownZoneFields prepares a copy of cmpRemote
// for target-state equality checking during handleReplayedUpdate, ignoring zone
// IP fields explicitly marked Unknown in planRaw (cloud auto-allocated) while
// preserving strict verification of all explicitly configured fields.
func stripPrivateLinkVpcEndpointUnknownZoneFields(cmpRemote, cmpTarget string, planRaw tftypes.Value) (string, error) {
	unknownsByKey := extractPlanUnknownZoneFields(planRaw)
	if len(unknownsByKey) == 0 {
		return cmpRemote, nil
	}

	remoteDoc, _, remoteZones, targetZones, ok, err := parseVpcEndpointZoneDocs(cmpRemote, cmpTarget)
	if err != nil {
		return "", err
	}
	if !ok {
		return cmpRemote, nil
	}

	matchedRemote := matchVpcEndpointJSONZonesByKey(targetZones, remoteZones)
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
		key, ok := vpcEndpointJSONZoneKey(targetMap)
		if !ok {
			continue
		}
		for ccField := range unknownsByKey[key] {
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

func matchVpcEndpointJSONZonesByKey(plannedZones, currentZones []any) []int {
	matched := make([]int, len(plannedZones))
	for i := range matched {
		matched[i] = -1
	}

	planKeyCounts := make(map[vpcEndpointZoneKey]int, len(plannedZones))
	for _, raw := range plannedZones {
		if m, ok := raw.(map[string]any); ok {
			if key, ok := vpcEndpointJSONZoneKey(m); ok {
				planKeyCounts[key]++
			}
		}
	}
	curByKey := make(map[vpcEndpointZoneKey]int, len(currentZones))
	curAmbiguous := make(map[vpcEndpointZoneKey]bool)
	for ci, raw := range currentZones {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		key, ok := vpcEndpointJSONZoneKey(m)
		if !ok {
			continue
		}
		if _, exists := curByKey[key]; exists {
			curAmbiguous[key] = true
			delete(curByKey, key)
			continue
		}
		if !curAmbiguous[key] {
			curByKey[key] = ci
		}
	}
	for pi, raw := range plannedZones {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		key, ok := vpcEndpointJSONZoneKey(m)
		if !ok || planKeyCounts[key] != 1 || curAmbiguous[key] {
			continue
		}
		if ci, exists := curByKey[key]; exists {
			matched[pi] = ci
		}
	}
	return matched
}

func extractPlanUnknownZoneFields(planRaw tftypes.Value) map[vpcEndpointZoneKey]map[string]bool {
	planZones, ok := privateLinkObjectAttr(planRaw, plVpcEndpointZonesAttr)
	if !ok || planZones.IsNull() || !planZones.IsKnown() {
		return nil
	}
	var elements []tftypes.Value
	if err := planZones.As(&elements); err != nil {
		return nil
	}
	result := make(map[vpcEndpointZoneKey]map[string]bool)
	seen := make(map[vpcEndpointZoneKey]bool, len(elements))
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
		if seen[key] {
			delete(result, key)
			continue
		}
		seen[key] = true
		for _, pair := range vpcEndpointZoneIPAttrToCC {
			if val, exists := obj[pair[0]]; exists && !val.IsKnown() {
				if result[key] == nil {
					result[key] = make(map[string]bool)
				}
				result[key][pair[1]] = true
			}
		}
	}
	return result
}

func parseVpcEndpointZoneDocs(left, right string) (map[string]any, map[string]any, []any, []any, bool, error) {
	leftDoc := map[string]any{}
	if err := json.Unmarshal([]byte(left), &leftDoc); err != nil {
		return nil, nil, nil, nil, false, err
	}
	rightDoc := map[string]any{}
	if err := json.Unmarshal([]byte(right), &rightDoc); err != nil {
		return nil, nil, nil, nil, false, err
	}
	leftZones, okLeft := leftDoc[plVpcEndpointCCZones].([]any)
	rightZones, okRight := rightDoc[plVpcEndpointCCZones].([]any)
	if !okLeft || !okRight {
		return leftDoc, rightDoc, nil, nil, false, nil
	}
	return leftDoc, rightDoc, leftZones, rightZones, true, nil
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

func vpcEndpointJSONZoneKey(m map[string]any) (vpcEndpointZoneKey, bool) {
	if m == nil {
		return vpcEndpointZoneKey{}, false
	}
	zoneID, ok1 := m[plVpcEndpointCCZoneID].(string)
	subnetID, ok2 := m[plVpcEndpointCCSubnetID].(string)
	if !ok1 || !ok2 || zoneID == "" || subnetID == "" {
		return vpcEndpointZoneKey{}, false
	}
	return vpcEndpointZoneKey{zoneID: zoneID, subnetID: subnetID}, true
}

func vpcEndpointZoneKeyFromObject(obj map[string]tftypes.Value) (vpcEndpointZoneKey, bool) {
	zoneID, ok1 := vpcEndpointKnownString(obj[plVpcEndpointZoneIDAttr])
	subnetID, ok2 := vpcEndpointKnownString(obj[plVpcEndpointSubnetIDAttr])
	if !ok1 || !ok2 || zoneID == "" || subnetID == "" {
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

func vpcEndpointHasIPv6(root tftypes.Value, unknownAsTrue bool) bool {
	versions, ok := privateLinkObjectAttr(root, plVpcEndpointIPAddressVersionsAttr)
	if !ok || versions.IsNull() {
		return false
	}
	if !versions.IsKnown() {
		return unknownAsTrue
	}
	var items []tftypes.Value
	if err := versions.As(&items); err != nil {
		return false
	}
	for _, item := range items {
		if !item.IsKnown() {
			if unknownAsTrue {
				return true
			}
			continue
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
