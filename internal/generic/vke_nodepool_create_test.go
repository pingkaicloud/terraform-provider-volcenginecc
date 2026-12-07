// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd.
// SPDX-License-Identifier: MPL-2.0

package generic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/volcengine/volcengine-go-sdk/volcengine"
	"github.com/volcengine/volcengine-go-sdk/volcengine/credentials"
	"github.com/volcengine/volcengine-go-sdk/volcengine/request"
	"github.com/volcengine/volcengine-go-sdk/volcengine/response"
	"github.com/volcengine/volcengine-go-sdk/volcengine/session"
	"github.com/volcengine/volcengine-go-sdk/volcengine/volcengineerr"

	"github.com/volcengine/terraform-provider-volcenginecc/internal/base"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
	tfcloudcontrol "github.com/volcengine/terraform-provider-volcenginecc/internal/service/cloudcontrol"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/tfresource"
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

func TestCreateVKENodePoolRealSDKFullHandlerFailedFormat(t *testing.T) {
	t.Parallel()
	const (
		fullConflictNameMsg = "an error occurred when calling CreateResource operation: Volcengine::VKE::NodePool Handler returned status FAILED: ResourceConflict: Conflict.Name: The specified name conflicts with existing NodePool.(HandlerErrorCode: ResourceConflict)"
		fullDuplicateMsg    = "an error occurred when calling CreateResource operation: Volcengine::VKE::NodePool Handler returned status FAILED: ResourceConflict: Duplicate: The specified name already exists.(HandlerErrorCode: ResourceConflict)"
	)

	cases := map[string]struct {
		asyncMode     bool
		message       string
		expectNameHit bool
	}{
		"sync HTTP 409 full Handler returned status FAILED Conflict.Name": {
			asyncMode:     false,
			message:       fullConflictNameMsg,
			expectNameHit: true,
		},
		"async GetTask full Handler returned status FAILED Conflict.Name": {
			asyncMode:     true,
			message:       fullConflictNameMsg,
			expectNameHit: true,
		},
		"sync HTTP 409 full Handler returned status FAILED Duplicate": {
			asyncMode:     false,
			message:       fullDuplicateMsg,
			expectNameHit: false,
		},
		"sync HTTP 409 standalone HandlerErrorCode Duplicate line": {
			asyncMode:     false,
			message:       "The specified name already exists in cluster.\n(HandlerErrorCode: Duplicate)",
			expectNameHit: false,
		},
		"async GetTask unicode before Handler returned status FAILED Conflict.Name": {
			asyncMode:     true,
			message:       "an error occurred when calling CreateResource operation: Volcengine::VKE::ẞNodePool Handler returned status FAILED: ResourceConflict: Conflict.Name: The specified name conflicts with existing NodePool.(HandlerErrorCode: ResourceConflict)",
			expectNameHit: true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var (
				mu           sync.Mutex
				createCalls  int
				getTaskCalls int
				listCalls    int
				getCalls     int
				gotFilter    map[string]any
			)
			poolProps := mustJSON(t, map[string]any{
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

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				action := r.URL.Query().Get("Action")
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				w.Header().Set("Content-Type", "application/json")

				mu.Lock()
				defer mu.Unlock()

				switch action {
				case "CreateResource":
					createCalls++
					if !tc.asyncMode {
						w.WriteHeader(http.StatusConflict)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"ResponseMetadata": map[string]any{
								"RequestId": "req-409-full",
								"Action":    "CreateResource",
								"Version":   "2025-06-01",
								"Service":   "cloudcontrol",
								"Region":    "cn-beijing",
								"Error": map[string]any{
									"Code":    "ResourceConflict",
									"Message": tc.message,
								},
							},
						})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ResponseMetadata": map[string]any{"RequestId": "req-create-async"},
						"Result": map[string]any{
							"OperationStatus": base.IN_PROGRESS,
							"TaskID":          "task-async-conflict",
							"EventTime":       time.Now().UTC().Format(time.RFC3339),
						},
					})
				case "GetTask":
					getTaskCalls++
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ResponseMetadata": map[string]any{"RequestId": "req-gettask"},
						"Result": map[string]any{
							"OperationStatus": base.FAILED,
							"TaskID":          "task-async-conflict",
							"ErrorCode":       "ResourceConflict",
							"StatusMessage":   tc.message,
							"EventTime":       time.Now().UTC().Format(time.RFC3339),
						},
					})
				case "ListResources":
					listCalls++
					if f, ok := body["Filter"].(map[string]any); ok {
						gotFilter = f
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ResponseMetadata": map[string]any{"RequestId": "req-list"},
						"Result": map[string]any{
							"ResourceDescriptions": []map[string]any{
								{"Identifier": "cd-1|pd-failed"},
							},
						},
					})
				case "GetResource":
					getCalls++
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ResponseMetadata": map[string]any{"RequestId": "req-get"},
						"Result": map[string]any{
							"ResourceDescription": map[string]any{
								"Identifier": "cd-1|pd-failed",
								"Properties": poolProps,
							},
						},
					})
				default:
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()

			// Exercise the real volcengine-go-sdk client and unmarshaler against the
			// local httptest server while bypassing any ambient HTTP_PROXY env var.
			ccClient := newLocalCloudControlClient(t, srv)

			stable := tfcloudcontrol.CreateOperationToken(volcengineVKENodePoolType, "uid-real-sdk-"+name)
			_, err := createVKENodePoolWithConflictDiagnostic(context.Background(), ccClient, sampleNodePoolCreateOp(stable))
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tfcloudcontrol.IsTerminalConflictError(err) {
				t.Fatalf("expected IsTerminalConflictError=true, got %v", err)
			}
			if tc.expectNameHit && !tfcloudcontrol.IsNameConflictError(err) {
				t.Fatalf("expected IsNameConflictError=true, got %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if createCalls != 1 {
				t.Fatalf("CreateResource calls = %d, want 1 (must stop immediately on terminal conflict)", createCalls)
			}
			if tc.asyncMode && getTaskCalls != 1 {
				t.Fatalf("GetTask calls = %d, want 1", getTaskCalls)
			}
			if listCalls != 1 || getCalls != 1 {
				t.Fatalf("diagnostic lookup calls list=%d get=%d, want 1/1", listCalls, getCalls)
			}
			if gotFilter["ClusterId"] != "cd-1" || gotFilter["Name"] != "pool-admin" {
				t.Fatalf("ListResources Filter = %#v, want ClusterId=cd-1 Name=pool-admin", gotFilter)
			}
			msg := err.Error()
			for _, want := range []string{`conflicting VKE node pool "cd-1|pd-failed"`, `phase="Failed"`, `conditions="Unknown"`, "total_nodes=0"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("error %q missing %q", msg, want)
				}
			}
		})
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newLocalCloudControlClient(t *testing.T, srv *httptest.Server) *cloudcontrol.CloudControl {
	t.Helper()
	transport := srv.Client().Transport
	httpClient := &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return transport.RoundTrip(req)
	})}
	cfg := volcengine.NewConfig().
		WithEndpoint(strings.TrimPrefix(srv.URL, "http://")).
		WithRegion("cn-beijing").
		WithDisableSSL(true).
		WithHTTPClient(httpClient).
		WithMaxRetries(0).
		WithCredentials(credentials.NewStaticCredentials("test-ak", "test-sk", ""))
	sess, err := session.NewSession(cfg)
	if err != nil {
		t.Fatalf("session.NewSession: %v", err)
	}
	return cloudcontrol.New(sess)
}

func TestCloudControlRealSDKNotFoundDiagnosticSanitizesTrailingDetails(t *testing.T) {
	t.Parallel()
	const (
		reason        = "missing required cluster"
		privateDetail = "INTERNAL_REQUEST_DETAIL_SHOULD_NOT_SURFACE"
	)

	cases := map[string]struct {
		async        bool
		code         string
		message      string
		expectReason string
	}{
		"sync HTTP 404 with HandlerErrorCode marker": {
			async:        false,
			code:         "NotFound",
			message:      reason + " (HandlerErrorCode: NotFound)\nrequest_detail=" + privateDetail,
			expectReason: reason,
		},
		"sync HTTP 404 without HandlerErrorCode marker": {
			async:        false,
			code:         "InvalidCluster.NotFound",
			message:      reason + "\nrequest_detail=" + privateDetail,
			expectReason: reason,
		},
		"sync HTTP 404 where request_detail repeats HandlerErrorCode marker": {
			async:        false,
			code:         "NotFound",
			message:      reason + "\nrequest_detail=" + privateDetail + " (HandlerErrorCode: NotFound)",
			expectReason: reason,
		},
		"sync HTTP 404 placeholder first line omits trailing request_detail": {
			async:        false,
			code:         "NotFound",
			message:      "couldn't find resource\nrequest_detail=" + privateDetail,
			expectReason: "",
		},
		"async GetTask NotFound with HandlerErrorCode marker": {
			async:        true,
			code:         "NotFound",
			message:      reason + " (HandlerErrorCode: NotFound)\nrequest_detail=" + privateDetail,
			expectReason: reason,
		},
		"async GetTask NotFound placeholder first line omits trailing request_detail": {
			async:        true,
			code:         "NotFound",
			message:      "couldn't find resource\nrequest_detail=" + privateDetail,
			expectReason: "",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var updateCalls, getTaskCalls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				meta := map[string]any{"RequestId": "req-notfound-404"}
				var result any
				switch r.URL.Query().Get("Action") {
				case "UpdateResource":
					updateCalls++
					if tc.async {
						result = map[string]any{
							"OperationStatus": base.IN_PROGRESS,
							"TaskID":          "task-nf-404",
							"EventTime":       time.Now().UTC().Format(time.RFC3339),
						}
					} else {
						w.WriteHeader(http.StatusNotFound)
						meta["Error"] = map[string]any{
							"Code":    tc.code,
							"Message": tc.message,
						}
					}
				case "GetTask":
					getTaskCalls++
					result = map[string]any{
						"OperationStatus": base.FAILED,
						"TaskID":          "task-nf-404",
						"ErrorCode":       tc.code,
						"StatusMessage":   tc.message,
						"EventTime":       time.Now().UTC().Format(time.RFC3339),
					}
				default:
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ResponseMetadata": meta,
					"Result":           result,
				})
			}))
			defer srv.Close()

			ccClient := newLocalCloudControlClient(t, srv)
			_, err := tfcloudcontrol.Run(context.Background(), ccClient, tfcloudcontrol.Operation{
				Kind:          tfcloudcontrol.OperationUpdate,
				TypeName:      volcengineVKENodePoolType,
				Region:        "cn-beijing",
				Identifier:    "cd-1|pd-missing",
				PatchDocument: []any{map[string]any{"op": "replace", "path": "/Name", "value": "pool-a"}},
				StableToken:   tfcloudcontrol.UpdateOperationToken(volcengineVKENodePoolType, "cd-1|pd-missing", "[]"),
				Timing:        fastNodePoolTiming(),
			})
			if !tfresource.NotFound(err) {
				t.Fatalf("error = %v, want NotFoundError", err)
			}
			if updateCalls != 1 {
				t.Fatalf("UpdateResource calls = %d, want 1", updateCalls)
			}
			if tc.async && getTaskCalls != 1 {
				t.Fatalf("GetTask calls = %d, want 1", getTaskCalls)
			}

			diagDetail := ResourceNotFoundAfterWriteDiag(err).Detail()
			for _, want := range []string{tc.code, "req-notfound-404"} {
				if !strings.Contains(diagDetail, want) {
					t.Fatalf("diagnostic %q missing %q", diagDetail, want)
				}
			}
			if tc.expectReason != "" && !strings.Contains(diagDetail, tc.expectReason) {
				t.Fatalf("diagnostic %q missing %q", diagDetail, tc.expectReason)
			}
			if tc.async && !strings.Contains(diagDetail, "task-nf-404") {
				t.Fatalf("async diagnostic %q missing task_id", diagDetail)
			}
			if strings.Contains(diagDetail, "request_detail") || strings.Contains(diagDetail, privateDetail) {
				t.Fatalf("diagnostic leaked trailing detail line: %q", diagDetail)
			}
		})
	}
}
