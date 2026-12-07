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

// isTerminalConflictCode reports whether a single extracted Cloud Control /
// service error code identifies a permanent naming or existence conflict.
// Matching only structured error codes (rather than raw substrings across free
// text) avoids both missing bare "Duplicate: ..." codes and false-triggering on
// resource names like "alreadyexists" inside transient conflict messages.
func isTerminalConflictCode(code string) bool {
	lower := strings.ToLower(strings.TrimSpace(code))
	if lower == "" {
		return false
	}
	if isNameConflictCode(lower) {
		return true
	}
	if lower == "alreadyexists" || lower == "alreadyexist" || lower == "duplicate" {
		return true
	}
	for _, seg := range strings.Split(lower, ".") {
		if seg == "" {
			continue
		}
		if seg == "duplicate" ||
			strings.HasSuffix(seg, "alreadyexists") ||
			strings.HasSuffix(seg, "alreadyexist") {
			return true
		}
	}
	return false
}

func isNameConflictCode(code string) bool {
	lower := strings.ToLower(strings.TrimSpace(code))
	return lower == "conflict.name" || strings.HasSuffix(lower, ".conflict.name")
}

// extractErrorCodes pulls structured error code tokens from a Cloud Control
// ErrorCode or StatusMessage without scanning free-text descriptions:
//   - Volcengine wrapper prefix: "... Handler returned status FAILED: CodeA: CodeB: ..."
//   - colon-delimited leading code chain: "CodeA: CodeB: free text..."
//   - two-code pair without trailing description: "CodeA: CodeB"
//   - bare single code token: "Conflict.Name", "Duplicate"
//   - compatibility marker: "(HandlerErrorCode: <Code>)"
func extractErrorCodes(text string) []string {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil
	}
	handlerCode := extractHandlerErrorCode(s)

	target := s
	if !startsWithErrorCodePrefix(s) {
		if stripped, ok := stripCloudControlStatusPrefix(s); ok {
			target = stripped
		}
	}
	target = stripTrailingHandlerErrorCode(target)

	var codes []string
	rem := target
	for {
		idx := strings.IndexByte(rem, ':')
		if idx < 0 {
			break
		}
		candidate := strings.TrimSpace(rem[:idx])
		if !isErrorCodeToken(candidate) {
			break
		}
		codes = append(codes, candidate)
		rem = strings.TrimSpace(rem[idx+1:])
	}
	// Accept a bare code ("Duplicate") or second code in "OuterCode: InnerCode"
	// when no trailing description follows. Do not accept a single trailing
	// word after two or more codes (e.g. "ResourceConflict: Conflict.State: updating").
	trimmedRem := strings.TrimRight(rem, ".")
	if len(codes) <= 1 && isErrorCodeToken(trimmedRem) {
		codes = append(codes, trimmedRem)
	}
	if handlerCode != "" {
		codes = append(codes, handlerCode)
	}
	return codes
}

func startsWithErrorCodePrefix(s string) bool {
	idx := strings.IndexByte(s, ':')
	if idx < 0 {
		return isErrorCodeToken(s)
	}
	return isErrorCodeToken(strings.TrimSpace(s[:idx]))
}

// stripCloudControlStatusPrefix advances past Volcengine Cloud Control's
// documented failure wrapper prefix (e.g. "an error occurred when calling
// CreateResource operation: Volcengine::VKE::NodePool Handler returned status
// FAILED: ResourceConflict: Conflict.Name: ...").
func stripCloudControlStatusPrefix(s string) (string, bool) {
	lower := strings.ToLower(s)
	for _, marker := range []string{
		"handler returned status failed:",
		"status failed:",
	} {
		if idx := strings.Index(lower, marker); idx >= 0 {
			return strings.TrimSpace(s[idx+len(marker):]), true
		}
	}
	return "", false
}

func stripTrailingHandlerErrorCode(text string) string {
	const prefix = "(HandlerErrorCode:"
	idx := strings.Index(text, prefix)
	if idx < 0 {
		return text
	}
	return strings.TrimSpace(text[:idx])
}

func extractHandlerErrorCode(text string) string {
	const prefix = "(HandlerErrorCode:"
	idx := strings.Index(text, prefix)
	if idx < 0 {
		return ""
	}
	rest := text[idx+len(prefix):]
	end := strings.IndexByte(rest, ')')
	if end < 0 {
		return ""
	}
	candidate := strings.TrimSpace(rest[:end])
	if !isErrorCodeToken(candidate) {
		return ""
	}
	return candidate
}

func isErrorCodeToken(s string) bool {
	if s == "" || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLetter {
				return false
			}
			continue
		}
		if !isLetter && !isDigit && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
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
	for _, code := range extractErrorCodes(text) {
		if isTerminalConflictCode(code) {
			return true
		}
	}
	return false
}

// IsTerminalConflictError reports whether the outermost Cloud Control
// OperationError (or raw SDK error) failed due to a permanent naming or
// existence conflict (Conflict.Name, AlreadyExists, Duplicate).
func IsTerminalConflictError(err error) bool {
	if err == nil {
		return false
	}
	var opErr *OperationError
	if errors.As(err, &opErr) {
		return isTerminalConflictText(opErr.ErrorCode) || isTerminalConflictText(opErr.StatusMessage)
	}
	var ve volcengineerr.Error
	if errors.As(err, &ve) {
		return isTerminalConflictText(ve.Code()) || isTerminalConflictText(ve.Message())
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
	for _, code := range extractErrorCodes(text) {
		if isNameConflictCode(code) {
			return true
		}
	}
	return false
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
