// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd.
// SPDX-License-Identifier: MPL-2.0

package cloudcontrol

import (
	"context"
	"errors"
	"math/rand"
	"net"
	"strings"
	"time"

	"github.com/volcengine/volcengine-go-sdk/volcengine/volcengineerr"

	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
)

// FailureClass describes how the executor should treat a FAILED verdict.
type FailureClass string

const (
	// FailureNotFound means the target resource does not exist.
	FailureNotFound FailureClass = "not_found"
	// FailureRetryable means the handler reported a transient condition such
	// as a lock or conflict; a fresh attempt is expected to make progress.
	FailureRetryable FailureClass = "retryable"
	// FailureReplayed means Cloud Control returned an older task for a reused
	// client token. The verdict is stale and must be re-established with a new
	// token regardless of its error code.
	FailureReplayed FailureClass = "replayed"
	// FailureTerminal means the verdict is fresh and not expected to change
	// without an input change (permissions, validation, quota).
	FailureTerminal FailureClass = "terminal"
)

// terminalConflictMarkers identify permanent existence or naming conflicts
// that Cloud Control frequently surfaces under a generic ErrorCode such as
// "ResourceConflict". Retrying them with fresh client tokens cannot make
// progress until the conflicting resource is removed or renamed.
var terminalConflictMarkers = []string{
	"conflict.name",
	"alreadyexists",
	"alreadyexist",
	"duplicate.",
	".duplicate",
}

// retryableMarkers are matched case-insensitively against the ErrorCode and
// the handler code embedded in StatusMessage. Cloud Control frequently returns
// a generic ErrorCode ("InvalidRequest") and puts the service code only in
// StatusMessage, e.g. "InvalidRequest: InvalidEndpointService.InvalidLock: ...".
var retryableMarkers = []string{
	"invalidlock",
	"resourceconflict",
	".conflict",
	"conflict.",
	"inprogress",
	"in_progress",
	"operationdenied.locked",
	"dependencyviolation",
	"throttling",
	"flowlimitexceeded",
	"toomanyrequests",
	"requestlimitexceeded",
	"internalerror",
	"internalservererror",
	"serviceunavailable",
	"requesttimeout",
	"tryagain",
	"tryagainlater",
	"resourcebusy",
	"resourceinuse",
	"eventualconsistency",
}

// classifyFailure decides how a FAILED ProgressEvent should be treated.
func classifyFailure(event *cloudcontrol.ProgressEvent) FailureClass {
	if event == nil {
		return FailureTerminal
	}
	if isCloudControlNotFoundProgressEvent(event) {
		return FailureNotFound
	}
	if isTerminalConflictEvent(event) {
		return FailureTerminal
	}
	if event.ErrorCode != nil && isRetryableCode(*event.ErrorCode) {
		return FailureRetryable
	}
	if event.StatusMessage != nil && isRetryableCode(*event.StatusMessage) {
		return FailureRetryable
	}
	return FailureTerminal
}

func isTerminalConflictEvent(event *cloudcontrol.ProgressEvent) bool {
	if event == nil {
		return false
	}
	if event.ErrorCode != nil && isTerminalConflictText(*event.ErrorCode) {
		return true
	}
	if event.StatusMessage != nil && isTerminalConflictText(*event.StatusMessage) {
		return true
	}
	return false
}

func isTerminalConflictText(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	if lower == "duplicate" {
		return true
	}
	for _, marker := range terminalConflictMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// IsNameConflictError reports whether the outermost Cloud Control
// OperationError (or raw SDK error) failed due to a permanent naming collision
// (Conflict.Name).
func IsNameConflictError(err error) bool {
	if err == nil {
		return false
	}
	var opErr *OperationError
	if errors.As(err, &opErr) {
		return isNameConflictText(opErr.ErrorCode) || isNameConflictText(opErr.StatusMessage)
	}
	var ve volcengineerr.Error
	if errors.As(err, &ve) {
		return isNameConflictText(ve.Code()) || isNameConflictText(ve.Message())
	}
	return false
}

func isNameConflictText(text string) bool {
	return strings.Contains(strings.ToLower(text), "conflict.name")
}

func isRetryableCode(text string) bool {
	lower := strings.ToLower(text)
	if lower == "" {
		return false
	}
	if isTerminalConflictText(lower) {
		return false
	}
	for _, marker := range retryableMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isReplay reports whether a FAILED event predates the attempt that received
// it, i.e. Cloud Control replayed an earlier task for a reused client token.
// A zero EventTime cannot be judged and is treated as fresh.
func isReplay(eventTime, attemptStart time.Time, skew time.Duration) bool {
	if eventTime.IsZero() {
		return false
	}
	return eventTime.Before(attemptStart.Add(-skew))
}

// isRetryableTransportError classifies SDK-level errors (before Cloud Control
// produced a ProgressEvent). Only conditions where the request may be retried
// with the same token qualify.
func isRetryableTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var rf volcengineerr.RequestFailure
	if errors.As(err, &rf) {
		if rf.StatusCode() >= 500 {
			return true
		}
		if rf.StatusCode() == 429 {
			return true
		}
		if isTerminalConflictText(rf.Code()) || isTerminalConflictText(rf.Message()) {
			return false
		}
		return isRetryableCode(rf.Code())
	}
	var ve volcengineerr.Error
	if errors.As(err, &ve) {
		if isTerminalConflictText(ve.Code()) || isTerminalConflictText(ve.Message()) {
			return false
		}
		if isRetryableCode(ve.Code()) {
			return true
		}
		// SDK wraps dial/read failures as RequestError with the original error.
		if ve.Code() == "RequestError" || ve.Code() == "SerializationError" {
			return isNetworkError(ve.OrigErr()) || isNetworkError(err)
		}
		return false
	}
	return isNetworkError(err)
}

func isNetworkError(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "eof") ||
		strings.Contains(msg, "timeout")
}

// nextBackoff doubles the delay up to max and adds up to 20% jitter.
func nextBackoff(current, max time.Duration) time.Duration {
	next := current * 2
	if next > max {
		next = max
	}
	if next <= 0 {
		return max
	}
	jitter := time.Duration(rand.Int63n(int64(next) / 5)) //nolint:gosec // jitter only
	return next + jitter
}
