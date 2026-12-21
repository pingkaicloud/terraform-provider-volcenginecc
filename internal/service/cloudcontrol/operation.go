// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd.
// SPDX-License-Identifier: MPL-2.0

package cloudcontrol

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/volcengine/volcengine-go-sdk/volcengine/request"
	"github.com/volcengine/volcengine-go-sdk/volcengine/volcengineerr"

	"github.com/volcengine/terraform-provider-volcenginecc/internal/base"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/tfresource"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/util"
)

// API is the minimal Cloud Control surface used by the operation executor.
// *cloudcontrol.CloudControl satisfies it; tests inject a fake.
type API interface {
	CreateResourceWithContext(ctx context.Context, input *cloudcontrol.CreateResourceInput, opts ...request.Option) (*cloudcontrol.CreateResourceOutput, error)
	UpdateResourceWithContext(ctx context.Context, input *cloudcontrol.UpdateResourceInput, opts ...request.Option) (*cloudcontrol.UpdateResourceOutput, error)
	DeleteResourceWithContext(ctx context.Context, input *cloudcontrol.DeleteResourceInput, opts ...request.Option) (*cloudcontrol.DeleteResourceOutput, error)
	GetTaskWithContext(ctx context.Context, input *cloudcontrol.GetTaskInput, opts ...request.Option) (*cloudcontrol.GetTaskOutput, error)
}

// OperationKind identifies which Cloud Control mutation an Operation performs.
type OperationKind string

const (
	OperationCreate OperationKind = "create"
	OperationUpdate OperationKind = "update"
	OperationDelete OperationKind = "delete"
)

// Operation describes one logical Cloud Control mutation.
//
// StableToken is the deterministic ClientToken derived from the resource
// identity. It is only meant to protect an attempt whose outcome is unknown
// (timeout, provider restart while the task is still running). Cloud Control
// replays the original task for a repeated token, including a task that has
// already FAILED, so once a FAILED verdict is observed the executor moves to a
// fresh AttemptToken instead of replaying the same failure forever.
type Operation struct {
	Kind          OperationKind
	TypeName      string
	Region        string
	Identifier    string          // update / delete
	TargetState   *map[string]any // create
	PatchDocument []any           // update
	StableToken   string
	// Timeout bounds the whole operation including in-operation retries.
	// Zero means DefaultOperationTimeout.
	Timeout time.Duration
	// Timing overrides poll and backoff intervals; nil means defaults.
	Timing *Timing
}

// Timing controls waiting behaviour. Tests shorten it.
type Timing struct {
	InitialPoll    time.Duration
	PollInterval   time.Duration
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	// MaxAttempts is the maximum number of Cloud Control submissions per
	// operation, counting the first stable-token submission.
	MaxAttempts int
	// ReplaySkew tolerates clock drift between the provider and Cloud Control
	// when deciding whether an event is a replay of an older task.
	ReplaySkew time.Duration
	// MaxTaskPollFailures is the number of consecutive GetTask transport
	// failures tolerated before the operation gives up.
	MaxTaskPollFailures int
}

// DefaultOperationTimeout bounds an operation without an explicit timeout.
const DefaultOperationTimeout = 120 * time.Minute

// updateSuccessReplaySkew is a tight clock-skew tolerance for detecting a
// cached synchronous SUCCESS on OperationUpdate without misclassifying a
// fresh synchronous response (which could race with cloud read-after-write).
const updateSuccessReplaySkew = 5 * time.Second

var defaultTiming = Timing{
	InitialPoll:         time.Second,
	PollInterval:        10 * time.Second,
	InitialBackoff:      5 * time.Second,
	MaxBackoff:          60 * time.Second,
	MaxAttempts:         6,
	ReplaySkew:          60 * time.Second,
	MaxTaskPollFailures: 5,
}

// Result is the terminal outcome of a successful operation.
type Result struct {
	Event    *cloudcontrol.ProgressEvent
	TaskID   string
	Attempts int
	Replayed bool // Cached synchronous update success predating this attempt.
}

// OperationError carries the last Cloud Control verdict for a failed
// operation. It intentionally excludes request payloads.
type OperationError struct {
	Kind          OperationKind
	TypeName      string
	Identifier    string
	TaskID        string
	RequestID     string
	ErrorCode     string
	StatusMessage string
	EventTime     time.Time
	Attempts      int
	Class         FailureClass
	// Prior records the first FAILED verdict seen during the same Run call
	// (such as a replayed quota error on the stable token) when a later attempt
	// fails with a different error code or message (such as Conflict.Name).
	Prior *OperationError
	// Cause preserves the underlying SDK error when a non-retryable submission
	// error (such as a synchronous HTTP 409 ResourceConflict) is normalized
	// into an OperationError. It is exposed via Unwrap() and intentionally
	// omitted from Error() so raw request payloads are never surfaced.
	Cause error
}

func (e *OperationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (e *OperationError) Error() string {
	eventTime := "-"
	if !e.EventTime.IsZero() {
		eventTime = e.EventTime.Format(time.RFC3339)
	}
	msg := fmt.Sprintf("Cloud Control %s failed: type=%q identifier=%q task_id=%q request_id=%q error_code=%q status_message=%q event_time=%s attempts=%d class=%s",
		e.Kind, e.TypeName, e.Identifier, e.TaskID, e.RequestID, e.ErrorCode, displayableStatusMessage(e.StatusMessage), eventTime, e.Attempts, e.Class)
	if e.Prior == nil {
		return msg
	}
	return fmt.Sprintf("%s (%s)", msg, formatPriorFailure(e.Prior))
}

func formatPriorFailure(prior *OperationError) string {
	priorTime := "-"
	if !prior.EventTime.IsZero() {
		priorTime = prior.EventTime.Format(time.RFC3339)
	}
	return fmt.Sprintf("prior_failure: task_id=%q request_id=%q error_code=%q status_message=%q event_time=%s class=%s",
		prior.TaskID, prior.RequestID, prior.ErrorCode, displayableStatusMessage(prior.StatusMessage), priorTime, prior.Class)
}

type summarizedError struct {
	summary string
	causes  []error
}

func (e *summarizedError) Error() string {
	return e.summary
}

func (e *summarizedError) Unwrap() []error {
	return e.causes
}

func collectErrorCauses(ctx context.Context, errs ...error) []error {
	causes := make([]error, 0, len(errs)+2)
	add := func(err error) {
		if err == nil {
			return
		}
		for _, existing := range causes {
			if errors.Is(existing, err) {
				return
			}
		}
		causes = append(causes, err)
	}
	for _, err := range errs {
		add(err)
		// Pinned volcengine-go-sdk errors do not implement Unwrap(); expose their
		// nested SDK errors safely (using OrigErrs() on BatchedErrors) so callers
		// can inspect transport causes such as *url.Error with errors.Is/errors.As.
		walkSDKErrors(err, func(cur error, _ int) bool {
			add(cur)
			return true
		})
	}
	for _, err := range errs {
		if ctxErr := contextCause(ctx, err); ctxErr != nil {
			add(ctxErr)
		}
	}
	return causes
}

func newSummarizedError(ctx context.Context, prefix string, cause error) error {
	if cause == nil {
		return nil
	}
	summary := formatErrorSummary(ctx, cause)
	switch {
	case prefix != "" && summary != "":
		summary = prefix + ": " + summary
	case prefix != "":
		summary = prefix
	}
	return &summarizedError{
		summary: summary,
		causes:  collectErrorCauses(ctx, cause),
	}
}

// finalizeNonOperationError ensures every non-OperationError returned by Run
// displays only sanitized metadata/summary (never raw STS or request bodies),
// appends any prior failure, and preserves both cause and context sentinels
// through Unwrap().
func finalizeNonOperationError(ctx context.Context, err error, first *OperationError) error {
	if err == nil {
		return nil
	}
	var opErr *OperationError
	if errors.As(err, &opErr) {
		return err
	}
	summary := formatErrorSummary(ctx, err)
	if first != nil {
		prior := formatPriorFailure(first)
		if summary != "" {
			summary = fmt.Sprintf("%s (%s)", summary, prior)
		} else {
			summary = prior
		}
	}
	return &summarizedError{
		summary: summary,
		causes:  collectErrorCauses(ctx, err),
	}
}

func attachPriorFailure(current, first *OperationError) {
	if current == nil || first == nil || current == first {
		return
	}
	if current.ErrorCode == first.ErrorCode && displayableStatusMessage(current.StatusMessage) == displayableStatusMessage(first.StatusMessage) {
		return
	}
	priorCopy := *first
	priorCopy.StatusMessage = displayableStatusMessage(first.StatusMessage)
	priorCopy.Prior = nil
	priorCopy.Cause = nil
	current.Prior = &priorCopy
}

type sdkErrorInfo struct {
	statusCode       int
	requestID        string
	code             string
	message          string
	isRequestFailure bool
	hasOrig          bool
}

func extractSDKError(err error) (sdkErrorInfo, bool) {
	var rf volcengineerr.RequestFailure
	if errors.As(err, &rf) {
		return sdkErrorInfo{
			statusCode:       rf.StatusCode(),
			requestID:        rf.RequestID(),
			code:             rf.Code(),
			message:          rf.Message(),
			isRequestFailure: true,
			hasOrig:          rf.OrigErr() != nil,
		}, true
	}
	var ve volcengineerr.Error
	if errors.As(err, &ve) {
		return sdkErrorInfo{
			code:    ve.Code(),
			message: ve.Message(),
			hasOrig: ve.OrigErr() != nil,
		}, true
	}
	return sdkErrorInfo{}, false
}

func (op Operation) newError(attempt int, class FailureClass) *OperationError {
	return &OperationError{
		Kind:       op.Kind,
		TypeName:   op.TypeName,
		Identifier: op.Identifier,
		Attempts:   attempt,
		Class:      class,
	}
}

func normalizeSubmitError(ctx context.Context, op Operation, attempt int, firstFailure *OperationError, lastErr, err error) error {
	if contextCause(ctx, err) != nil {
		return wrapLast(ctx, newSummarizedError(ctx, "", err), lastErr, firstFailure)
	}
	if info, ok := extractSDKError(err); ok && (info.isRequestFailure || !info.hasOrig) {
		opErr := op.newError(attempt, FailureTerminal)
		opErr.RequestID = info.requestID
		opErr.ErrorCode = info.code
		opErr.StatusMessage = info.message
		opErr.Cause = err
		attachPriorFailure(opErr, firstFailure)
		return opErr
	}
	return wrapLast(ctx, newSummarizedError(ctx, "", err), lastErr, firstFailure)
}

func wrapNotFoundSubmitError(op Operation, attempt int, firstFailure *OperationError, err error) error {
	opErr := op.newError(attempt, FailureNotFound)
	opErr.Cause = err

	info, hasSDK := extractSDKError(err)
	if hasSDK {
		opErr.RequestID = info.requestID
		opErr.ErrorCode = info.code
	}

	var nf *tfresource.NotFoundError
	errors.As(err, &nf)

	var rawReason string
	switch {
	case nf != nil && displayableNotFoundReason(nf.Message) != "":
		// Honor an explicit user-facing NotFoundError.Message before falling
		// back to SDK fields or LastError so internal details never leak.
		rawReason = nf.Message
	case hasSDK:
		rawReason = info.message
	case nf != nil && nf.LastError != nil:
		rawReason = nf.LastError.Error()
	default:
		rawReason = err.Error()
	}

	return newNotFoundError(opErr, rawReason, firstFailure)
}

// newNotFoundError finalizes a Cloud Control NotFound OperationError into a
// tfresource.NotFoundError. Both synchronous submit NotFound errors (HTTP 404,
// SDK NotFound, compatibility text errors) and asynchronous GetTask FAILED
// NotFound events share this path so StatusMessage always surfaces only a
// single displayable reason line while preserving ErrorCode, TaskID,
// RequestID, and any Prior failure.
func newNotFoundError(opErr *OperationError, rawReason string, firstFailure *OperationError) *tfresource.NotFoundError {
	opErr.Class = FailureNotFound
	opErr.StatusMessage = displayableNotFoundReason(rawReason)
	if opErr.ErrorCode == "" && opErr.StatusMessage != "" {
		opErr.ErrorCode = "NotFound"
	}
	attachPriorFailure(opErr, firstFailure)
	return &tfresource.NotFoundError{
		LastError: opErr,
		Message:   opErr.Error(),
	}
}

// displayableStatusMessage returns the first bounded, user-facing summary line
// from a Cloud Control status or error message so trailing detail lines (such
// as request dumps) never surface in Terraform diagnostics or prior_failure
// summaries.
func displayableStatusMessage(text string) string {
	return firstDisplayableLine(text, false)
}

// displayableNotFoundReason extracts a single bounded, user-facing reason line
// from a NotFound message, skipping the generic "couldn't find resource"
// placeholder and stopping at the first displayable line so trailing detail
// lines (even if they reference HandlerErrorCode: NotFound) are never promoted.
func displayableNotFoundReason(text string) string {
	return firstDisplayableLine(text, true)
}

func firstDisplayableLine(text string, skipGenericNotFound bool) string {
	if text == "" {
		return ""
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		msg := strings.Join(strings.Fields(strings.TrimSpace(line)), " ")
		if msg == "" {
			continue
		}
		if skipGenericNotFound && msg == "couldn't find resource" {
			// Do not advance into subsequent lines (which may contain trailing
			// request_detail lines); omit the reason and let structured fields
			// (error_code, request_id, task_id) identify the failure.
			return ""
		}
		// Redact sensitive bodies and URL credentials on the full line BEFORE
		// applying the rune length cap so truncation can never split a URL before '@'.
		msg = redactSensitiveErrorText(msg)
		if msg == "" {
			return ""
		}
		const maxDisplayableStatusLen = 512
		if runes := []rune(msg); len(runes) > maxDisplayableStatusLen {
			msg = string(runes[:maxDisplayableStatusLen]) + "..."
		}
		return msg
	}
	return ""
}

// submission is the normalized view of a Create/Update/Delete response.
type submission struct {
	event     cloudcontrol.ProgressEvent
	requestID string
}

// Run executes op until it reaches a terminal verdict.
//
// Flow per attempt:
//
//	submit(token)
//	  SUCCESS               -> done
//	  IN_PROGRESS | PENDING -> poll GetTask until terminal
//	  FAILED NotFound       -> tfresource.NotFoundError
//	  FAILED replay/retry   -> new AttemptToken, backoff, next attempt
//	  FAILED terminal       -> OperationError
//
// The first attempt always uses op.StableToken so an in-flight task from a
// previous process is resumed rather than duplicated.
func Run(ctx context.Context, api API, op Operation) (*Result, error) {
	if err := op.validate(); err != nil {
		return nil, err
	}
	timing := op.timing()
	timeout := op.Timeout
	if timeout <= 0 {
		timeout = DefaultOperationTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	token := op.StableToken
	var tokenStart time.Time
	backoff := timing.InitialBackoff
	var lastErr error
	var firstFailure *OperationError

	for attempt := 1; attempt <= timing.MaxAttempts; attempt++ {
		attemptStart := time.Now()
		if tokenStart.IsZero() {
			tokenStart = attemptStart
		}
		sub, err := op.submit(ctx, api, token)
		if err != nil {
			if tfresource.NotFound(err) {
				return nil, wrapNotFoundSubmitError(op, attempt, firstFailure, err)
			}
			if !isRetryableTransportError(ctx, err) {
				return nil, normalizeSubmitError(ctx, op, attempt, firstFailure, lastErr, err)
			}
			// The request may or may not have been accepted; keep the same token so
			// a resubmission is idempotent against the server.
			lastErr = err
			if attempt == timing.MaxAttempts {
				break
			}
			tflog.Warn(ctx, "Cloud Control submission failed, retrying with the same token", map[string]interface{}{
				"operation": string(op.Kind),
				"type":      op.TypeName,
				"id":        op.Identifier,
				"attempt":   attempt,
				"error":     formatErrorSummary(ctx, err),
			})
			if err := sleep(ctx, backoff); err != nil {
				return nil, wrapLast(ctx, err, lastErr, firstFailure)
			}
			backoff = nextBackoff(backoff, timing.MaxBackoff)
			continue
		}

		event := sub.event
		status := util.ToString(event.OperationStatus)
		taskID := util.ToString(event.TaskID)
		tflog.Info(ctx, "Cloud Control operation submitted", map[string]interface{}{
			"operation":  string(op.Kind),
			"type":       op.TypeName,
			"id":         op.Identifier,
			"attempt":    attempt,
			"status":     status,
			"task_id":    taskID,
			"request_id": sub.requestID,
		})

		switch status {
		case base.SUCCESS:
			return &Result{
				Event:    &event,
				TaskID:   taskID,
				Attempts: attempt,
				Replayed: op.Kind == OperationUpdate && isReplay(event.EventTime, tokenStart, updateSuccessReplaySkew),
			}, nil
		case base.IN_PROGRESS, base.PENDING:
			if taskID == "" {
				return nil, finalizeNonOperationError(ctx, fmt.Errorf("Cloud Control %s returned %s without a task ID (request_id=%q)", op.Kind, status, sub.requestID), firstFailure)
			}
			polled, err := awaitTask(ctx, api, taskID, status, timing)
			if err != nil {
				return nil, finalizeNonOperationError(ctx, err, firstFailure)
			}
			if util.ToString(polled.OperationStatus) == base.SUCCESS {
				return &Result{Event: polled, TaskID: taskID, Attempts: attempt}, nil
			}
			event = *polled
		case base.FAILED:
			// handled below
		default:
			return nil, finalizeNonOperationError(ctx, fmt.Errorf("Cloud Control %s returned an unexpected status: status=%q request_id=%q task_id=%q", op.Kind, status, sub.requestID, taskID), firstFailure)
		}

		// FAILED verdict, either synchronous or after polling.
		opErr := op.newError(attempt, "")
		opErr.TaskID = util.ToString(event.TaskID)
		opErr.RequestID = sub.requestID
		opErr.ErrorCode = util.ToString(event.ErrorCode)
		opErr.StatusMessage = util.ToString(event.StatusMessage)
		opErr.EventTime = event.EventTime
		if isCloudControlNotFoundProgressEvent(&event) {
			return nil, newNotFoundError(opErr, opErr.StatusMessage, firstFailure)
		}
		if op.Kind == OperationCreate && util.ToString(event.Identifier) != "" {
			// A failed create that already produced an identifier may have left a
			// partial resource behind. Re-submitting would risk a duplicate.
			opErr.Class = FailureTerminal
			opErr.Identifier = util.ToString(event.Identifier)
			attachPriorFailure(opErr, firstFailure)
			return nil, opErr
		}
		replay := isReplay(event.EventTime, attemptStart, timing.ReplaySkew)
		opErr.Class = classifyFailure(&event)
		// Do not retry an indexed remove patch in place after ConcurrentModification;
		// the remote array order may have changed and requires a fresh read/plan.
		if op.Kind == OperationUpdate && opErr.Class == FailureRetryable &&
			hasIndexedRemove(op.PatchDocument) && isConcurrentModificationEvent(&event) {
			opErr.Class = FailureTerminal
		}
		if replay && opErr.Class != FailureRetryable {
			opErr.Class = FailureReplayed
		}
		if firstFailure == nil {
			firstFailure = opErr
		}
		attachPriorFailure(opErr, firstFailure)
		lastErr = opErr
		if opErr.Class == FailureTerminal {
			return nil, opErr
		}
		if attempt == timing.MaxAttempts {
			break
		}
		tflog.Warn(ctx, "Cloud Control operation failed, retrying with a new client token", map[string]interface{}{
			"operation":  string(op.Kind),
			"type":       op.TypeName,
			"id":         op.Identifier,
			"attempt":    attempt,
			"task_id":    opErr.TaskID,
			"error_code": opErr.ErrorCode,
			"replay":     replay,
			"class":      string(opErr.Class),
		})
		token = AttemptToken(op.StableToken)
		tokenStart = time.Time{}
		if err := sleep(ctx, backoff); err != nil {
			return nil, wrapLast(ctx, err, lastErr, firstFailure)
		}
		backoff = nextBackoff(backoff, timing.MaxBackoff)
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("Cloud Control %s exhausted %d attempts", op.Kind, timing.MaxAttempts)
	}
	return nil, finalizeNonOperationError(ctx, lastErr, firstFailure)
}

func (op Operation) validate() error {
	if op.TypeName == "" {
		return errors.New("Cloud Control operation requires a type name")
	}
	if op.StableToken == "" {
		return errors.New("Cloud Control operation requires a stable client token")
	}
	switch op.Kind {
	case OperationCreate:
		if op.TargetState == nil {
			return errors.New("Cloud Control create requires a target state")
		}
	case OperationUpdate:
		if op.Identifier == "" {
			return errors.New("Cloud Control update requires an identifier")
		}
	case OperationDelete:
		if op.Identifier == "" {
			return errors.New("Cloud Control delete requires an identifier")
		}
	default:
		return fmt.Errorf("unsupported Cloud Control operation %q", op.Kind)
	}
	return nil
}

func (op Operation) timing() Timing {
	if op.Timing == nil {
		return defaultTiming
	}
	t := *op.Timing
	if t.InitialPoll <= 0 {
		t.InitialPoll = defaultTiming.InitialPoll
	}
	if t.PollInterval <= 0 {
		t.PollInterval = defaultTiming.PollInterval
	}
	if t.InitialBackoff <= 0 {
		t.InitialBackoff = defaultTiming.InitialBackoff
	}
	if t.MaxBackoff <= 0 {
		t.MaxBackoff = defaultTiming.MaxBackoff
	}
	if t.MaxAttempts <= 0 {
		t.MaxAttempts = defaultTiming.MaxAttempts
	}
	if t.ReplaySkew < 0 {
		t.ReplaySkew = defaultTiming.ReplaySkew
	}
	if t.MaxTaskPollFailures <= 0 {
		t.MaxTaskPollFailures = defaultTiming.MaxTaskPollFailures
	}
	return t
}

func (op Operation) submit(ctx context.Context, api API, token string) (*submission, error) {
	switch op.Kind {
	case OperationCreate:
		out, err := api.CreateResourceWithContext(ctx, &cloudcontrol.CreateResourceInput{
			TypeName:    util.StringPtr(op.TypeName),
			RegionID:    op.Region,
			ClientToken: util.StringPtr(token),
			TargetState: op.TargetState,
		})
		if err != nil {
			return nil, wrapCloudControlNotFound(err)
		}
		if out == nil || out.OperationStatus == nil {
			return nil, errors.New("Cloud Control CreateResource returned an empty operation status")
		}
		return &submission{event: out.ProgressEvent, requestID: out.GetRequestId()}, nil
	case OperationUpdate:
		out, err := api.UpdateResourceWithContext(ctx, &cloudcontrol.UpdateResourceInput{
			TypeName:      util.StringPtr(op.TypeName),
			RegionID:      util.StringPtr(op.Region),
			Identifier:    util.StringPtr(op.Identifier),
			ClientToken:   util.StringPtr(token),
			PatchDocument: op.PatchDocument,
		})
		if err != nil {
			return nil, wrapCloudControlNotFound(err)
		}
		if out == nil || out.OperationStatus == nil {
			return nil, errors.New("Cloud Control UpdateResource returned an empty operation status")
		}
		return &submission{event: out.ProgressEvent, requestID: out.GetRequestId()}, nil
	case OperationDelete:
		out, err := api.DeleteResourceWithContext(ctx, &cloudcontrol.DeleteResourceInput{
			TypeName:    util.StringPtr(op.TypeName),
			RegionID:    util.StringPtr(op.Region),
			Identifier:  util.StringPtr(op.Identifier),
			ClientToken: util.StringPtr(token),
		})
		if err != nil {
			return nil, wrapCloudControlNotFound(err)
		}
		if out == nil || out.OperationStatus == nil {
			return nil, errors.New("Cloud Control DeleteResource returned an empty operation status")
		}
		return &submission{event: out.ProgressEvent, requestID: out.GetRequestId()}, nil
	}
	return nil, fmt.Errorf("unsupported Cloud Control operation %q", op.Kind)
}

// awaitTask polls GetTask until the task leaves IN_PROGRESS/PENDING. It
// returns the terminal event for both SUCCESS and FAILED so the caller can
// classify FAILED consistently with synchronous failures.
func awaitTask(ctx context.Context, api API, taskID, lastStatus string, timing Timing) (*cloudcontrol.ProgressEvent, error) {
	started := time.Now()
	polls := 0
	failures := 0
	var lastPollErr error
	waitError := func(err error) error {
		prefix := fmt.Sprintf("await get task %q (last_status=%s, elapsed=%s, polls=%d)",
			taskID, lastStatus, time.Since(started).Round(time.Millisecond), polls)
		outErr := newSummarizedError(ctx, prefix, err)
		if lastPollErr != nil {
			return wrapLast(ctx, outErr, newSummarizedError(ctx, fmt.Sprintf("invoke get task %q", taskID), lastPollErr), nil)
		}
		return outErr
	}
	if err := sleep(ctx, timing.InitialPoll); err != nil {
		return nil, waitError(err)
	}
	for {
		polls++
		out, err := api.GetTaskWithContext(ctx, &cloudcontrol.GetTaskInput{TaskID: util.StringPtr(taskID)})
		if err != nil {
			if !isRetryableTransportError(ctx, err) {
				if contextCause(ctx, err) != nil {
					return nil, waitError(err)
				}
				return nil, newSummarizedError(ctx, fmt.Sprintf("invoke get task %q", taskID), err)
			}
			lastPollErr = err
			failures++
			if failures >= timing.MaxTaskPollFailures {
				return nil, newSummarizedError(ctx, fmt.Sprintf("invoke get task %q failed %d times", taskID, failures), err)
			}
		} else {
			failures = 0
			lastPollErr = nil
			if out == nil || out.OperationStatus == nil {
				return nil, fmt.Errorf("get task %q returned an empty operation status", taskID)
			}
			lastStatus = util.ToString(out.OperationStatus)
			switch lastStatus {
			case base.SUCCESS, base.FAILED:
				event := out.ProgressEvent
				return &event, nil
			case base.IN_PROGRESS, base.PENDING:
			default:
				return nil, fmt.Errorf("get task returned an unexpected status: status=%q task_id=%q type=%q identifier=%q",
					lastStatus, util.ToString(out.TaskID), util.ToString(out.TypeName), util.ToString(out.Identifier))
			}
		}
		if err := sleep(ctx, timing.PollInterval); err != nil {
			return nil, waitError(err)
		}
	}
}

func hasIndexedRemove(patch []any) bool {
	for _, item := range patch {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		op, _ := m["op"].(string)
		path, _ := m["path"].(string)
		if !strings.EqualFold(op, "remove") {
			continue
		}
		for _, seg := range strings.Split(path, "/") {
			if isArrayIndexSegment(seg) {
				return true
			}
		}
	}
	return false
}

func isArrayIndexSegment(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isConcurrentModificationEvent(event *cloudcontrol.ProgressEvent) bool {
	if event == nil {
		return false
	}
	match := func(c string) bool {
		return strings.Contains(strings.ToLower(c), "concurrentmodification")
	}
	return hasErrorCode(util.ToString(event.ErrorCode), match) ||
		hasErrorCode(util.ToString(event.StatusMessage), match)
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func formatErrorSummary(ctx context.Context, err error) string {
	if err == nil {
		return ""
	}
	var opErr *OperationError
	if errors.As(err, &opErr) {
		return opErr.Error()
	}
	var se *summarizedError
	if errors.As(err, &se) {
		return se.summary
	}
	if info, ok := extractSDKError(err); ok {
		if info.isRequestFailure {
			return fmt.Sprintf("status_code=%d request_id=%q error_code=%q status_message=%q",
				info.statusCode, info.requestID, info.code, displayableStatusMessage(info.message))
		}
		msg := displayableStatusMessage(info.message)
		if info.code == request.CanceledErrorCode {
			if ctxErr := contextCause(ctx, err); ctxErr != nil && !strings.Contains(msg, ctxErr.Error()) {
				if msg != "" {
					msg = fmt.Sprintf("%s: %s", msg, ctxErr.Error())
				} else {
					msg = ctxErr.Error()
				}
			}
		} else if info.code == "RequestError" && info.hasOrig {
			if causeSummary := formatSDKOrigCauseSummary(err); causeSummary != "" && !strings.Contains(msg, causeSummary) {
				if msg != "" {
					msg = displayableStatusMessage(fmt.Sprintf("%s: %s", msg, causeSummary))
				} else {
					msg = causeSummary
				}
			}
		}
		return fmt.Sprintf("error_code=%q status_message=%q", info.code, msg)
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return formatURLErrorSummary(urlErr)
	}
	if ctxErr := contextCause(ctx, err); ctxErr != nil {
		if base := displayableStatusMessage(err.Error()); base != "" && base != ctxErr.Error() {
			return fmt.Sprintf("%s (%s)", ctxErr.Error(), base)
		}
		return ctxErr.Error()
	}
	return displayableStatusMessage(err.Error())
}

// formatSDKOrigCauseSummary extracts a sanitized summary of the first concrete
// transport/underlying cause nested inside a non-RequestFailure SDK error (such
// as RequestError wrapping *url.Error for DNS, dial, or TLS failures).
func formatSDKOrigCauseSummary(err error) string {
	var summary string
	walkSDKErrors(err, func(cur error, depth int) bool {
		if depth == 0 {
			return true
		}
		var urlErr *url.Error
		if errors.As(cur, &urlErr) {
			summary = formatURLErrorSummary(urlErr)
			return false
		}
		var ve volcengineerr.Error
		if errors.As(cur, &ve) {
			return true
		}
		summary = displayableStatusMessage(cur.Error())
		return summary == ""
	})
	return summary
}

func formatURLErrorSummary(urlErr *url.Error) string {
	safeURL := stripURLSensitiveParts(urlErr.URL)
	inner := ""
	if urlErr.Err != nil {
		inner = displayableStatusMessage(urlErr.Err.Error())
	}
	if inner != "" {
		return displayableStatusMessage(fmt.Sprintf("%s %q: %s", urlErr.Op, safeURL, inner))
	}
	return displayableStatusMessage(fmt.Sprintf("%s %q", urlErr.Op, safeURL))
}

func stripURLSensitiveParts(raw string) string {
	if parsed, err := url.Parse(raw); err == nil && parsed.Scheme != "" {
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.Fragment = ""
		return parsed.String()
	}
	out := raw
	if qIdx := strings.IndexByte(out, '?'); qIdx >= 0 {
		out = out[:qIdx]
	}
	if schemeIdx := strings.Index(out, "://"); schemeIdx >= 0 {
		rest := out[schemeIdx+3:]
		slashIdx := strings.IndexByte(rest, '/')
		authority := rest
		if slashIdx >= 0 {
			authority = rest[:slashIdx]
		}
		if atIdx := strings.LastIndexByte(authority, '@'); atIdx >= 0 {
			out = out[:schemeIdx+3] + rest[atIdx+1:]
		}
	}
	return out
}

// redactSensitiveErrorText strips trailing raw HTTP response bodies appended
// by SDK credential helpers (both volcengine-go-sdk OIDC "..., body: ..." and
// volc-sdk-golang AssumeRole "api ... http code <N> body ...") and redacts
// embedded URL userinfo/query strings when an SDK flattens a URL error with %v.
func redactSensitiveErrorText(msg string) string {
	cut := -1
	if idx := indexFoldASCII(msg, ", body:"); idx >= 0 {
		cut = idx
	}
	if httpIdx := indexFoldASCII(msg, "http code "); httpIdx >= 0 {
		if bodyOffset := indexFoldASCII(msg[httpIdx:], " body "); bodyOffset >= 0 {
			idx := httpIdx + bodyOffset
			if cut < 0 || idx < cut {
				cut = idx
			}
		}
	}
	if cut >= 0 {
		msg = strings.TrimSpace(msg[:cut])
	}
	return redactEmbeddedURLs(msg)
}

func redactEmbeddedURLs(msg string) string {
	for _, scheme := range []string{"https://", "http://"} {
		for offset := 0; offset < len(msg); {
			rel := indexFoldASCII(msg[offset:], scheme)
			if rel < 0 {
				break
			}
			start := offset + rel
			var end int
			if start > 0 && msg[start-1] == '"' {
				// Go url.Error / url.Parse quote the full URL with double quotes.
				if closeRel := strings.IndexByte(msg[start:], '"'); closeRel >= 0 {
					end = start + closeRel
				} else {
					end = len(msg)
				}
			} else {
				end = start
				for end < len(msg) && msg[end] != ' ' && msg[end] != '\t' && msg[end] != '"' && msg[end] != '\'' && msg[end] != ')' {
					end++
				}
				for end > start && (msg[end-1] == ',' || msg[end-1] == '.' || msg[end-1] == ';') {
					end--
				}
			}
			redacted := stripURLSensitiveParts(msg[start:end])
			msg = msg[:start] + redacted + msg[end:]
			offset = start + len(redacted)
		}
	}
	return msg
}

func wrapLast(ctx context.Context, err, last error, firstFailure *OperationError) error {
	if last == nil && firstFailure == nil {
		return err
	}
	var parts []string
	if last != nil {
		if summary := formatErrorSummary(ctx, last); summary != "" {
			parts = append(parts, "last Cloud Control verdict: "+summary)
		}
	}
	var opErr *OperationError
	lastIsOpErr := last != nil && errors.As(last, &opErr)
	if firstFailure != nil && !lastIsOpErr {
		parts = append(parts, formatPriorFailure(firstFailure))
	}
	if len(parts) == 0 {
		return err
	}
	summary := formatErrorSummary(ctx, err)
	if summary != "" {
		summary = fmt.Sprintf("%s (%s)", summary, strings.Join(parts, "; "))
	} else {
		summary = strings.Join(parts, "; ")
	}
	// Do not expose a historical/replayed OperationError from last via Unwrap(),
	// otherwise callers (e.g., IsTerminalConflictError) mistake a canceled wait
	// for a fresh terminal Cloud Control verdict.
	var causes []error
	if lastIsOpErr {
		causes = collectErrorCauses(ctx, err)
	} else {
		causes = collectErrorCauses(ctx, err, last)
	}
	return &summarizedError{
		summary: summary,
		causes:  causes,
	}
}
