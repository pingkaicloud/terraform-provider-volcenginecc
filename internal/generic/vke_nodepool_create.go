// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd.
// SPDX-License-Identifier: MPL-2.0

package generic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/volcengine/volcengine-go-sdk/volcengine/request"
	"github.com/volcengine/volcengine-go-sdk/volcengine/volcengineerr"

	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
	tfcloudcontrol "github.com/volcengine/terraform-provider-volcenginecc/internal/service/cloudcontrol"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/util"
)

const (
	vkeNodePoolListPageSize      = 20
	vkeNodePoolDiagnosticMaxPage = 25
	vkeNodePoolDiagnosticTimeout = 15 * time.Second
)

// vkeNodePoolCloudControlAPI is the minimal Cloud Control surface used by
// VKE NodePool create conflict diagnostics. *cloudcontrol.CloudControl
// satisfies it.
type vkeNodePoolCloudControlAPI interface {
	tfcloudcontrol.API
	ListResourceWithContext(ctx context.Context, input *cloudcontrol.ListResourceInput, opts ...request.Option) (*cloudcontrol.ListResourceOutput, error)
	GetResourceWithContext(ctx context.Context, input *cloudcontrol.GetResourceInput, opts ...request.Option) (*cloudcontrol.GetResourceOutput, error)
}

var _ vkeNodePoolCloudControlAPI = (*cloudcontrol.CloudControl)(nil)

type vkeNodePoolTarget struct {
	ClusterId string `json:"ClusterId"`
	Name      string `json:"Name"`
}

type vkeNodePoolSnapshot struct {
	ClusterId      string                     `json:"ClusterId"`
	NodePoolId     string                     `json:"NodePoolId"`
	Name           string                     `json:"Name"`
	Status         *vkeNodePoolStatus         `json:"Status"`
	NodeStatistics *vkeNodePoolNodeStatistics `json:"NodeStatistics"`
}

type vkeNodePoolStatus struct {
	Phase      string                 `json:"Phase"`
	Conditions []vkeNodePoolCondition `json:"Conditions"`
}

type vkeNodePoolCondition struct {
	Type string `json:"Type"`
}

type vkeNodePoolNodeStatistics struct {
	TotalCount *int `json:"TotalCount"`
}

type vkeNodePoolLookupError struct {
	operation string
	reason    string
	err       error
}

func (e *vkeNodePoolLookupError) Error() string {
	if e.err != nil {
		return fmt.Sprintf("%s %s: %v", e.operation, e.reason, e.err)
	}
	return fmt.Sprintf("%s %s", e.operation, e.reason)
}

func (e *vkeNodePoolLookupError) Unwrap() error {
	return e.err
}

type vkeNodePoolLookupResult struct {
	id    string
	snap  *vkeNodePoolSnapshot
	found bool
	err   error
}

// createVKENodePoolWithConflictDiagnostic creates a Volcengine::VKE::NodePool
// via tfcloudcontrol.Run. If creation fails with a terminal naming or existence
// conflict (such as Conflict.Name, AlreadyExists, or Duplicate), it performs a
// bounded read-only Cloud Control lookup to attach the conflicting pool's
// identifier, status phase, conditions, and total node count to the returned
// error.
//
// It intentionally never deletes or replaces the conflicting pool: Cloud
// Control GetResource does not expose VKE's CreateClientToken, so this layer
// cannot cryptographically prove ownership or distinguish a failed creation
// from an existing pool in Failed/ClusterNotRunning or Failed/ResourceCleanupFailed.
func createVKENodePoolWithConflictDiagnostic(ctx context.Context, api vkeNodePoolCloudControlAPI, op tfcloudcontrol.Operation) (*tfcloudcontrol.Result, error) {
	return createVKENodePoolWithConflictDiagnosticTimeout(ctx, api, op, vkeNodePoolDiagnosticTimeout)
}

func createVKENodePoolWithConflictDiagnosticTimeout(ctx context.Context, api vkeNodePoolCloudControlAPI, op tfcloudcontrol.Operation, diagTimeout time.Duration) (*tfcloudcontrol.Result, error) {
	result, err := tfcloudcontrol.Run(ctx, api, op)
	if err == nil || !tfcloudcontrol.IsTerminalConflictError(err) {
		return result, err
	}

	target, ok := extractVKENodePoolTarget(op.TargetState)
	if !ok {
		return nil, err
	}

	if diagTimeout <= 0 {
		diagTimeout = vkeNodePoolDiagnosticTimeout
	}
	diagCtx, cancel := context.WithTimeout(ctx, diagTimeout)
	defer cancel()

	// Run the read-only lookup under a hard caller-side deadline: the pinned
	// volcengine-go-sdk signer refreshes OIDC credentials synchronously without
	// honoring request context cancellation, so waiting solely on the SDK call
	// could exceed diagTimeout when STS times out.
	ch := make(chan vkeNodePoolLookupResult, 1)
	go func() {
		id, snap, found, lookupErr := findVKENodePoolByClusterAndName(diagCtx, api, op.Region, target.ClusterId, target.Name)
		ch <- vkeNodePoolLookupResult{id: id, snap: snap, found: found, err: lookupErr}
	}()

	var res vkeNodePoolLookupResult
	select {
	case res = <-ch:
	case <-diagCtx.Done():
		reason := "diagnostic_timeout"
		if errors.Is(diagCtx.Err(), context.Canceled) {
			reason = "context_canceled"
		}
		tflog.Warn(ctx, "Unable to inspect conflicting VKE node pool after Conflict.Name", vkeNodePoolLookupErrorLogFields(op.TypeName, &vkeNodePoolLookupError{
			operation: "lookup",
			reason:    reason,
			err:       diagCtx.Err(),
		}))
		return nil, err
	}

	if res.err != nil {
		tflog.Warn(ctx, "Unable to inspect conflicting VKE node pool after Conflict.Name", vkeNodePoolLookupErrorLogFields(op.TypeName, res.err))
		return nil, err
	}
	if !res.found {
		return nil, err
	}

	return nil, fmt.Errorf("%w (%s)", err, formatVKENodePoolConflictDiagnostic(res.id, res.snap))
}

// vkeNodePoolLookupErrorLogFields returns only allowlisted, sanitized metadata
// for diagnostic warnings so raw SDK/STS error bodies are never logged.
func vkeNodePoolLookupErrorLogFields(typeName string, err error) map[string]interface{} {
	fields := map[string]interface{}{
		"type":      typeName,
		"operation": "lookup",
	}
	var lookupErr *vkeNodePoolLookupError
	if errors.As(err, &lookupErr) {
		if lookupErr.operation != "" {
			fields["operation"] = lookupErr.operation
		}
		if lookupErr.reason != "" {
			fields["reason"] = lookupErr.reason
		}
	}
	var rf volcengineerr.RequestFailure
	if errors.As(err, &rf) {
		fields["status_code"] = rf.StatusCode()
		if code := rf.Code(); code != "" {
			fields["error_code"] = code
		}
		if reqID := rf.RequestID(); reqID != "" {
			fields["request_id"] = reqID
		}
		return fields
	}
	var ve volcengineerr.Error
	if errors.As(err, &ve) {
		if code := ve.Code(); code != "" {
			fields["error_code"] = code
		}
		return fields
	}
	if errors.Is(err, context.DeadlineExceeded) {
		fields["reason"] = "diagnostic_timeout"
	} else if errors.Is(err, context.Canceled) {
		fields["reason"] = "context_canceled"
	} else if _, hasReason := fields["reason"]; !hasReason {
		fields["reason"] = "lookup_failed"
	}
	return fields
}

func formatVKENodePoolConflictDiagnostic(existingID string, snap *vkeNodePoolSnapshot) string {
	phase := ""
	conditions := ""
	if snap != nil && snap.Status != nil {
		phase = snap.Status.Phase
		condTypes := make([]string, 0, len(snap.Status.Conditions))
		for _, cond := range snap.Status.Conditions {
			if cond.Type != "" {
				condTypes = append(condTypes, cond.Type)
			}
		}
		conditions = strings.Join(condTypes, ",")
	}
	totalNodes := "unknown"
	if snap != nil && snap.NodeStatistics != nil && snap.NodeStatistics.TotalCount != nil {
		totalNodes = strconv.Itoa(*snap.NodeStatistics.TotalCount)
	}
	return fmt.Sprintf("conflicting VKE node pool %q: phase=%q conditions=%q total_nodes=%s",
		existingID, phase, conditions, totalNodes)
}

func extractVKENodePoolTarget(targetState *map[string]any) (vkeNodePoolTarget, bool) {
	if targetState == nil || len(*targetState) == 0 {
		return vkeNodePoolTarget{}, false
	}
	raw, err := json.Marshal(*targetState)
	if err != nil {
		return vkeNodePoolTarget{}, false
	}
	var target vkeNodePoolTarget
	if err := json.Unmarshal(raw, &target); err != nil {
		return vkeNodePoolTarget{}, false
	}
	if target.ClusterId == "" || target.Name == "" {
		return vkeNodePoolTarget{}, false
	}
	return target, true
}

func findVKENodePoolByClusterAndName(ctx context.Context, api vkeNodePoolCloudControlAPI, region, clusterID, name string) (string, *vkeNodePoolSnapshot, bool, error) {
	prefix := clusterID + "|"
	// Volcengine::VKE::NodePool declares /properties/ClusterId and
	// /properties/Name as filterableProperties in its Cloud Control schema, so
	// narrow results server-side to avoid missing pools beyond the 25-page cap
	// in large multi-cluster regions, then verify exact ClusterId and Name
	// locally.
	filter := map[string]any{
		"ClusterId": clusterID,
		"Name":      name,
	}
	var nextToken *string
	seenTokens := make(map[string]struct{})

	for page := 0; page < vkeNodePoolDiagnosticMaxPage; page++ {
		if ctx.Err() != nil {
			return "", nil, false, &vkeNodePoolLookupError{operation: "ListResources", reason: "context_done", err: ctx.Err()}
		}
		out, err := api.ListResourceWithContext(ctx, &cloudcontrol.ListResourceInput{
			TypeName:   util.StringPtr(volcengineVKENodePoolType),
			RegionID:   util.StringPtr(region),
			MaxResults: vkeNodePoolListPageSize,
			NextToken:  nextToken,
			Filter:     &filter,
		})
		if err != nil {
			return "", nil, false, &vkeNodePoolLookupError{operation: "ListResources", reason: "api_error", err: err}
		}
		if out == nil {
			return "", nil, false, nil
		}

		for _, desc := range out.ResourceDescriptions {
			if desc == nil {
				continue
			}
			id := util.ToString(desc.Identifier)
			if !strings.HasPrefix(id, prefix) {
				continue
			}
			if desc.Properties != nil && *desc.Properties != "" {
				var listed vkeNodePoolSnapshot
				if json.Unmarshal([]byte(*desc.Properties), &listed) == nil {
					if listed.ClusterId != "" && listed.ClusterId != clusterID {
						continue
					}
					if listed.Name != "" && listed.Name != name {
						continue
					}
				}
			}

			snap, found, err := getVKENodePoolSnapshot(ctx, api, region, id)
			if err != nil {
				return "", nil, false, err
			}
			if !found {
				continue
			}
			if snap.ClusterId != "" && snap.ClusterId != clusterID {
				continue
			}
			if snap.Name == name {
				return id, snap, true, nil
			}
		}

		if out.NextToken == nil || *out.NextToken == "" {
			return "", nil, false, nil
		}
		if _, seen := seenTokens[*out.NextToken]; seen {
			return "", nil, false, &vkeNodePoolLookupError{operation: "ListResources", reason: "repeated_next_token"}
		}
		seenTokens[*out.NextToken] = struct{}{}
		nextToken = out.NextToken
	}
	return "", nil, false, nil
}

func getVKENodePoolSnapshot(ctx context.Context, api vkeNodePoolCloudControlAPI, region, id string) (*vkeNodePoolSnapshot, bool, error) {
	if ctx.Err() != nil {
		return nil, false, &vkeNodePoolLookupError{operation: "GetResource", reason: "context_done", err: ctx.Err()}
	}
	out, err := api.GetResourceWithContext(ctx, &cloudcontrol.GetResourceInput{
		TypeName:   util.StringPtr(volcengineVKENodePoolType),
		RegionID:   util.StringPtr(region),
		Identifier: util.StringPtr(id),
	})
	if err != nil {
		if tfcloudcontrol.IsNotFoundError(err) {
			return nil, false, nil
		}
		return nil, false, &vkeNodePoolLookupError{operation: "GetResource", reason: "api_error", err: err}
	}
	if out == nil || out.ResourceDescription == nil || out.ResourceDescription.Properties == nil || *out.ResourceDescription.Properties == "" {
		return nil, false, &vkeNodePoolLookupError{operation: "GetResource", reason: "empty_properties"}
	}
	var snap vkeNodePoolSnapshot
	if err := json.Unmarshal([]byte(*out.ResourceDescription.Properties), &snap); err != nil {
		return nil, false, &vkeNodePoolLookupError{operation: "GetResource", reason: "unmarshal_properties", err: err}
	}
	return &snap, true, nil
}
