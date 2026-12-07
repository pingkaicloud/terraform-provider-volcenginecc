// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd.
// SPDX-License-Identifier: MPL-2.0

package generic

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/volcengine/volcengine-go-sdk/volcengine/request"
	"github.com/volcengine/volcengine-go-sdk/volcengine/response"
	"github.com/volcengine/volcengine-go-sdk/volcengine/volcengineerr"

	"github.com/volcengine/terraform-provider-volcenginecc/internal/base"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
	tfcloudcontrol "github.com/volcengine/terraform-provider-volcenginecc/internal/service/cloudcontrol"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/util"
)

type fakeVKENodePoolCC struct {
	mu sync.Mutex

	createByToken  map[string]cloudcontrol.ProgressEvent
	createVerdicts []cloudcontrol.ProgressEvent
	createErrs     []error
	createTokens   []string

	listPages   []*cloudcontrol.ListResourceOutput
	listErr     error
	listBlock   <-chan struct{}
	listCalls   int
	listFilters []map[string]any

	getProps map[string]string
	getErrs  map[string]error
	getCalls []string
}

func newFakeVKENodePoolCC() *fakeVKENodePoolCC {
	return &fakeVKENodePoolCC{
		createByToken: map[string]cloudcontrol.ProgressEvent{},
		getProps:      map[string]string{},
		getErrs:       map[string]error{},
	}
}

func (f *fakeVKENodePoolCC) CreateResourceWithContext(_ context.Context, in *cloudcontrol.CreateResourceInput, _ ...request.Option) (*cloudcontrol.CreateResourceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tok := util.ToString(in.ClientToken)
	f.createTokens = append(f.createTokens, tok)
	if len(f.createErrs) > 0 {
		err := f.createErrs[0]
		f.createErrs = f.createErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	if ev, ok := f.createByToken[tok]; ok {
		return &cloudcontrol.CreateResourceOutput{
			Metadata:      &response.ResponseMetadata{RequestId: "req-create-replay"},
			ProgressEvent: ev,
		}, nil
	}
	if len(f.createVerdicts) == 0 {
		panic("fakeVKENodePoolCC: no create verdict left for token " + tok)
	}
	ev := f.createVerdicts[0]
	f.createVerdicts = f.createVerdicts[1:]
	f.createByToken[tok] = ev
	return &cloudcontrol.CreateResourceOutput{
		Metadata:      &response.ResponseMetadata{RequestId: "req-create"},
		ProgressEvent: ev,
	}, nil
}

func (f *fakeVKENodePoolCC) UpdateResourceWithContext(_ context.Context, _ *cloudcontrol.UpdateResourceInput, _ ...request.Option) (*cloudcontrol.UpdateResourceOutput, error) {
	panic("unexpected UpdateResourceWithContext")
}

func (f *fakeVKENodePoolCC) DeleteResourceWithContext(_ context.Context, _ *cloudcontrol.DeleteResourceInput, _ ...request.Option) (*cloudcontrol.DeleteResourceOutput, error) {
	panic("unexpected DeleteResourceWithContext: create diagnostic must be strictly read-only")
}

func (f *fakeVKENodePoolCC) GetTaskWithContext(_ context.Context, _ *cloudcontrol.GetTaskInput, _ ...request.Option) (*cloudcontrol.GetTaskOutput, error) {
	panic("unexpected GetTaskWithContext")
}

func (f *fakeVKENodePoolCC) ListResourceWithContext(_ context.Context, in *cloudcontrol.ListResourceInput, _ ...request.Option) (*cloudcontrol.ListResourceOutput, error) {
	f.mu.Lock()
	block := f.listBlock
	f.listCalls++
	if in != nil && in.Filter != nil {
		copied := make(map[string]any, len(*in.Filter))
		for k, v := range *in.Filter {
			copied[k] = v
		}
		f.listFilters = append(f.listFilters, copied)
	} else {
		f.listFilters = append(f.listFilters, nil)
	}
	listErr := f.listErr
	pages := f.listPages
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	if listErr != nil {
		return nil, listErr
	}
	if len(pages) == 0 {
		return &cloudcontrol.ListResourceOutput{}, nil
	}
	idx := 0
	if in.NextToken != nil && *in.NextToken == "page-2" && len(pages) > 1 {
		idx = 1
	}
	return pages[idx], nil
}

func (f *fakeVKENodePoolCC) GetResourceWithContext(_ context.Context, in *cloudcontrol.GetResourceInput, _ ...request.Option) (*cloudcontrol.GetResourceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := util.ToString(in.Identifier)
	f.getCalls = append(f.getCalls, id)
	if err, ok := f.getErrs[id]; ok {
		return nil, err
	}
	props, ok := f.getProps[id]
	if !ok {
		return nil, volcengineerr.New("InvalidNodePool.NotFound", "not found", nil)
	}
	return &cloudcontrol.GetResourceOutput{
		ResourceDescription: &cloudcontrol.ResourceDescriptionForGetResourceOutput{
			Identifier: util.StringPtr(id),
			Properties: util.StringPtr(props),
		},
	}, nil
}

func successCCEvent(taskID, id string) cloudcontrol.ProgressEvent {
	return cloudcontrol.ProgressEvent{
		OperationStatus: util.StringPtr(base.SUCCESS),
		TaskID:          util.StringPtr(taskID),
		Identifier:      util.StringPtr(id),
		EventTime:       time.Now(),
	}
}

func failedCCEvent(taskID, code, message string, t time.Time) cloudcontrol.ProgressEvent {
	return cloudcontrol.ProgressEvent{
		OperationStatus: util.StringPtr(base.FAILED),
		TaskID:          util.StringPtr(taskID),
		ErrorCode:       util.StringPtr(code),
		StatusMessage:   util.StringPtr(message),
		EventTime:       t,
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

func fastNodePoolTiming() *tfcloudcontrol.Timing {
	return &tfcloudcontrol.Timing{
		InitialPoll:         time.Millisecond,
		PollInterval:        time.Millisecond,
		InitialBackoff:      time.Millisecond,
		MaxBackoff:          2 * time.Millisecond,
		MaxAttempts:         4,
		ReplaySkew:          time.Second,
		MaxTaskPollFailures: 3,
	}
}

func sampleNodePoolCreateOp(stableToken string) tfcloudcontrol.Operation {
	state := map[string]any{
		"ClusterId": "cd-1",
		"Name":      "pool-admin",
	}
	return tfcloudcontrol.Operation{
		Kind:        tfcloudcontrol.OperationCreate,
		TypeName:    volcengineVKENodePoolType,
		Region:      "cn-beijing",
		TargetState: &state,
		StableToken: stableToken,
		Timing:      fastNodePoolTiming(),
	}
}

func TestCreateVKENodePoolSuccessSkipsDiagnosticLookup(t *testing.T) {
	t.Parallel()
	f := newFakeVKENodePoolCC()
	stable := tfcloudcontrol.CreateOperationToken(volcengineVKENodePoolType, "uid-ok")
	f.createVerdicts = []cloudcontrol.ProgressEvent{
		successCCEvent("task-ok", "cd-1|pd-ok"),
	}

	res, err := createVKENodePoolWithConflictDiagnostic(context.Background(), f, sampleNodePoolCreateOp(stable))
	if err != nil {
		t.Fatalf("createVKENodePoolWithConflictDiagnostic() error = %v", err)
	}
	if util.ToString(res.Event.Identifier) != "cd-1|pd-ok" {
		t.Fatalf("identifier = %q, want cd-1|pd-ok", util.ToString(res.Event.Identifier))
	}
	if f.listCalls != 0 || len(f.getCalls) != 0 {
		t.Fatalf("happy path must not call List/Get: list=%d get=%v", f.listCalls, f.getCalls)
	}
}

func TestCreateVKENodePoolNonConflictErrorSkipsDiagnosticLookup(t *testing.T) {
	t.Parallel()
	f := newFakeVKENodePoolCC()
	stable := tfcloudcontrol.CreateOperationToken(volcengineVKENodePoolType, "uid-quota")
	f.createVerdicts = []cloudcontrol.ProgressEvent{
		failedCCEvent("task-quota", "QuotaExceeded", "QuotaExceeded: group-max-number reached", time.Now()),
	}

	_, err := createVKENodePoolWithConflictDiagnostic(context.Background(), f, sampleNodePoolCreateOp(stable))
	if err == nil || !strings.Contains(err.Error(), "QuotaExceeded") {
		t.Fatalf("error = %v, want QuotaExceeded", err)
	}
	if f.listCalls != 0 || len(f.getCalls) != 0 {
		t.Fatalf("non-conflict error must not call List/Get: list=%d get=%v", f.listCalls, f.getCalls)
	}
}

func TestCreateVKENodePoolConflictNameEnrichesDiagnosticAndPreservesPrior(t *testing.T) {
	t.Parallel()
	f := newFakeVKENodePoolCC()
	stable := tfcloudcontrol.CreateOperationToken(volcengineVKENodePoolType, "uid-conflict")
	old := time.Now().Add(-10 * time.Minute)
	f.createByToken[stable] = failedCCEvent("task-quota", "QuotaExceeded", "QuotaExceeded: auto_scaling group-max-number reached", old)
	f.createVerdicts = []cloudcontrol.ProgressEvent{
		failedCCEvent("task-conflict", "ResourceConflict", "ResourceConflict: Conflict.Name: The specified name conflicts with existing NodePool.", time.Now()),
	}
	f.listPages = []*cloudcontrol.ListResourceOutput{
		{
			ResourceDescriptions: []*cloudcontrol.ResourceDescriptionForListResourceOutput{
				{Identifier: util.StringPtr("cd-other|pd-1")},
				{Identifier: util.StringPtr("cd-1|pd-other-name"), Properties: util.StringPtr(`{"ClusterId":"cd-1","Name":"other-pool"}`)},
			},
			NextToken: util.StringPtr("page-2"),
		},
		{
			ResourceDescriptions: []*cloudcontrol.ResourceDescriptionForListResourceOutput{
				{Identifier: util.StringPtr("cd-1|pd-failed"), Properties: util.StringPtr(`{"ClusterId":"cd-1","Name":"pool-admin"}`)},
			},
		},
	}
	f.getProps["cd-1|pd-failed"] = mustJSON(t, map[string]any{
		"ClusterId":  "cd-1",
		"NodePoolId": "pd-failed",
		"Name":       "pool-admin",
		"Status": map[string]any{
			"Phase":      "Failed",
			"Conditions": []map[string]any{{"Type": "Unknown"}},
		},
		"NodeStatistics": map[string]any{
			"TotalCount": 0,
		},
	})

	_, err := createVKENodePoolWithConflictDiagnostic(context.Background(), f, sampleNodePoolCreateOp(stable))
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !tfcloudcontrol.IsNameConflictError(err) {
		t.Fatalf("wrapped error must still satisfy IsNameConflictError: %v", err)
	}
	var opErr *tfcloudcontrol.OperationError
	if !errors.As(err, &opErr) || opErr.Prior == nil || opErr.Prior.ErrorCode != "QuotaExceeded" {
		t.Fatalf("wrapped error must preserve OperationError and Prior: %v", err)
	}
	msg := err.Error()
	for _, want := range []string{
		"Conflict.Name",
		"prior_failure:",
		"QuotaExceeded",
		`conflicting VKE node pool "cd-1|pd-failed"`,
		`phase="Failed"`,
		`conditions="Unknown"`,
		"total_nodes=0",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q missing %q", msg, want)
		}
	}
	if len(f.getCalls) != 1 || f.getCalls[0] != "cd-1|pd-failed" {
		t.Fatalf("getCalls = %v, want only [cd-1|pd-failed]", f.getCalls)
	}
	if len(f.createTokens) != 2 {
		t.Fatalf("createTokens = %v, want 2 (replayed stable + single fresh attempt)", f.createTokens)
	}
	if len(f.listFilters) == 0 || f.listFilters[0]["ClusterId"] != "cd-1" || f.listFilters[0]["Name"] != "pool-admin" {
		t.Fatalf("ListResources must pass ClusterId and Name server-side filter, got %+v", f.listFilters)
	}
}

func TestFindVKENodePoolServerFilterNarrowsLargeRegionAndVerifiesExactNameLocally(t *testing.T) {
	t.Parallel()
	f := newFakeVKENodePoolCC()
	// Simulate server-side Name filter returning both a fuzzy-matched sibling
	// name ("pool-admin-alt0") and the exact target ("pool-admin") on page 1,
	// even though the region has >500 total pools.
	f.listPages = []*cloudcontrol.ListResourceOutput{{
		ResourceDescriptions: []*cloudcontrol.ResourceDescriptionForListResourceOutput{
			{Identifier: util.StringPtr("cd-1|pd-fuzzy")},
			{Identifier: util.StringPtr("cd-1|pd-exact")},
		},
	}}
	f.getProps["cd-1|pd-fuzzy"] = mustJSON(t, map[string]any{
		"ClusterId":  "cd-1",
		"NodePoolId": "pd-fuzzy",
		"Name":       "pool-admin-alt0",
		"Status":     map[string]any{"Phase": "Running"},
	})
	f.getProps["cd-1|pd-exact"] = mustJSON(t, map[string]any{
		"ClusterId":  "cd-1",
		"NodePoolId": "pd-exact",
		"Name":       "pool-admin",
		"Status":     map[string]any{"Phase": "Failed", "Conditions": []map[string]any{{"Type": "Unknown"}}},
		"NodeStatistics": map[string]any{
			"TotalCount": 0,
		},
	})

	id, snap, found, err := findVKENodePoolByClusterAndName(context.Background(), f, "cn-beijing", "cd-1", "pool-admin")
	if err != nil || !found || id != "cd-1|pd-exact" || snap == nil || snap.Name != "pool-admin" {
		t.Fatalf("got id=%q found=%t snap=%+v err=%v, want cd-1|pd-exact", id, found, snap, err)
	}
	if len(f.listFilters) != 1 || f.listFilters[0]["ClusterId"] != "cd-1" || f.listFilters[0]["Name"] != "pool-admin" {
		t.Fatalf("listFilters = %+v, want ClusterId=cd-1 Name=pool-admin", f.listFilters)
	}
}

func TestCreateVKENodePoolSyncHTTP409EnrichesDiagnosticAndPreservesPrior(t *testing.T) {
	t.Parallel()
	f := newFakeVKENodePoolCC()
	stable := tfcloudcontrol.CreateOperationToken(volcengineVKENodePoolType, "uid-sync-409")
	old := time.Now().Add(-10 * time.Minute)
	f.createByToken[stable] = failedCCEvent("task-quota", "QuotaExceeded", "QuotaExceeded: group-max-number", old)
	f.createErrs = []error{
		nil,
		volcengineerr.NewRequestFailure(
			volcengineerr.New("ResourceConflict", "ResourceConflict: Conflict.Name: exists", nil),
			409,
			"req-409",
		),
	}
	f.listPages = []*cloudcontrol.ListResourceOutput{{
		ResourceDescriptions: []*cloudcontrol.ResourceDescriptionForListResourceOutput{
			{Identifier: util.StringPtr("cd-1|pd-vanished")},
			{Identifier: util.StringPtr("cd-1|pd-running")},
		},
	}}
	f.getProps["cd-1|pd-running"] = mustJSON(t, map[string]any{
		"ClusterId":  "cd-1",
		"NodePoolId": "pd-running",
		"Name":       "pool-admin",
		"Status": map[string]any{
			"Phase":      "Running",
			"Conditions": []map[string]any{{"Type": "ProgressingOk"}},
		},
		"NodeStatistics": map[string]any{
			"TotalCount": 2,
		},
	})

	_, err := createVKENodePoolWithConflictDiagnostic(context.Background(), f, sampleNodePoolCreateOp(stable))
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !tfcloudcontrol.IsNameConflictError(err) {
		t.Fatalf("expected IsNameConflictError=true, got %v", err)
	}
	msg := err.Error()
	for _, want := range []string{
		"prior_failure:",
		"QuotaExceeded",
		`conflicting VKE node pool "cd-1|pd-running"`,
		`phase="Running"`,
		`conditions="ProgressingOk"`,
		"total_nodes=2",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q missing %q", msg, want)
		}
	}
}

func TestCreateVKENodePoolLookupErrorReturnsOriginalConflictError(t *testing.T) {
	t.Parallel()
	f := newFakeVKENodePoolCC()
	stable := tfcloudcontrol.CreateOperationToken(volcengineVKENodePoolType, "uid-list-err")
	f.createVerdicts = []cloudcontrol.ProgressEvent{
		failedCCEvent("task-conflict", "ResourceConflict", "ResourceConflict: Conflict.Name: exists", time.Now()),
	}
	f.listErr = errors.New("throttled")

	_, err := createVKENodePoolWithConflictDiagnostic(context.Background(), f, sampleNodePoolCreateOp(stable))
	if err == nil || !tfcloudcontrol.IsNameConflictError(err) {
		t.Fatalf("error = %v, want original Conflict.Name error", err)
	}
	if strings.Contains(err.Error(), "throttled") || strings.Contains(err.Error(), "conflicting VKE node pool") {
		t.Fatalf("lookup error must not replace or pollute original error: %v", err)
	}
}

func TestFindVKENodePoolGuardsRepeatedNextToken(t *testing.T) {
	t.Parallel()
	f := newFakeVKENodePoolCC()
	f.listPages = []*cloudcontrol.ListResourceOutput{{
		NextToken: util.StringPtr("stuck-token"),
	}}

	_, _, found, err := findVKENodePoolByClusterAndName(context.Background(), f, "cn-beijing", "cd-1", "pool-admin")
	if err == nil || found || !strings.Contains(err.Error(), "repeated_next_token") {
		t.Fatalf("got found=%t err=%v, want repeated_next_token error", found, err)
	}
}

func TestCreateVKENodePoolDiagnosticEnforcesHardDeadlineWhenSDKBlocks(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	defer close(release)

	f := newFakeVKENodePoolCC()
	stable := tfcloudcontrol.CreateOperationToken(volcengineVKENodePoolType, "uid-timeout")
	f.createVerdicts = []cloudcontrol.ProgressEvent{
		failedCCEvent("task-conflict", "ResourceConflict", "ResourceConflict: Conflict.Name: exists", time.Now()),
	}
	f.listBlock = release

	start := time.Now()
	_, err := createVKENodePoolWithConflictDiagnosticTimeout(context.Background(), f, sampleNodePoolCreateOp(stable), 30*time.Millisecond)
	elapsed := time.Since(start)
	if err == nil || !tfcloudcontrol.IsNameConflictError(err) {
		t.Fatalf("error = %v, want original Conflict.Name error", err)
	}
	if elapsed > time.Second {
		t.Fatalf("diagnostic lookup overran hard deadline: elapsed=%v", elapsed)
	}
}

func TestVKENodePoolLookupErrorLogFieldsSanitizesRawSTSBody(t *testing.T) {
	t.Parallel()
	stsErr := &vkeNodePoolLookupError{
		operation: "ListResources",
		reason:    "api_error",
		err:       errors.New(`sts error: {"ResponseMetadata":{"Error":{"Message":"secret-token-body-must-not-log"}}}`),
	}
	fields := vkeNodePoolLookupErrorLogFields(volcengineVKENodePoolType, stsErr)
	if fields["operation"] != "ListResources" || fields["reason"] != "api_error" {
		t.Fatalf("unexpected log fields: %+v", fields)
	}
	for k, v := range fields {
		if strings.Contains(strings.ToLower(k), "error") && k != "error_code" {
			t.Fatalf("unexpected raw error field %q=%v", k, v)
		}
		if s, ok := v.(string); ok && strings.Contains(s, "secret-token-body") {
			t.Fatalf("raw STS body leaked into log field %q=%q", k, s)
		}
	}

	rfErr := &vkeNodePoolLookupError{
		operation: "GetResource",
		reason:    "api_error",
		err: volcengineerr.NewRequestFailure(
			volcengineerr.New("Throttling", "raw body with sensitive detail", nil),
			429,
			"req-429",
		),
	}
	rfFields := vkeNodePoolLookupErrorLogFields(volcengineVKENodePoolType, rfErr)
	if rfFields["operation"] != "GetResource" || rfFields["status_code"] != 429 || rfFields["error_code"] != "Throttling" || rfFields["request_id"] != "req-429" {
		t.Fatalf("unexpected RequestFailure log fields: %+v", rfFields)
	}
	for k, v := range rfFields {
		if s, ok := v.(string); ok && strings.Contains(s, "sensitive detail") {
			t.Fatalf("RequestFailure message leaked into log field %q=%q", k, s)
		}
	}
}
