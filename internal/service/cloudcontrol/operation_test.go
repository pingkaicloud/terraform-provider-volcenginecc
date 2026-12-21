// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd.
// SPDX-License-Identifier: MPL-2.0

package cloudcontrol

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/volcengine/volcengine-go-sdk/volcengine/request"
	"github.com/volcengine/volcengine-go-sdk/volcengine/response"
	"github.com/volcengine/volcengine-go-sdk/volcengine/volcengineerr"

	"github.com/volcengine/terraform-provider-volcenginecc/internal/base"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/tfresource"
)

// fakeCC simulates Cloud Control ClientToken semantics: a token seen before
// replays the task it originally produced, whatever its terminal status.
type fakeCC struct {
	mu sync.Mutex

	// verdicts are consumed in order by *new* tokens.
	verdicts []cloudcontrol.ProgressEvent
	// submitErrs are consumed in order before verdicts; nil means no error.
	submitErrs []error
	// tasks maps task ID to a sequence of GetTask events; the last is repeated.
	tasks map[string][]cloudcontrol.ProgressEvent

	byToken   map[string]cloudcontrol.ProgressEvent
	tokens    []string
	getTasks  []string
	submits   int
	getErrs   []error
	nextTask  int
	requestID int
}

func newFakeCC() *fakeCC {
	return &fakeCC{byToken: map[string]cloudcontrol.ProgressEvent{}, tasks: map[string][]cloudcontrol.ProgressEvent{}}
}

func (f *fakeCC) submit(token string) (cloudcontrol.ProgressEvent, *response.ResponseMetadata, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submits++
	f.requestID++
	meta := &response.ResponseMetadata{RequestId: "req-" + itoa(f.requestID)}
	if len(f.submitErrs) > 0 {
		err := f.submitErrs[0]
		f.submitErrs = f.submitErrs[1:]
		if err != nil {
			return cloudcontrol.ProgressEvent{}, meta, err
		}
	}
	if ev, ok := f.byToken[token]; ok {
		return ev, meta, nil
	}
	if len(f.verdicts) == 0 {
		panic("fakeCC: no verdict left for new token")
	}
	ev := f.verdicts[0]
	f.verdicts = f.verdicts[1:]
	f.byToken[token] = ev
	f.tokens = append(f.tokens, token)
	return ev, meta, nil
}

func (f *fakeCC) CreateResourceWithContext(_ context.Context, in *cloudcontrol.CreateResourceInput, _ ...request.Option) (*cloudcontrol.CreateResourceOutput, error) {
	ev, meta, err := f.submit(*in.ClientToken)
	if err != nil {
		return nil, err
	}
	return &cloudcontrol.CreateResourceOutput{Metadata: meta, ProgressEvent: ev}, nil
}

func (f *fakeCC) UpdateResourceWithContext(_ context.Context, in *cloudcontrol.UpdateResourceInput, _ ...request.Option) (*cloudcontrol.UpdateResourceOutput, error) {
	ev, meta, err := f.submit(*in.ClientToken)
	if err != nil {
		return nil, err
	}
	return &cloudcontrol.UpdateResourceOutput{Metadata: meta, ProgressEvent: ev}, nil
}

func (f *fakeCC) DeleteResourceWithContext(_ context.Context, in *cloudcontrol.DeleteResourceInput, _ ...request.Option) (*cloudcontrol.DeleteResourceOutput, error) {
	ev, meta, err := f.submit(*in.ClientToken)
	if err != nil {
		return nil, err
	}
	return &cloudcontrol.DeleteResourceOutput{Metadata: meta, ProgressEvent: ev}, nil
}

func (f *fakeCC) GetTaskWithContext(_ context.Context, in *cloudcontrol.GetTaskInput, _ ...request.Option) (*cloudcontrol.GetTaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getTasks = append(f.getTasks, *in.TaskID)
	if len(f.getErrs) > 0 {
		err := f.getErrs[0]
		f.getErrs = f.getErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	seq := f.tasks[*in.TaskID]
	if len(seq) == 0 {
		panic("fakeCC: no GetTask sequence for " + *in.TaskID)
	}
	ev := seq[0]
	if len(seq) > 1 {
		f.tasks[*in.TaskID] = seq[1:]
	}
	return &cloudcontrol.GetTaskOutput{ProgressEvent: ev}, nil
}

func itoa(i int) string {
	const digits = "0123456789"
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{digits[i%10]}, b...)
		i /= 10
	}
	return string(b)
}

func str(s string) *string { return &s }

func event(status, taskID string, t time.Time) cloudcontrol.ProgressEvent {
	return cloudcontrol.ProgressEvent{OperationStatus: str(status), TaskID: str(taskID), EventTime: t}
}

func failed(taskID, code, message string, t time.Time) cloudcontrol.ProgressEvent {
	ev := event(base.FAILED, taskID, t)
	ev.ErrorCode = str(code)
	ev.StatusMessage = str(message)
	return ev
}

func fastTiming() *Timing {
	return &Timing{
		InitialPoll:         time.Millisecond,
		PollInterval:        time.Millisecond,
		InitialBackoff:      time.Millisecond,
		MaxBackoff:          2 * time.Millisecond,
		MaxAttempts:         4,
		ReplaySkew:          time.Second,
		MaxTaskPollFailures: 3,
	}
}

const (
	testType = "Volcengine::PrivateLink::EndpointService"
	testID   = "epsvc-1tdv9zkxndce8ohcb2yuz2ru"
)

func deleteOp(timing *Timing) Operation {
	return Operation{
		Kind:        OperationDelete,
		TypeName:    testType,
		Region:      "cn-beijing",
		Identifier:  testID,
		StableToken: DeleteOperationToken(testType, testID),
		Timing:      timing,
	}
}

// TestRunDeleteReplayedFailureUsesNewToken reproduces the production case: the
// stable token replays a FAILED InvalidLock task from an earlier reconcile, so
// the executor must submit again with a different token.
func TestRunDeleteReplayedFailureUsesNewToken(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	old := time.Now().Add(-10 * time.Minute)
	stable := DeleteOperationToken(testType, testID)
	f.byToken[stable] = failed("task-old", "InvalidRequest", "InvalidRequest: InvalidEndpointService.InvalidLock: The operation is refused by the endpoint service.", old)
	f.verdicts = []cloudcontrol.ProgressEvent{event(base.SUCCESS, "task-new", time.Now())}

	res, err := Run(context.Background(), f, deleteOp(fastTiming()))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if res.Attempts != 2 || res.TaskID != "task-new" {
		t.Fatalf("attempts=%d task=%q, want 2 / task-new", res.Attempts, res.TaskID)
	}
	if f.submits != 2 {
		t.Fatalf("submits = %d, want 2", f.submits)
	}
	if len(f.tokens) != 1 || f.tokens[0] == stable {
		t.Fatalf("second submission must use a fresh token, got %v", f.tokens)
	}
}

// TestRunDeleteReplayedTerminalCodeRetriesOnce verifies that a replayed verdict
// is re-established with a new token even when its error code looks terminal,
// and that a fresh terminal verdict then stops the operation.
func TestRunDeleteReplayedTerminalCodeRetriesOnce(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	old := time.Now().Add(-time.Hour)
	f.byToken[DeleteOperationToken(testType, testID)] = failed("task-old", "AccessDenied", "AccessDenied", old)
	f.verdicts = []cloudcontrol.ProgressEvent{failed("task-fresh", "AccessDenied", "AccessDenied", time.Now())}

	_, err := Run(context.Background(), f, deleteOp(fastTiming()))
	var opErr *OperationError
	if !errors.As(err, &opErr) {
		t.Fatalf("error = %v, want *OperationError", err)
	}
	if opErr.Class != FailureTerminal || opErr.TaskID != "task-fresh" || opErr.Attempts != 2 {
		t.Fatalf("unexpected verdict: %+v", opErr)
	}
	if opErr.Prior != nil {
		t.Fatalf("identical replayed terminal failure should not duplicate Prior, got %+v", opErr.Prior)
	}
	if f.submits != 2 {
		t.Fatalf("submits = %d, want 2", f.submits)
	}
}

func TestRunDeleteInProgressTaskIsPolledNotResubmitted(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.byToken[DeleteOperationToken(testType, testID)] = event(base.IN_PROGRESS, "task-running", time.Now().Add(-5*time.Minute))
	f.tasks["task-running"] = []cloudcontrol.ProgressEvent{
		event(base.IN_PROGRESS, "task-running", time.Now()),
		event(base.SUCCESS, "task-running", time.Now()),
	}

	res, err := Run(context.Background(), f, deleteOp(fastTiming()))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if f.submits != 1 || res.TaskID != "task-running" || len(f.getTasks) != 2 {
		t.Fatalf("submits=%d task=%q getTasks=%d", f.submits, res.TaskID, len(f.getTasks))
	}
}

func TestRunAwaitTaskTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeCC()
		op := deleteOp(fastTiming())
		op.Timing.PollInterval = 10 * time.Millisecond
		op.Timeout = 15 * time.Millisecond
		f.byToken[op.StableToken] = failed("task-old", "QuotaExceeded", "quota exceeded", time.Now().Add(-time.Hour))
		f.verdicts = []cloudcontrol.ProgressEvent{event(base.PENDING, "task-new", time.Now())}
		f.tasks["task-new"] = []cloudcontrol.ProgressEvent{event(base.IN_PROGRESS, "task-new", time.Now())}
		pollErr := errors.New("connection reset")
		f.getErrs = []error{nil, pollErr}

		_, err := Run(context.Background(), f, op)
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, pollErr) {
			t.Fatalf("want deadline and last poll error, got %v", err)
		}
		// The first millisecond was spent in retry backoff, outside awaitTask.
		want := `await get task "task-new" (last_status=IN_PROGRESS, elapsed=14ms, polls=2): context deadline exceeded`
		if !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), `prior_failure: task_id="task-old"`) {
			t.Fatalf("missing wait diagnostics or prior failure: %v", err)
		}
	})
}

func TestRunAwaitTaskCanceledBeforeFirstPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{event(base.PENDING, "task-new", time.Now())}
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)

		_, err := Run(ctx, f, deleteOp(nil))
		want := `await get task "task-new" (last_status=PENDING, elapsed=50ms, polls=0): context canceled`
		if !errors.Is(err, context.Canceled) || err.Error() != want {
			t.Fatalf("got %v, want %s", err, want)
		}
	})
}

func TestRunDeleteNotFoundStopsWithoutResubmit(t *testing.T) {
	t.Parallel()
	for name, ev := range map[string]cloudcontrol.ProgressEvent{
		"generic code":   failed("task-nf", "NotFound", "", time.Now()),
		"service code":   failed("task-nf", "InvalidEndpointService.NotFound", "", time.Now()),
		"handler marker": failed("task-nf", "InvalidRequest", "handler failed (HandlerErrorCode: NotFound)", time.Now()),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeCC()
			f.verdicts = []cloudcontrol.ProgressEvent{ev}
			_, err := Run(context.Background(), f, deleteOp(fastTiming()))
			if !tfresource.NotFound(err) {
				t.Fatalf("error = %v, want NotFoundError", err)
			}
			if f.submits != 1 {
				t.Fatalf("submits = %d, want 1", f.submits)
			}
		})
	}
}

func TestRunDeleteAsyncNotFoundStops(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.verdicts = []cloudcontrol.ProgressEvent{event(base.IN_PROGRESS, "task-a", time.Now())}
	f.tasks["task-a"] = []cloudcontrol.ProgressEvent{failed("task-a", "InvalidNatGateway.NotFound", "", time.Now())}

	_, err := Run(context.Background(), f, deleteOp(fastTiming()))
	if !tfresource.NotFound(err) {
		t.Fatalf("error = %v, want NotFoundError", err)
	}
}

func TestRunDeleteFreshTerminalFailureDoesNotRetry(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.verdicts = []cloudcontrol.ProgressEvent{failed("task-a", "AccessDenied", "AccessDenied: no permission", time.Now())}

	_, err := Run(context.Background(), f, deleteOp(fastTiming()))
	var opErr *OperationError
	if !errors.As(err, &opErr) || opErr.Class != FailureTerminal {
		t.Fatalf("error = %v, want terminal OperationError", err)
	}
	if f.submits != 1 {
		t.Fatalf("submits = %d, want 1", f.submits)
	}
}

func TestRunDeleteRetryableExhaustsBudget(t *testing.T) {
	t.Parallel()
	timing := fastTiming()
	f := newFakeCC()
	for i := 0; i < timing.MaxAttempts; i++ {
		f.verdicts = append(f.verdicts, failed("task-"+itoa(i), "ResourceConflict", "ResourceConflict", time.Now()))
	}

	_, err := Run(context.Background(), f, deleteOp(timing))
	var opErr *OperationError
	if !errors.As(err, &opErr) || opErr.Class != FailureRetryable {
		t.Fatalf("error = %v, want retryable OperationError", err)
	}
	if f.submits != timing.MaxAttempts || opErr.Attempts != timing.MaxAttempts {
		t.Fatalf("submits=%d attempts=%d, want %d", f.submits, opErr.Attempts, timing.MaxAttempts)
	}
	seen := map[string]bool{}
	for _, tok := range f.tokens {
		if seen[tok] {
			t.Fatalf("token %q reused", tok)
		}
		seen[tok] = true
	}
}

func TestRunDeleteAsyncRetryableFailureRetries(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.verdicts = []cloudcontrol.ProgressEvent{
		event(base.IN_PROGRESS, "task-a", time.Now()),
		event(base.SUCCESS, "task-b", time.Now()),
	}
	f.tasks["task-a"] = []cloudcontrol.ProgressEvent{failed("task-a", "InvalidRequest", "InvalidRequest: InvalidEndpointService.InvalidLock: locked", time.Now())}

	res, err := Run(context.Background(), f, deleteOp(fastTiming()))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if res.TaskID != "task-b" || res.Attempts != 2 {
		t.Fatalf("task=%q attempts=%d", res.TaskID, res.Attempts)
	}
}

func TestRunTransportErrorRetriesWithSameToken(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.submitErrs = []error{volcengineerr.NewRequestFailure(volcengineerr.New("ServiceUnavailable", "try later", nil), 503, "req"), nil}
	f.verdicts = []cloudcontrol.ProgressEvent{event(base.SUCCESS, "task-a", time.Now())}

	_, err := Run(context.Background(), f, deleteOp(fastTiming()))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if f.submits != 2 || len(f.tokens) != 1 || f.tokens[0] != DeleteOperationToken(testType, testID) {
		t.Fatalf("expected the same stable token to be resubmitted, submits=%d tokens=%v", f.submits, f.tokens)
	}
}

func TestRunTransportNotFoundStops(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.submitErrs = []error{volcengineerr.New("InvalidEndpointService.NotFound", "gone", nil)}

	_, err := Run(context.Background(), f, deleteOp(fastTiming()))
	if !tfresource.NotFound(err) {
		t.Fatalf("error = %v, want NotFoundError", err)
	}
}

func TestRunGetTaskTransientErrorsTolerated(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.verdicts = []cloudcontrol.ProgressEvent{event(base.IN_PROGRESS, "task-a", time.Now())}
	f.getErrs = []error{volcengineerr.NewRequestFailure(volcengineerr.New("InternalError", "", nil), 500, "r"), nil}
	f.tasks["task-a"] = []cloudcontrol.ProgressEvent{event(base.SUCCESS, "task-a", time.Now())}

	if _, err := Run(context.Background(), f, deleteOp(fastTiming())); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestRunCreateReplayedFailureUsesNewTokenAndReturnsIdentifier(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	stable := CreateOperationToken(testType, "uid-a")
	f.byToken[stable] = failed("task-old", "InternalError", "InternalError", time.Now().Add(-time.Hour))
	ok := event(base.IN_PROGRESS, "task-new", time.Now())
	f.verdicts = []cloudcontrol.ProgressEvent{ok}
	done := event(base.SUCCESS, "task-new", time.Now())
	done.Identifier = str("epsvc-created")
	f.tasks["task-new"] = []cloudcontrol.ProgressEvent{done}

	state := map[string]any{"ServiceName": "x"}
	res, err := Run(context.Background(), f, Operation{
		Kind:        OperationCreate,
		TypeName:    testType,
		Region:      "cn-beijing",
		TargetState: &state,
		StableToken: stable,
		Timing:      fastTiming(),
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if res.Event == nil || res.Event.Identifier == nil || *res.Event.Identifier != "epsvc-created" {
		t.Fatalf("identifier not propagated: %+v", res.Event)
	}
	if len(f.tokens) != 1 || f.tokens[0] == stable {
		t.Fatalf("create must retry with a fresh token, got %v", f.tokens)
	}
}

func TestRunCreateConflictNameStopsWithoutRetry(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.verdicts = []cloudcontrol.ProgressEvent{
		failed("task-conflict", "ResourceConflict", "ResourceConflict: Conflict.Name: The specified name conflicts with existing NodePool.", time.Now()),
	}

	state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
	_, err := Run(context.Background(), f, Operation{
		Kind:        OperationCreate,
		TypeName:    "Volcengine::VKE::NodePool",
		Region:      "cn-beijing",
		TargetState: &state,
		StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-conflict"),
		Timing:      fastTiming(),
	})
	var opErr *OperationError
	if !errors.As(err, &opErr) {
		t.Fatalf("error = %v, want *OperationError", err)
	}
	if opErr.Class != FailureTerminal || opErr.Attempts != 1 || f.submits != 1 {
		t.Fatalf("conflict.name must stop immediately: submits=%d opErr=%+v", f.submits, opErr)
	}
	if !IsNameConflictError(err) {
		t.Fatalf("IsNameConflictError(%v) = false, want true", err)
	}
}

func TestRunCreateReplayedFailureThenConflictNamePreservesPrior(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	stable := CreateOperationToken("Volcengine::VKE::NodePool", "uid-quota")
	old := time.Now().Add(-10 * time.Minute)
	f.byToken[stable] = failed("task-quota", "QuotaExceeded", "QuotaExceeded: auto_scaling group-max-number reached", old)
	f.verdicts = []cloudcontrol.ProgressEvent{
		failed("task-conflict", "ResourceConflict", "ResourceConflict: Conflict.Name: The specified name conflicts with existing NodePool.", time.Now()),
	}

	state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
	_, err := Run(context.Background(), f, Operation{
		Kind:        OperationCreate,
		TypeName:    "Volcengine::VKE::NodePool",
		Region:      "cn-beijing",
		TargetState: &state,
		StableToken: stable,
		Timing:      fastTiming(),
	})
	var opErr *OperationError
	if !errors.As(err, &opErr) {
		t.Fatalf("error = %v, want *OperationError", err)
	}
	if opErr.Class != FailureTerminal || opErr.Attempts != 2 || f.submits != 2 {
		t.Fatalf("submits=%d opErr=%+v, want 2 attempts terminal", f.submits, opErr)
	}
	if !IsNameConflictError(err) {
		t.Fatalf("IsNameConflictError(%v) = false, want true", err)
	}
	if opErr.Prior == nil || opErr.Prior.TaskID != "task-quota" || opErr.Prior.ErrorCode != "QuotaExceeded" || opErr.Prior.Class != FailureReplayed {
		t.Fatalf("Prior = %+v, want replayed task-quota QuotaExceeded", opErr.Prior)
	}
	msg := err.Error()
	if !strings.Contains(msg, "Conflict.Name") || !strings.Contains(msg, "prior_failure:") || !strings.Contains(msg, "QuotaExceeded") {
		t.Fatalf("error string missing prior failure context: %s", msg)
	}
}

func TestRunCreateFailedWithIdentifierDoesNotResubmit(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	ev := failed("task-a", "InternalError", "partial", time.Now())
	ev.Identifier = str("epsvc-partial")
	f.verdicts = []cloudcontrol.ProgressEvent{ev}

	state := map[string]any{}
	_, err := Run(context.Background(), f, Operation{
		Kind:        OperationCreate,
		TypeName:    testType,
		TargetState: &state,
		StableToken: CreateOperationToken(testType, "uid-b"),
		Timing:      fastTiming(),
	})
	var opErr *OperationError
	if !errors.As(err, &opErr) || opErr.Identifier != "epsvc-partial" || opErr.Class != FailureTerminal {
		t.Fatalf("error = %v, want terminal OperationError carrying the identifier", err)
	}
	if f.submits != 1 {
		t.Fatalf("submits = %d, want 1", f.submits)
	}
}

func TestRunSuccessReplay(t *testing.T) {
	t.Parallel()
	old := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name     string
		kind     OperationKind
		when     time.Time
		poll     bool
		replayed bool
	}{
		{"old update", OperationUpdate, old, false, true},
		{"recent 10s update", OperationUpdate, time.Now().Add(-10 * time.Second), false, true},
		{"fresh update", OperationUpdate, time.Now(), false, false},
		{"polled update", OperationUpdate, old, true, false},
		{"old create", OperationCreate, old, false, false},
		{"old delete", OperationDelete, old, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCC()
			success := event(base.SUCCESS, "task", tc.when)
			if tc.poll {
				f.verdicts = []cloudcontrol.ProgressEvent{event(base.IN_PROGRESS, "task", old)}
				f.tasks["task"] = []cloudcontrol.ProgressEvent{success}
			} else {
				f.verdicts = []cloudcontrol.ProgressEvent{success}
			}
			res, err := Run(context.Background(), f, Operation{
				Kind:        tc.kind,
				TypeName:    testType,
				Identifier:  testID,
				TargetState: &map[string]any{},
				StableToken: "stable",
				Timing:      fastTiming(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if res.Replayed != tc.replayed || f.submits != 1 {
				t.Fatalf("Replayed = %t, submits = %d, want %t and 1", res.Replayed, f.submits, tc.replayed)
			}
		})
	}

	t.Run("same-token transport retry is not treated as replay", func(t *testing.T) {
		t.Parallel()
		f := newFakeCC()
		// EventTime is 3s before tokenStart (within 5s skew), and backoff is 2.1s,
		// so attemptStart - EventTime = 5.1s (> 5s) while tokenStart - EventTime = 3s (< 5s).
		firstSubmitTime := time.Now().Add(-3 * time.Second)
		f.submitErrs = []error{
			volcengineerr.NewRequestFailure(volcengineerr.New("ServiceUnavailable", "gateway 503", nil), 503, "req-503"),
			nil,
		}
		f.verdicts = []cloudcontrol.ProgressEvent{event(base.SUCCESS, "task-ok", firstSubmitTime)}
		timing := fastTiming()
		timing.InitialBackoff = 2100 * time.Millisecond
		res, err := Run(context.Background(), f, Operation{
			Kind:        OperationUpdate,
			TypeName:    testType,
			Identifier:  testID,
			StableToken: "stable",
			Timing:      timing,
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Replayed || f.submits != 2 || len(f.tokens) != 1 || f.tokens[0] != "stable" {
			t.Fatalf("Replayed=%t submits=%d tokens=%v, want false, 2, [stable]", res.Replayed, f.submits, f.tokens)
		}
	})
}

func TestRunConcurrentModificationWithIndexedRemoveDoesNotRetryInPlace(t *testing.T) {
	t.Parallel()
	now := time.Now()

	t.Run("indexed remove stops immediately", func(t *testing.T) {
		t.Parallel()
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{
			failed("task-cm", "ConcurrentModification", "concurrent update", now),
			event(base.SUCCESS, "task-ok", now),
		}
		_, err := Run(context.Background(), f, Operation{
			Kind:          OperationUpdate,
			TypeName:      testType,
			Identifier:    testID,
			PatchDocument: []any{map[string]any{"op": "remove", "path": "/Lifecycle/0"}},
			StableToken:   "stable",
			Timing:        fastTiming(),
		})
		if err == nil || f.submits != 1 {
			t.Fatalf("err=%v submits=%d, want terminal error after 1 submit", err, f.submits)
		}
	})

	t.Run("non-indexed remove still retries", func(t *testing.T) {
		t.Parallel()
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{
			failed("task-cm", "ConcurrentModification", "concurrent update", now),
			event(base.SUCCESS, "task-ok", now),
		}
		res, err := Run(context.Background(), f, Operation{
			Kind:          OperationUpdate,
			TypeName:      testType,
			Identifier:    testID,
			PatchDocument: []any{map[string]any{"op": "remove", "path": "/Policy"}},
			StableToken:   "stable",
			Timing:        fastTiming(),
		})
		if err != nil || res == nil || f.submits != 2 {
			t.Fatalf("res=%v err=%v submits=%d, want success after 2 submits", res, err, f.submits)
		}
	})
}

func TestRunUpdateReplayedConflictRetries(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	stable := UpdateOperationToken(testType, testID, `{"Description":"old"}`, `{"Description":"x"}`)
	f.byToken[stable] = failed("task-old", "ResourceConflict", "ResourceConflict", time.Now().Add(-time.Hour))
	f.verdicts = []cloudcontrol.ProgressEvent{event(base.SUCCESS, "task-new", time.Now())}

	res, err := Run(context.Background(), f, Operation{
		Kind:          OperationUpdate,
		TypeName:      testType,
		Region:        "cn-beijing",
		Identifier:    testID,
		PatchDocument: []any{map[string]any{"op": "replace", "path": "/Description", "value": "x"}},
		StableToken:   stable,
		Timing:        fastTiming(),
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if res.TaskID != "task-new" || f.submits != 2 {
		t.Fatalf("task=%q submits=%d", res.TaskID, f.submits)
	}
}

func TestRunUpdateNotFoundSurfaces(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.verdicts = []cloudcontrol.ProgressEvent{failed("task-a", "InvalidNatGateway.NotFound", "", time.Now())}
	_, err := Run(context.Background(), f, Operation{
		Kind:          OperationUpdate,
		TypeName:      testType,
		Identifier:    testID,
		PatchDocument: []any{},
		StableToken:   UpdateOperationToken(testType, testID, "{}", "{}"),
		Timing:        fastTiming(),
	})
	if !tfresource.NotFound(err) {
		t.Fatalf("error = %v, want NotFoundError", err)
	}
}

func TestRunContextCancelledDuringBackoff(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.verdicts = []cloudcontrol.ProgressEvent{failed("task-a", "ResourceConflict", "", time.Now())}
	timing := fastTiming()
	timing.InitialBackoff = time.Hour
	timing.MaxBackoff = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	_, err := Run(ctx, f, deleteOp(timing))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if f.submits != 1 {
		t.Fatalf("submits = %d, want 1", f.submits)
	}
}

func TestRunValidation(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	for name, op := range map[string]Operation{
		"missing type":   {Kind: OperationDelete, Identifier: "x", StableToken: "t"},
		"missing token":  {Kind: OperationDelete, TypeName: "T", Identifier: "x"},
		"delete no id":   {Kind: OperationDelete, TypeName: "T", StableToken: "t"},
		"create no body": {Kind: OperationCreate, TypeName: "T", StableToken: "t"},
		"unknown kind":   {Kind: "drop", TypeName: "T", StableToken: "t"},
	} {
		if _, err := Run(context.Background(), f, op); err == nil {
			t.Fatalf("%s: expected validation error", name)
		}
	}
	if f.submits != 0 {
		t.Fatalf("validation must not reach the API, submits=%d", f.submits)
	}
}

func TestDeleteResourceKeepsLegacySignature(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	f.verdicts = []cloudcontrol.ProgressEvent{event(base.SUCCESS, "task-a", time.Now())}
	if err := DeleteResource(context.Background(), f, "cn-beijing", "", testType, testID); err != nil {
		t.Fatalf("DeleteResource() error = %v", err)
	}
	if f.tokens[0] != DeleteOperationToken(testType, testID) {
		t.Fatalf("first attempt must use the stable delete token")
	}
}

func TestClassifyFailure(t *testing.T) {
	t.Parallel()
	now := time.Now()
	cases := map[string]struct {
		ev   cloudcontrol.ProgressEvent
		want FailureClass
	}{
		"invalid lock in status message only":             {failed("t", "InvalidRequest", "InvalidRequest: InvalidEndpointService.InvalidLock: refused", now), FailureRetryable},
		"resource conflict code":                          {failed("t", "ResourceConflict", "", now), FailureRetryable},
		"transient state conflict":                        {failed("t", "ResourceConflict", "ResourceConflict: Conflict.InvalidState: updating", now), FailureRetryable},
		"vke nodepool name conflict":                      {failed("t", "ResourceConflict", "ResourceConflict: Conflict.Name: The specified name conflicts with existing NodePool.", now), FailureTerminal},
		"conflict.name code":                              {failed("t", "Conflict.Name", "", now), FailureTerminal},
		"already exists":                                  {failed("t", "ResourceConflict", "InvalidName.AlreadyExists: exists", now), FailureTerminal},
		"duplicate code":                                  {failed("t", "Duplicate.Name", "duplicate name", now), FailureTerminal},
		"resource conflict with inner duplicate prefix":   {failed("t", "ResourceConflict", "Duplicate: name already exists", now), FailureTerminal},
		"resource conflict with chained duplicate prefix": {failed("t", "ResourceConflict", "ResourceConflict: Duplicate: name already exists", now), FailureTerminal},
		"handler error code duplicate":                    {failed("t", "ResourceConflict", "failed (HandlerErrorCode: Duplicate)", now), FailureTerminal},
		"full handler failed conflict.name":               {failed("t", "ResourceConflict", "an error occurred when calling CreateResource operation: Volcengine::VKE::NodePool Handler returned status FAILED: ResourceConflict: Conflict.Name: The specified name conflicts with existing NodePool.(HandlerErrorCode: ResourceConflict)", now), FailureTerminal},
		"full handler failed duplicate":                   {failed("t", "ResourceConflict", "an error occurred when calling CreateResource operation: Volcengine::VKE::NodePool Handler returned status FAILED: ResourceConflict: Duplicate: name already exists.(HandlerErrorCode: ResourceConflict)", now), FailureTerminal},
		"direct type handler failed conflict.name":        {failed("t", "ResourceConflict", "Volcengine::VKE::NodePool Handler returned status FAILED: ResourceConflict: Conflict.Name: exists", now), FailureTerminal},
		"outer code plus full handler failed conflict":    {failed("t", "ResourceConflict", "ResourceConflict: an error occurred when calling CreateResource operation: Volcengine::VKE::NodePool Handler returned status FAILED: ResourceConflict: Conflict.Name: exists", now), FailureTerminal},
		"bare handler failed duplicate":                   {failed("t", "ResourceConflict", "Handler returned status FAILED: Duplicate: name already exists", now), FailureTerminal},
		"standalone handler error code line duplicate":    {failed("t", "ResourceConflict", "name already exists in cluster\n(HandlerErrorCode: Duplicate)", now), FailureTerminal},
		"unicode length changing char before wrapper":     {failed("t", "ResourceConflict", "an error occurred when calling CreateResource operation: Volcengine::VKE::ẞPool Handler returned status FAILED: ResourceConflict: Conflict.Name: exists.(HandlerErrorCode: ResourceConflict)", now), FailureTerminal},
		"unicode length changing char before marker":      {failed("t", "ResourceConflict", "ẞ İ pool name already exists (HandlerErrorCode: Duplicate)", now), FailureTerminal},
		"full handler failed transient alreadyexists":     {failed("t", "ResourceConflict", "an error occurred when calling CreateResource operation: Volcengine::VKE::NodePool Handler returned status FAILED: ResourceConflict: Conflict.InvalidState: nodepool alreadyexists is updating.(HandlerErrorCode: ResourceConflict)", now), FailureRetryable},
		"transient conflict mentioning alreadyexists":     {failed("t", "ResourceConflict", "ResourceConflict: Conflict.InvalidState: nodepool alreadyexists is updating", now), FailureRetryable},
		"transient conflict with alreadyexists single":    {failed("t", "ResourceConflict", "ResourceConflict: Conflict.InvalidState: alreadyexists", now), FailureRetryable},
		"transient conflict mentioning failed wrapper":    {failed("t", "ResourceConflict", "ResourceConflict: Conflict.InvalidState: note says Handler returned status FAILED: alreadyexists", now), FailureRetryable},
		"transient conflict with detail line marker":      {failed("t", "ResourceConflict", "ResourceConflict: Conflict.InvalidState: updating\nrequest_detail=fake (HandlerErrorCode: Duplicate)", now), FailureRetryable},
		"flow limit":                         {failed("t", "AccountFlowLimitExceeded", "", now), FailureRetryable},
		"internal error":                     {failed("t", "InternalError", "", now), FailureRetryable},
		"concurrent modification":            {failed("t", "ConcurrentModification", "", now), FailureRetryable},
		"concurrent modification in message": {failed("t", "InvalidRequest", "ConcurrentModification: busy", now), FailureRetryable},
		"handler failure":                    {failed("t", "HandlerInternalFailure", "handler failed", now), FailureRetryable},
		"handler marker":                     {failed("t", "", "handler failed (HandlerErrorCode: HandlerInternalFailure)", now), FailureRetryable},
		"handler wrapping retryable":         {failed("t", "HandlerInternalFailure", "InvalidRequest: Throttling: rate limited", now), FailureRetryable},
		"handler name conflict":              {failed("t", "HandlerInternalFailure", "Conflict.Name: in use", now), FailureTerminal},
		"handler already exists":             {failed("t", "HandlerInternalFailure", "AlreadyExists", now), FailureTerminal},
		"handler duplicate":                  {failed("t", "HandlerInternalFailure", "Duplicate: in use", now), FailureTerminal},
		"handler access denied":              {failed("t", "AccessDenied", "handler failed (HandlerErrorCode: HandlerInternalFailure)", now), FailureTerminal},
		"handler validation":                 {failed("t", "HandlerInternalFailure", "InvalidParameter: bad input", now), FailureTerminal},
		"handler quota":                      {failed("t", "HandlerInternalFailure", "Handler returned status FAILED: QuotaExceed.EndpointEachVpc: limit reached", now), FailureTerminal},
		"general service exception":          {failed("t", "GeneralServiceException", "", now), FailureTerminal},
		"access denied":                      {failed("t", "AccessDenied", "AccessDenied", now), FailureTerminal},
		"invalid parameter":                  {failed("t", "InvalidParameter", "InvalidParameter: bad", now), FailureTerminal},
		"quota":                              {failed("t", "QuotaExceed.EndpointEachVpc", "", now), FailureTerminal},
		"not found":                          {failed("t", "InvalidVpc.NotFound", "", now), FailureNotFound},
		"empty":                              {event(base.FAILED, "t", now), FailureTerminal},
	}
	for name, c := range cases {
		if got := classifyFailure(&c.ev); got != c.want {
			t.Errorf("%s: classifyFailure = %s, want %s", name, got, c.want)
		}
	}
}

func TestIsReplay(t *testing.T) {
	t.Parallel()
	start := time.Now()
	if !isReplay(start.Add(-10*time.Minute), start, time.Minute) {
		t.Fatal("ten-minute-old event must be a replay")
	}
	if isReplay(start.Add(-10*time.Second), start, time.Minute) {
		t.Fatal("event within skew must not be a replay")
	}
	if isReplay(time.Time{}, start, time.Minute) {
		t.Fatal("zero event time cannot be judged as replay")
	}
}

func TestAttemptTokenIsUniqueAnd32Chars(t *testing.T) {
	t.Parallel()
	stable := DeleteOperationToken(testType, testID)
	a, b := AttemptToken(stable), AttemptToken(stable)
	if len(a) != 32 || len(b) != 32 {
		t.Fatalf("lengths %d/%d, want 32", len(a), len(b))
	}
	if a == b || a == stable {
		t.Fatalf("attempt tokens must differ from each other and from the stable token")
	}
	if DeleteOperationToken(testType, testID) != OperationToken("delete", testType, testID, "") {
		t.Fatal("delete token must match the historical OperationToken algorithm")
	}
}

func TestIsRetryableTransportError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if !isRetryableTransportError(ctx, volcengineerr.NewRequestFailure(volcengineerr.New("X", "", nil), 502, "r")) {
		t.Fatal("5xx must be retryable")
	}
	if !isRetryableTransportError(ctx, volcengineerr.NewRequestFailure(volcengineerr.New("X", "", nil), 429, "r")) {
		t.Fatal("429 must be retryable")
	}
	if isRetryableTransportError(ctx, volcengineerr.NewRequestFailure(volcengineerr.New("AccessDenied", "", nil), 403, "r")) {
		t.Fatal("403 AccessDenied must not be retryable")
	}
	if isRetryableTransportError(ctx, volcengineerr.NewRequestFailure(volcengineerr.New("ResourceConflict", "Conflict.Name: exists", nil), 409, "r")) {
		t.Fatal("409 Conflict.Name must not be retryable")
	}
	if isRetryableTransportError(ctx, volcengineerr.NewRequestFailure(volcengineerr.New("ResourceConflict", "Duplicate: name already in use", nil), 409, "r")) {
		t.Fatal("409 ResourceConflict with Duplicate: message must not be retryable")
	}
	if !isRetryableTransportError(ctx, volcengineerr.NewRequestFailure(volcengineerr.New("ResourceConflict", "Conflict.InvalidState: resource alreadyexists is updating", nil), 409, "r")) {
		t.Fatal("409 transient conflict mentioning resource name alreadyexists must remain retryable")
	}
	if isRetryableTransportError(ctx, context.Canceled) {
		t.Fatal("cancellation must not be retried")
	}
	if !isRetryableTransportError(ctx, volcengineerr.New("RequestError", "send request failed", errors.New("read tcp: connection reset by peer"))) {
		t.Fatal("network reset must be retryable")
	}
	dialTimeout := volcengineerr.New("RequestError", "send request failed", &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded})
	if !isRetryableTransportError(ctx, dialTimeout) {
		t.Fatal("transient dial timeout wrapped in RequestError while operation ctx is active must remain retryable")
	}
	if isRetryableCode("ResourceConflict: failed (HandlerErrorCode: Duplicate)") {
		t.Fatal("isRetryableCode must reject HandlerErrorCode: Duplicate regardless of casing")
	}
}

func TestRunSyncHTTP409ConflictNameNormalizesAndPreservesPrior(t *testing.T) {
	t.Parallel()
	f := newFakeCC()
	stable := CreateOperationToken("Volcengine::VKE::NodePool", "uid-sync-409")
	old := time.Now().Add(-10 * time.Minute)
	f.byToken[stable] = failed("task-quota", "QuotaExceeded", "QuotaExceeded: auto_scaling group-max-number reached", old)
	f.submitErrs = []error{
		nil,
		volcengineerr.NewRequestFailure(
			volcengineerr.New("ResourceConflict", "ResourceConflict: Conflict.Name: The specified name conflicts with existing NodePool.", nil),
			409,
			"req-409",
		),
	}

	state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
	_, err := Run(context.Background(), f, Operation{
		Kind:        OperationCreate,
		TypeName:    "Volcengine::VKE::NodePool",
		Region:      "cn-beijing",
		TargetState: &state,
		StableToken: stable,
		Timing:      fastTiming(),
	})
	var opErr *OperationError
	if !errors.As(err, &opErr) {
		t.Fatalf("error = %v, want *OperationError", err)
	}
	if opErr.Class != FailureTerminal || opErr.RequestID != "req-409" || opErr.ErrorCode != "ResourceConflict" || opErr.Attempts != 2 {
		t.Fatalf("unexpected OperationError: %+v", opErr)
	}
	if !IsNameConflictError(err) {
		t.Fatalf("expected name conflict classification for sync 409: %v", err)
	}
	if opErr.Prior == nil || opErr.Prior.TaskID != "task-quota" || opErr.Prior.ErrorCode != "QuotaExceeded" {
		t.Fatalf("Prior = %+v, want replayed task-quota QuotaExceeded", opErr.Prior)
	}
	var rf volcengineerr.RequestFailure
	if !errors.As(err, &rf) || rf.StatusCode() != 409 {
		t.Fatalf("Unwrap should preserve underlying RequestFailure, got %v", rf)
	}
	if f.submits != 2 {
		t.Fatalf("submits = %d, want 2", f.submits)
	}
}

func TestIsNameConflictError(t *testing.T) {
	t.Parallel()
	raw409 := volcengineerr.NewRequestFailure(
		volcengineerr.New("ResourceConflict", "Conflict.Name: exists", nil),
		409,
		"req-raw",
	)
	if !IsNameConflictError(raw409) {
		t.Fatal("raw SDK 409 Conflict.Name must match IsNameConflictError")
	}
	quotaWithConflictPrior := &OperationError{
		ErrorCode:     "QuotaExceeded",
		StatusMessage: "group-max-number reached",
		Prior: &OperationError{
			ErrorCode:     "ResourceConflict",
			StatusMessage: "Conflict.Name: old",
		},
	}
	if IsNameConflictError(quotaWithConflictPrior) {
		t.Fatal("IsNameConflictError must inspect outermost OperationError, not Prior")
	}
}

func TestRunFinalNotFoundPreservesPriorFailure(t *testing.T) {
	t.Parallel()
	stable := UpdateOperationToken(testType, testID, `{"Description":"old"}`, `{"Description":"x"}`)

	t.Run("async ProgressEvent NotFound", func(t *testing.T) {
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{
			failed("task-lock", "InvalidRequest", "InvalidRequest: InvalidEndpointService.InvalidLock: locked", time.Now()),
			failed("task-nf", "InvalidEndpointService.NotFound", "resource was deleted", time.Now()),
		}

		_, err := Run(context.Background(), f, Operation{
			Kind:          OperationUpdate,
			TypeName:      testType,
			Region:        "cn-beijing",
			Identifier:    testID,
			PatchDocument: []any{map[string]any{"op": "replace", "path": "/Description", "value": "x"}},
			StableToken:   stable,
			Timing:        fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.Class != FailureNotFound || opErr.Prior == nil || opErr.Prior.TaskID != "task-lock" {
			t.Fatalf("NotFound must preserve prior failure: err=%v opErr=%+v", err, opErr)
		}
		if !strings.Contains(err.Error(), "prior_failure:") || !strings.Contains(err.Error(), "InvalidLock") {
			t.Fatalf("NotFound Error() must include prior failure context: %q", err.Error())
		}
	})

	t.Run("sync submit NotFound", func(t *testing.T) {
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{
			failed("task-lock", "InvalidRequest", "InvalidRequest: InvalidEndpointService.InvalidLock: locked", time.Now()),
		}
		f.submitErrs = []error{
			nil,
			volcengineerr.NewRequestFailure(volcengineerr.New("InvalidEndpointService.NotFound", "deleted", nil), 404, "req-404"),
		}

		_, err := Run(context.Background(), f, Operation{
			Kind:          OperationUpdate,
			TypeName:      testType,
			Region:        "cn-beijing",
			Identifier:    testID,
			PatchDocument: []any{map[string]any{"op": "replace", "path": "/Description", "value": "x"}},
			StableToken:   stable,
			Timing:        fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.Class != FailureNotFound || opErr.Prior == nil || opErr.Prior.TaskID != "task-lock" {
			t.Fatalf("sync NotFound must preserve prior failure: err=%v opErr=%+v", err, opErr)
		}
		if !strings.Contains(err.Error(), "prior_failure:") || !strings.Contains(err.Error(), "InvalidLock") {
			t.Fatalf("sync NotFound Error() must include prior failure context: %q", err.Error())
		}
	})

	t.Run("sync Create HTTP 404 NotFound preserves Prior and NotFound type", func(t *testing.T) {
		f := newFakeCC()
		stable := CreateOperationToken("Volcengine::VKE::NodePool", "uid-create-404")
		old := time.Now().Add(-10 * time.Minute)
		f.byToken[stable] = failed("task-quota", "QuotaExceeded", "QuotaExceeded: group-max-number reached", old)
		f.submitErrs = []error{
			nil,
			volcengineerr.NewRequestFailure(volcengineerr.New("InvalidCluster.NotFound", "cluster not found", nil), 404, "req-create-404"),
		}

		state := map[string]any{"ClusterId": "cd-gone", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: stable,
			Timing:      fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.Class != FailureNotFound || opErr.RequestID != "req-create-404" || opErr.Prior == nil || opErr.Prior.TaskID != "task-quota" {
			t.Fatalf("sync Create 404 must preserve FailureNotFound and Prior: err=%v opErr=%+v", err, opErr)
		}
		if !strings.Contains(err.Error(), "InvalidCluster.NotFound") || !strings.Contains(err.Error(), "prior_failure:") || !strings.Contains(err.Error(), "QuotaExceeded") {
			t.Fatalf("sync Create 404 Error() missing details: %q", err.Error())
		}
	})

	t.Run("text compatibility NotFound preserves reason", func(t *testing.T) {
		f := newFakeCC()
		f.submitErrs = []error{
			errors.New("missing required cluster (HandlerErrorCode: NotFound)"),
		}

		state := map[string]any{"ClusterId": "cd-gone", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-compat-nf"),
			Timing:      fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.Class != FailureNotFound || opErr.ErrorCode != "NotFound" {
			t.Fatalf("compat NotFound unexpected OperationError: %+v", opErr)
		}
		if !strings.Contains(opErr.StatusMessage, "missing required cluster") || !strings.Contains(err.Error(), "missing required cluster") {
			t.Fatalf("compat NotFound lost concrete reason: opErr=%+v err=%q", opErr, err.Error())
		}
	})

	t.Run("explicit NotFoundError Message takes precedence over internal LastError", func(t *testing.T) {
		f := newFakeCC()
		f.submitErrs = []error{
			&tfresource.NotFoundError{
				Message:   "missing required cluster",
				LastError: errors.New("internal-test-marker\nrequest_body={\"Password\":\"secret\"}"),
			},
		}

		_, err := Run(context.Background(), f, Operation{
			Kind:          OperationUpdate,
			TypeName:      testType,
			Region:        "cn-beijing",
			Identifier:    testID,
			PatchDocument: []any{map[string]any{"op": "replace", "path": "/Description", "value": "x"}},
			StableToken:   stable,
			Timing:        fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		if !strings.Contains(err.Error(), "missing required cluster") {
			t.Fatalf("explicit Message was lost: %q", err.Error())
		}
		if strings.Contains(err.Error(), "internal-test-marker") || strings.Contains(err.Error(), "request_body") {
			t.Fatalf("internal LastError leaked into user-facing error: %q", err.Error())
		}
	})

	t.Run("multiline text compatibility NotFound drops trailing request detail lines", func(t *testing.T) {
		f := newFakeCC()
		f.submitErrs = []error{
			errors.New("missing required cluster (HandlerErrorCode: NotFound)\nrequest_detail: target_state={\"Password\":\"secret\"}"),
		}

		state := map[string]any{"ClusterId": "cd-gone", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-compat-multiline"),
			Timing:      fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		if !strings.Contains(err.Error(), "missing required cluster") {
			t.Fatalf("compat NotFound lost concrete reason: %q", err.Error())
		}
		if strings.Contains(err.Error(), "request_detail") || strings.Contains(err.Error(), "Password") {
			t.Fatalf("trailing detail line leaked into error: %q", err.Error())
		}
	})

	t.Run("multiline NotFound keeps first reason line even if request_detail repeats HandlerErrorCode", func(t *testing.T) {
		f := newFakeCC()
		f.submitErrs = []error{
			volcengineerr.NewRequestFailure(
				volcengineerr.New("NotFound", "missing required cluster\nrequest_detail=secret-payload (HandlerErrorCode: NotFound)", nil),
				404,
				"req-404-repeat-marker",
			),
		}

		_, err := Run(context.Background(), f, Operation{
			Kind:          OperationUpdate,
			TypeName:      testType,
			Region:        "cn-beijing",
			Identifier:    testID,
			PatchDocument: []any{map[string]any{"op": "replace", "path": "/Description", "value": "x"}},
			StableToken:   stable,
			Timing:        fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		if !strings.Contains(err.Error(), "missing required cluster") || !strings.Contains(err.Error(), "req-404-repeat-marker") {
			t.Fatalf("expected first reason line and request_id, got: %q", err.Error())
		}
		if strings.Contains(err.Error(), "request_detail") || strings.Contains(err.Error(), "secret-payload") {
			t.Fatalf("must not promote trailing request_detail line containing HandlerErrorCode: %q", err.Error())
		}
	})

	t.Run("prior failure before NotFound sanitizes trailing request_detail lines", func(t *testing.T) {
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{
			failed("task-lock", "InvalidRequest", "InvalidRequest: InvalidEndpointService.InvalidLock: locked\nrequest_detail=PRIOR_SECRET_PAYLOAD", time.Now()),
		}
		f.submitErrs = []error{
			nil,
			volcengineerr.NewRequestFailure(
				volcengineerr.New("NotFound", "missing required cluster\nrequest_detail=CURRENT_SECRET_PAYLOAD (HandlerErrorCode: NotFound)", nil),
				404,
				"req-404-after-lock",
			),
		}

		_, err := Run(context.Background(), f, Operation{
			Kind:          OperationUpdate,
			TypeName:      testType,
			Region:        "cn-beijing",
			Identifier:    testID,
			PatchDocument: []any{map[string]any{"op": "replace", "path": "/Description", "value": "x"}},
			StableToken:   stable,
			Timing:        fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		msg := err.Error()
		for _, want := range []string{"missing required cluster", "req-404-after-lock", "prior_failure:", "InvalidLock", "task-lock"} {
			if !strings.Contains(msg, want) {
				t.Fatalf("error %q missing %q", msg, want)
			}
		}
		for _, forbidden := range []string{"PRIOR_SECRET_PAYLOAD", "CURRENT_SECRET_PAYLOAD", "request_detail"} {
			if strings.Contains(msg, forbidden) {
				t.Fatalf("error leaked %q: %q", forbidden, msg)
			}
		}
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.Prior == nil || strings.Contains(opErr.Prior.StatusMessage, "PRIOR_SECRET_PAYLOAD") {
			t.Fatalf("Prior.StatusMessage should also be sanitized: %+v", opErr)
		}
	})

	t.Run("sync HTTP 404 SDK NotFound drops trailing request_detail line and preserves code and request_id", func(t *testing.T) {
		f := newFakeCC()
		f.submitErrs = []error{
			volcengineerr.NewRequestFailure(
				volcengineerr.New("NotFound", "missing required cluster (HandlerErrorCode: NotFound)\nrequest_detail=SECRET_PAYLOAD", nil),
				404,
				"req-404-detail",
			),
		}

		_, err := Run(context.Background(), f, Operation{
			Kind:          OperationUpdate,
			TypeName:      testType,
			Region:        "cn-beijing",
			Identifier:    testID,
			PatchDocument: []any{map[string]any{"op": "replace", "path": "/Description", "value": "x"}},
			StableToken:   stable,
			Timing:        fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.ErrorCode != "NotFound" || opErr.RequestID != "req-404-detail" {
			t.Fatalf("sync 404 NotFound unexpected OperationError: %+v", opErr)
		}
		if !strings.Contains(err.Error(), "missing required cluster") || !strings.Contains(err.Error(), "req-404-detail") {
			t.Fatalf("sync 404 NotFound missing reason or request_id: %q", err.Error())
		}
		if strings.Contains(err.Error(), "request_detail") || strings.Contains(err.Error(), "SECRET_PAYLOAD") {
			t.Fatalf("sync 404 NotFound leaked trailing detail line: %q", err.Error())
		}
	})

	t.Run("sync HTTP 404 SDK NotFound without handler marker or message stays clean", func(t *testing.T) {
		f := newFakeCC()
		f.submitErrs = []error{
			volcengineerr.NewRequestFailure(volcengineerr.New("InvalidCluster.NotFound", "", nil), 404, "req-empty-msg"),
		}
		state := map[string]any{"ClusterId": "cd-gone", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-404-empty-msg"),
			Timing:      fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.ErrorCode != "InvalidCluster.NotFound" || opErr.RequestID != "req-empty-msg" || opErr.StatusMessage != "" {
			t.Fatalf("empty SDK NotFound message should not fall back to rf.Error(): %+v", opErr)
		}
	})

	t.Run("async ProgressEvent NotFound drops trailing request_detail line and preserves code task_id and request_id", func(t *testing.T) {
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{
			event(base.IN_PROGRESS, "task-nf-detail", time.Now()),
		}
		f.tasks["task-nf-detail"] = []cloudcontrol.ProgressEvent{
			failed("task-nf-detail", "NotFound", "missing required cluster (HandlerErrorCode: NotFound)\nrequest_detail=SECRET_ASYNC_PAYLOAD", time.Now()),
		}

		_, err := Run(context.Background(), f, Operation{
			Kind:          OperationUpdate,
			TypeName:      testType,
			Region:        "cn-beijing",
			Identifier:    testID,
			PatchDocument: []any{map[string]any{"op": "replace", "path": "/Description", "value": "x"}},
			StableToken:   stable,
			Timing:        fastTiming(),
		})
		if !tfresource.NotFound(err) {
			t.Fatalf("error = %v, want NotFoundError", err)
		}
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.ErrorCode != "NotFound" || opErr.TaskID != "task-nf-detail" || opErr.RequestID == "" {
			t.Fatalf("async NotFound unexpected OperationError: %+v", opErr)
		}
		if !strings.Contains(err.Error(), "missing required cluster") || !strings.Contains(err.Error(), "task-nf-detail") {
			t.Fatalf("async NotFound missing reason or task_id: %q", err.Error())
		}
		if strings.Contains(err.Error(), "request_detail") || strings.Contains(err.Error(), "SECRET_ASYNC_PAYLOAD") {
			t.Fatalf("async NotFound leaked trailing detail line: %q", err.Error())
		}
	})

	t.Run("placeholder first line omits reason instead of promoting trailing request_detail", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			async bool
		}{
			{name: "sync 404", async: false},
			{name: "async GetTask", async: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeCC()
				msgWithPlaceholder := "couldn't find resource\nrequest_detail=SECRET_AFTER_PLACEHOLDER"
				if tc.async {
					f.verdicts = []cloudcontrol.ProgressEvent{event(base.IN_PROGRESS, "task-placeholder", time.Now())}
					f.tasks["task-placeholder"] = []cloudcontrol.ProgressEvent{
						failed("task-placeholder", "NotFound", msgWithPlaceholder, time.Now()),
					}
				} else {
					f.submitErrs = []error{
						volcengineerr.NewRequestFailure(volcengineerr.New("NotFound", msgWithPlaceholder, nil), 404, "req-placeholder"),
					}
				}

				_, err := Run(context.Background(), f, Operation{
					Kind:          OperationUpdate,
					TypeName:      testType,
					Region:        "cn-beijing",
					Identifier:    testID,
					PatchDocument: []any{map[string]any{"op": "replace", "path": "/Description", "value": "x"}},
					StableToken:   stable,
					Timing:        fastTiming(),
				})
				if !tfresource.NotFound(err) {
					t.Fatalf("error = %v, want NotFoundError", err)
				}
				var opErr *OperationError
				if !errors.As(err, &opErr) || opErr.ErrorCode != "NotFound" || opErr.StatusMessage != "" {
					t.Fatalf("placeholder must omit reason and keep metadata: %+v", opErr)
				}
				if strings.Contains(err.Error(), "request_detail") || strings.Contains(err.Error(), "SECRET_AFTER_PLACEHOLDER") {
					t.Fatalf("placeholder promoted trailing detail line: %q", err.Error())
				}
			})
		}
	})

	t.Run("sync Create retryable 409 with NotFound marker in request_detail still retries and succeeds", func(t *testing.T) {
		f := newFakeCC()
		f.submitErrs = []error{
			volcengineerr.NewRequestFailure(
				volcengineerr.New("ResourceConflict", "Conflict.InvalidState: cluster busy\nrequest_detail=ref (HandlerErrorCode: NotFound)", nil),
				409,
				"req-409-retry",
			),
			nil,
		}
		ok := event(base.SUCCESS, "task-created", time.Now())
		ok.Identifier = str("cd-1|pd-ok")
		f.verdicts = []cloudcontrol.ProgressEvent{ok}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		res, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-409-nf-detail"),
			Timing:      fastTiming(),
		})
		if err != nil {
			t.Fatalf("Run() error = %v, want retry and success", err)
		}
		if f.submits != 2 || res.TaskID != "task-created" {
			t.Fatalf("submits=%d task=%q, want 2 / task-created", f.submits, res.TaskID)
		}
	})

	t.Run("cancel after multiline 503 sanitizes last SDK error details and keeps cancel chain", func(t *testing.T) {
		f := newFakeCC()
		f.submitErrs = []error{
			volcengineerr.NewRequestFailure(
				volcengineerr.New("ServiceUnavailable", "backend temporarily overloaded\nrequest_detail=SECRET_503_PAYLOAD", nil),
				503,
				"req-503-multiline",
			),
			context.Canceled,
		}

		_, err := Run(context.Background(), f, deleteOp(fastTiming()))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want wrapped context.Canceled", err)
		}
		msg := err.Error()
		for _, want := range []string{"status_code=503", "req-503-multiline", "ServiceUnavailable", "backend temporarily overloaded"} {
			if !strings.Contains(msg, want) {
				t.Fatalf("error %q missing %q", msg, want)
			}
		}
		if strings.Contains(msg, "request_detail") || strings.Contains(msg, "SECRET_503_PAYLOAD") {
			t.Fatalf("canceled retry leaked 503 request_detail: %q", msg)
		}
	})
}

func TestRunPreservesPriorFailureOn503ExhaustionAndGetTask403(t *testing.T) {
	t.Parallel()
	t.Run("replayed QuotaExceeded followed by 503 exhaustion preserves both", func(t *testing.T) {
		f := newFakeCC()
		stable := CreateOperationToken("Volcengine::VKE::NodePool", "uid-503-exhaust")
		old := time.Now().Add(-10 * time.Minute)
		f.byToken[stable] = failed("task-quota", "QuotaExceeded", "QuotaExceeded: group-max-number reached", old)
		err503 := volcengineerr.NewRequestFailure(volcengineerr.New("ServiceUnavailable", "backend unavailable", nil), 503, "req-503")
		f.submitErrs = []error{nil, err503, err503, err503}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: stable,
			Timing:      fastTiming(),
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		var rf volcengineerr.RequestFailure
		if !errors.As(err, &rf) || rf.StatusCode() != 503 {
			t.Fatalf("must preserve original 503 RequestFailure via Unwrap: %v", err)
		}
		if !strings.Contains(err.Error(), "prior_failure:") || !strings.Contains(err.Error(), "QuotaExceeded") || !strings.Contains(err.Error(), "task-quota") {
			t.Fatalf("503 exhaustion lost prior failure context: %q", err.Error())
		}
	})

	t.Run("replayed QuotaExceeded followed by GetTask 403 preserves both", func(t *testing.T) {
		f := newFakeCC()
		stable := CreateOperationToken("Volcengine::VKE::NodePool", "uid-gettask-403")
		old := time.Now().Add(-10 * time.Minute)
		f.byToken[stable] = failed("task-quota", "QuotaExceeded", "QuotaExceeded: group-max-number reached", old)
		f.verdicts = []cloudcontrol.ProgressEvent{
			event(base.IN_PROGRESS, "task-new", time.Now()),
		}
		f.getErrs = []error{
			volcengineerr.NewRequestFailure(volcengineerr.New("AccessDenied", "forbidden", nil), 403, "req-403"),
		}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: stable,
			Timing:      fastTiming(),
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		var rf volcengineerr.RequestFailure
		if !errors.As(err, &rf) || rf.StatusCode() != 403 {
			t.Fatalf("must preserve original 403 RequestFailure via Unwrap: %v", err)
		}
		if !strings.Contains(err.Error(), "prior_failure:") || !strings.Contains(err.Error(), "QuotaExceeded") || !strings.Contains(err.Error(), "task-quota") {
			t.Fatalf("GetTask 403 lost prior failure context: %q", err.Error())
		}
	})

	t.Run("GetTask STS credential refresh failure redacts response body and preserves task ID and Prior", func(t *testing.T) {
		f := newFakeCC()
		stable := CreateOperationToken("Volcengine::VKE::NodePool", "uid-gettask-sts")
		old := time.Now().Add(-10 * time.Minute)
		f.byToken[stable] = failed("task-quota", "QuotaExceeded", "QuotaExceeded: group-max-number reached", old)
		f.verdicts = []cloudcontrol.ProgressEvent{
			event(base.IN_PROGRESS, "task-sts-poll", time.Now()),
		}
		stsErr := errors.New(`STS service returned non-OK status: 403, body: {"ResponseMetadata":{"Error":{"Code":"InvalidToken"}},"Sensitive":"STS_SECRET_BODY"}`)
		f.getErrs = []error{stsErr}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: stable,
			Timing:      fastTiming(),
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !errors.Is(err, stsErr) {
			t.Fatalf("must preserve original STS error via Unwrap: %v", err)
		}
		msg := err.Error()
		if strings.Contains(msg, "STS_SECRET_BODY") || strings.Contains(msg, ", body:") {
			t.Fatalf("STS response body leaked into diagnostic: %q", msg)
		}
		if !strings.Contains(msg, "task-sts-poll") || !strings.Contains(msg, "STS service returned non-OK status: 403") || !strings.Contains(msg, "prior_failure:") || !strings.Contains(msg, "task-quota") {
			t.Fatalf("missing task ID, status, or prior failure in diagnostic: %q", msg)
		}
	})

	t.Run("AssumeRole STS failure redacts http code body on both submit and GetTask", func(t *testing.T) {
		assumeErr := errors.New(`assume target role: api AssumeRole http code 403 body {"ResponseMetadata":{"Error":{"Code":"InvalidAccessKey"}},"Secret":"ASSUME_ROLE_SECRET"}`)
		for _, phase := range []string{"submit", "poll"} {
			t.Run(phase, func(t *testing.T) {
				f := newFakeCC()
				if phase == "submit" {
					f.submitErrs = []error{assumeErr}
				} else {
					f.verdicts = []cloudcontrol.ProgressEvent{event(base.IN_PROGRESS, "task-assume", time.Now())}
					f.getErrs = []error{assumeErr}
				}
				state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
				_, err := Run(context.Background(), f, Operation{
					Kind:        OperationCreate,
					TypeName:    "Volcengine::VKE::NodePool",
					Region:      "cn-beijing",
					TargetState: &state,
					StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-assume-"+phase),
					Timing:      fastTiming(),
				})
				if !errors.Is(err, assumeErr) {
					t.Fatalf("must preserve original AssumeRole error via Unwrap: %v", err)
				}
				msg := err.Error()
				if strings.Contains(msg, "ASSUME_ROLE_SECRET") || strings.Contains(msg, " body ") {
					t.Fatalf("AssumeRole response body leaked into diagnostic: %q", msg)
				}
				if !strings.Contains(msg, "api AssumeRole http code 403") {
					t.Fatalf("missing AssumeRole status prefix in diagnostic: %q", msg)
				}
			})
		}
	})

	t.Run("retryable OIDC STS submit error exhaustion without prior failure redacts body", func(t *testing.T) {
		f := newFakeCC()
		oidcTimeoutErr := errors.New(`STS service returned non-OK status: 504, body: {"Error":{"Code":"RequestTimeout"},"Secret":"OIDC_TIMEOUT_SECRET"}`)
		f.submitErrs = []error{oidcTimeoutErr, oidcTimeoutErr, oidcTimeoutErr, oidcTimeoutErr}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-oidc-exhaust"),
			Timing:      fastTiming(),
		})
		if !errors.Is(err, oidcTimeoutErr) {
			t.Fatalf("must preserve original OIDC error via Unwrap: %v", err)
		}
		msg := err.Error()
		if strings.Contains(msg, "OIDC_TIMEOUT_SECRET") || strings.Contains(msg, ", body:") {
			t.Fatalf("retry-exhausted OIDC error leaked raw body: %q", msg)
		}
		if !strings.Contains(msg, "STS service returned non-OK status: 504") {
			t.Fatalf("missing STS status summary: %q", msg)
		}
	})

	t.Run("transient dial timeout wrapped in RequestError retries while operation ctx is active", func(t *testing.T) {
		f := newFakeCC()
		dialErr := volcengineerr.New("RequestError", "send request failed", &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded})
		f.submitErrs = []error{dialErr, nil}
		f.verdicts = []cloudcontrol.ProgressEvent{event(base.SUCCESS, "task-ok", time.Now())}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		res, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-dial-retry"),
			Timing:      fastTiming(),
		})
		if err != nil {
			t.Fatalf("expected retry after dial timeout to succeed, got %v", err)
		}
		if res.TaskID != "task-ok" || f.submits != 2 {
			t.Fatalf("expected 2 submits and task-ok, got submits=%d res=%+v", f.submits, res)
		}
	})

	t.Run("AssumeRole transport url.Error strips query parameters and preserves url.Error", func(t *testing.T) {
		f := newFakeCC()
		urlErr := &url.Error{
			Op:  "Get",
			URL: "https://sts.volcengineapi.com/?Action=AssumeRole&Policy=SECRET_SESSION_POLICY&RoleTrn=trn:iam::123:role/target",
			Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		}
		wrapped := fmt.Errorf("assume target role: %w", urlErr)
		f.submitErrs = []error{wrapped, wrapped, wrapped, wrapped}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-url-redact"),
			Timing:      fastTiming(),
		})
		var gotURL *url.Error
		if !errors.As(err, &gotURL) || gotURL != urlErr {
			t.Fatalf("must preserve original *url.Error via Unwrap: %v", err)
		}
		msg := err.Error()
		if strings.Contains(msg, "SECRET_SESSION_POLICY") || strings.Contains(msg, "RoleTrn=") {
			t.Fatalf("*url.Error query leaked into diagnostic: %q", msg)
		}
		if !strings.Contains(msg, "https://sts.volcengineapi.com/") || !strings.Contains(msg, "connection refused") {
			t.Fatalf("missing sanitized URL/cause in diagnostic: %q", msg)
		}
	})

	t.Run("canceled operation context during plain OIDC STS 403 preserves context.Canceled and STS error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		f := newFakeCC()
		stsErr := errors.New(`STS service returned non-OK status: 403, body: {"Secret":"OIDC_CANCELED_SECRET"}`)
		f.submitErrs = []error{stsErr}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(ctx, f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-oidc-canceled"),
			Timing:      fastTiming(),
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on canceled ctx during OIDC refresh, got %v", err)
		}
		if !errors.Is(err, stsErr) {
			t.Fatalf("expected original STS error preserved via Unwrap, got %v", err)
		}
		if strings.Contains(err.Error(), "OIDC_CANCELED_SECRET") || strings.Contains(err.Error(), ", body:") {
			t.Fatalf("STS response body leaked on canceled ctx: %q", err.Error())
		}
	})

	t.Run("flattened OIDC transport error strips URL userinfo with comma and query", func(t *testing.T) {
		f := newFakeCC()
		flatErr := errors.New(`failed to request STS service: Post "https://user:TOP,SECRET_PASS@sts.example.com:badport/?Policy=SECRET_POLICY": invalid port`)
		f.submitErrs = []error{flatErr}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-flat-url"),
			Timing:      fastTiming(),
		})
		if !errors.Is(err, flatErr) {
			t.Fatalf("must preserve original error via Unwrap: %v", err)
		}
		msg := err.Error()
		if strings.Contains(msg, "TOP,SECRET_PASS") || strings.Contains(msg, "SECRET_PASS") || strings.Contains(msg, "SECRET_POLICY") {
			t.Fatalf("flattened URL userinfo/query leaked: %q", msg)
		}
		if !strings.Contains(msg, "https://sts.example.com:badport/") {
			t.Fatalf("expected sanitized host preserved: %q", msg)
		}
	})

	t.Run("cancellation during submit backoff after SDK RequestError preserves *url.Error via OrigErr", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		f := newFakeCC()
		urlErr := &url.Error{
			Op:  "Post",
			URL: "https://cloudcontrol.volcengineapi.com/?Action=CreateResource&Token=SECRET_TOKEN",
			Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		}
		sdkReqErr := volcengineerr.New("RequestError", "send request failed", urlErr)
		f.submitErrs = []error{sdkReqErr}
		timing := fastTiming()
		timing.InitialBackoff = 5 * time.Second
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(ctx, f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-backoff-sdk-url"),
			Timing:      timing,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		var gotURL *url.Error
		if !errors.As(err, &gotURL) || gotURL != urlErr {
			t.Fatalf("expected *url.Error inside SDK RequestError.OrigErr() preserved via Unwrap: %v", err)
		}
		if strings.Contains(err.Error(), "SECRET_TOKEN") {
			t.Fatalf("query leaked during backoff cancel: %q", err.Error())
		}
	})

	t.Run("cancellation during backoff after replayed Conflict.Name does not classify as terminal conflict", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		f := newFakeCC()
		stable := CreateOperationToken("Volcengine::VKE::NodePool", "uid-replay-cancel")
		old := time.Now().Add(-10 * time.Minute)
		f.byToken[stable] = failed("task-old-conflict", "ResourceConflict", "Conflict.Name: pool already exists", old)
		timing := fastTiming()
		timing.InitialBackoff = 5 * time.Second
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(ctx, f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: stable,
			Timing:      timing,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if IsTerminalConflictError(err) {
			t.Fatalf("canceled wait after replayed Conflict.Name must not classify as terminal conflict: %v", err)
		}
		if !strings.Contains(err.Error(), "task-old-conflict") {
			t.Fatalf("expected replayed verdict preserved in diagnostic summary: %q", err.Error())
		}
	})

	t.Run("BatchedErrors with plain Go sub-errors terminates cleanly without infinite loop", func(t *testing.T) {
		plainA := errors.New("plain error A")
		plainB := errors.New("plain error B")
		batch := volcengineerr.NewBatchError("BatchedErrors", "multiple errors", []error{plainA, plainB})
		if got := contextCause(context.Background(), batch); got != nil {
			t.Fatalf("contextCause(batch) = %v, want nil", got)
		}
		causes := collectErrorCauses(context.Background(), batch)
		if len(causes) == 0 {
			t.Fatal("expected causes collected from batch")
		}
		batchCanceled := volcengineerr.NewBatchError(request.CanceledErrorCode, "canceled batch", []error{plainA, context.Canceled})
		if got := contextCause(context.Background(), batchCanceled); !errors.Is(got, context.Canceled) {
			t.Fatalf("contextCause(batchCanceled) = %v, want context.Canceled", got)
		}
	})

	t.Run("RequestFailure Message containing signed URL is redacted", func(t *testing.T) {
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{event(base.IN_PROGRESS, "task-rf-url", time.Now())}
		f.getErrs = []error{
			volcengineerr.NewRequestFailure(
				volcengineerr.New("AccessDenied", `signature mismatch for "https://user:RF_PASS@open.volcengineapi.com/?Action=GetTask&X-Security-Token=RF_SECRET_TOKEN"`, nil),
				403,
				"req-rf-url",
			),
		}
		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-rf-url"),
			Timing:      fastTiming(),
		})
		msg := err.Error()
		if strings.Contains(msg, "RF_PASS") || strings.Contains(msg, "RF_SECRET_TOKEN") {
			t.Fatalf("RequestFailure.Message leaked signed URL credentials: %q", msg)
		}
		if !strings.Contains(msg, "https://open.volcengineapi.com/") || !strings.Contains(msg, "req-rf-url") {
			t.Fatalf("expected sanitized URL and request ID preserved: %q", msg)
		}
	})

	t.Run("long URL password exceeding 512 runes is redacted before truncation", func(t *testing.T) {
		longPass := "LONG_SECRET_" + strings.Repeat("x", 600)
		raw := fmt.Sprintf(`failed to request STS service: Post "https://user:%s@sts.example.com/?Policy=LONG_POLICY": dial tcp`, longPass)
		sanitized := displayableStatusMessage(raw)
		if strings.Contains(sanitized, "LONG_SECRET_") || strings.Contains(sanitized, "LONG_POLICY") {
			t.Fatalf("long URL password leaked before redaction: %q", sanitized)
		}
		if !strings.Contains(sanitized, "https://sts.example.com/") {
			t.Fatalf("expected sanitized host after redaction: %q", sanitized)
		}
	})

	t.Run("RequestError summary preserves sanitized transport cause for DNS/dial/TLS", func(t *testing.T) {
		f := newFakeCC()
		urlErr := &url.Error{
			Op:  "Post",
			URL: "https://cloudcontrol.volcengineapi.com/?Action=CreateResource&Token=DNS_SECRET",
			Err: &net.DNSError{Err: "no such host", Name: "cloudcontrol.volcengineapi.com"},
		}
		sdkErr := volcengineerr.New("RequestError", "send request failed", urlErr)
		f.submitErrs = []error{sdkErr, sdkErr, sdkErr, sdkErr}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-req-dns"),
			Timing:      fastTiming(),
		})
		msg := err.Error()
		if strings.Contains(msg, "DNS_SECRET") {
			t.Fatalf("RequestError summary leaked query token: %q", msg)
		}
		if !strings.Contains(msg, "no such host") || !strings.Contains(msg, "https://cloudcontrol.volcengineapi.com/") {
			t.Fatalf("RequestError summary must preserve sanitized DNS cause: %q", msg)
		}
	})

	t.Run("CliSsoTokenRefreshFailed does not expose OAuthAPIError raw response body", func(t *testing.T) {
		f := newFakeCC()
		oauthErr := errors.New(`oauth API error (status=400): {"error":"invalid_grant","raw_secret_body":"SSO_RAW_BODY_SECRET"}`)
		ssoErr := volcengineerr.New("CliSsoTokenRefreshFailed", "CLI SSO token refresh failed, please run ve sso login again", oauthErr)
		f.submitErrs = []error{ssoErr}

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-sso-refresh"),
			Timing:      fastTiming(),
		})
		if !errors.Is(err, oauthErr) {
			t.Fatalf("must preserve underlying OAuth error via Unwrap: %v", err)
		}
		msg := err.Error()
		if strings.Contains(msg, "SSO_RAW_BODY_SECRET") || strings.Contains(msg, "invalid_grant") {
			t.Fatalf("SSO OAuthAPIError response body leaked into diagnostic: %q", msg)
		}
		if !strings.Contains(msg, "CliSsoTokenRefreshFailed") || !strings.Contains(msg, "ve sso login") {
			t.Fatalf("expected outer SSO code and relogin hint preserved: %q", msg)
		}
	})

	t.Run("uncomparable value SDK error request.ErrInvalidParams does not panic", func(t *testing.T) {
		invalidParams := request.ErrInvalidParams{Context: "CreateResourceInput"}
		invalidParams.Add(request.NewErrParamRequired("TypeName"))
		wrapped := volcengineerr.New("RequestError", "send request failed", invalidParams)
		if got := formatErrorSummary(context.Background(), wrapped); !strings.Contains(got, "RequestError") {
			t.Fatalf("unexpected summary for ErrInvalidParams: %q", got)
		}
		if got := formatErrorSummary(context.Background(), invalidParams); got == "" {
			t.Fatal("expected non-empty summary for direct ErrInvalidParams")
		}
		causes := collectErrorCauses(context.Background(), invalidParams)
		if len(causes) == 0 {
			t.Fatal("expected causes collected for ErrInvalidParams")
		}
	})

	t.Run("cancellation during submit backoff preserves both context sentinel and *url.Error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		f := newFakeCC()
		urlErr := &url.Error{
			Op:  "Get",
			URL: "https://sts.volcengineapi.com/?Policy=SECRET_BACKOFF_POLICY",
			Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		}
		f.submitErrs = []error{urlErr}
		timing := fastTiming()
		timing.InitialBackoff = 5 * time.Second
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()

		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(ctx, f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-backoff-url"),
			Timing:      timing,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		var gotURL *url.Error
		if !errors.As(err, &gotURL) || gotURL != urlErr {
			t.Fatalf("expected *url.Error preserved alongside context.Canceled: %v", err)
		}
		if strings.Contains(err.Error(), "SECRET_BACKOFF_POLICY") {
			t.Fatalf("query leaked during backoff cancel: %q", err.Error())
		}
	})

	t.Run("in-flight SDK RequestCanceled preserves context.Canceled and DeadlineExceeded", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			target error
			code   string
			phase  string
		}{
			{name: "submit canceled", target: context.Canceled, code: request.CanceledErrorCode, phase: "submit"},
			{name: "submit deadline exceeded", target: context.DeadlineExceeded, code: request.CanceledErrorCode, phase: "submit"},
			{name: "poll canceled", target: context.Canceled, code: request.CanceledErrorCode, phase: "poll"},
			{name: "poll deadline exceeded", target: context.DeadlineExceeded, code: request.CanceledErrorCode, phase: "poll"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeCC()
				sdkErr := volcengineerr.New(tc.code, "request context canceled", tc.target)
				if isRetryableTransportError(context.Background(), sdkErr) {
					t.Fatalf("isRetryableTransportError(%v) = true, want false", sdkErr)
				}
				if tc.phase == "submit" {
					f.submitErrs = []error{sdkErr}
				} else {
					f.verdicts = []cloudcontrol.ProgressEvent{event(base.IN_PROGRESS, "task-ctx", time.Now())}
					f.getErrs = []error{sdkErr}
				}
				state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
				_, err := Run(context.Background(), f, Operation{
					Kind:        OperationCreate,
					TypeName:    "Volcengine::VKE::NodePool",
					Region:      "cn-beijing",
					TargetState: &state,
					StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-ctx-"+tc.name),
					Timing:      fastTiming(),
				})
				if !errors.Is(err, tc.target) {
					t.Fatalf("errors.Is(err, %v) = false; err=%v", tc.target, err)
				}
				if !strings.Contains(err.Error(), tc.target.Error()) {
					t.Fatalf("display summary must include %q to distinguish deadline vs cancel: %q", tc.target.Error(), err.Error())
				}
				var ve volcengineerr.Error
				if !errors.As(err, &ve) || ve.Code() != tc.code {
					t.Fatalf("must preserve SDK error via Unwrap: err=%v ve=%v", err, ve)
				}
				if f.submits != 1 {
					t.Fatalf("context cancellation must not retry submit: submits=%d", f.submits)
				}
			})
		}
	})
}

func TestRunConflictCodePrecision(t *testing.T) {
	t.Parallel()
	t.Run("async ResourceConflict with Duplicate prefix stops on attempt 1", func(t *testing.T) {
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{
			failed("task-dup", "ResourceConflict", "Duplicate: name already exists", time.Now()),
		}
		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-dup-async"),
			Timing:      fastTiming(),
		})
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.Class != FailureTerminal || f.submits != 1 {
			t.Fatalf("Duplicate prefix must stop immediately: submits=%d opErr=%+v err=%v", f.submits, opErr, err)
		}
	})

	t.Run("sync 409 ResourceConflict with Duplicate prefix stops on attempt 1", func(t *testing.T) {
		f := newFakeCC()
		f.submitErrs = []error{
			volcengineerr.NewRequestFailure(volcengineerr.New("ResourceConflict", "Duplicate: name already exists", nil), 409, "req-dup"),
		}
		state := map[string]any{"ClusterId": "cd-1", "Name": "pool-a"}
		_, err := Run(context.Background(), f, Operation{
			Kind:        OperationCreate,
			TypeName:    "Volcengine::VKE::NodePool",
			Region:      "cn-beijing",
			TargetState: &state,
			StableToken: CreateOperationToken("Volcengine::VKE::NodePool", "uid-dup-sync"),
			Timing:      fastTiming(),
		})
		var opErr *OperationError
		if !errors.As(err, &opErr) || opErr.Class != FailureTerminal || f.submits != 1 {
			t.Fatalf("sync 409 Duplicate prefix must stop immediately: submits=%d opErr=%+v err=%v", f.submits, opErr, err)
		}
	})

	t.Run("transient conflict mentioning resource name alreadyexists retries and succeeds", func(t *testing.T) {
		f := newFakeCC()
		f.verdicts = []cloudcontrol.ProgressEvent{
			failed("task-lock", "ResourceConflict", "ResourceConflict: Conflict.InvalidState: nodepool alreadyexists is updating", time.Now()),
			event(base.SUCCESS, "task-ok", time.Now()),
		}
		res, err := Run(context.Background(), f, deleteOp(fastTiming()))
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if res.TaskID != "task-ok" || f.submits != 2 {
			t.Fatalf("expected retry and success, got task=%q submits=%d", res.TaskID, f.submits)
		}
	})
}
