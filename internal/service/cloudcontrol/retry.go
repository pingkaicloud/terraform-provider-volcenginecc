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

	"github.com/volcengine/volcengine-go-sdk/volcengine/request"
	"github.com/volcengine/volcengine-go-sdk/volcengine/volcengineerr"

	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/util"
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
// ErrorCode or StatusMessage without scanning free-text descriptions.
//
// Supported Cloud Control formats:
//   - bare code or colon-delimited code chain:
//     "Conflict.Name", "ResourceConflict: Conflict.Name: description..."
//   - documented handler failure wrapper (optionally preceded by outer codes):
//     "an error occurred when calling CreateResource operation: Volcengine::VKE::NodePool Handler returned status FAILED: ResourceConflict: Conflict.Name: ..."
//     "Volcengine::VKE::NodePool Handler returned status FAILED: Conflict.Name: ..."
//     "Handler returned status FAILED: Duplicate: ..."
//   - compatibility marker on the header line or on its own standalone line:
//     "... (HandlerErrorCode: Duplicate)"
//     "description\n(HandlerErrorCode: Duplicate)"
func extractErrorCodes(text string) []string {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil
	}

	normalized := strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")

	header, handlerCode := splitHandlerErrorCode(strings.TrimSpace(lines[0]))
	var codes []string
	if handlerCode != "" {
		codes = append(codes, handlerCode)
	}

	leading, rem := parseLeadingErrorCodes(header)
	codes = append(codes, leading...)

	if inner, ok := unwrapCloudControlStatusPrefix(rem); ok {
		innerCodes, _ := parseLeadingErrorCodes(inner)
		codes = append(codes, innerCodes...)
	}

	for _, line := range lines[1:] {
		if code := parseStandaloneHandlerErrorCode(line); code != "" {
			codes = append(codes, code)
		}
	}
	return codes
}

func parseLeadingErrorCodes(s string) ([]string, string) {
	rem := strings.TrimSpace(s)
	var codes []string
	for {
		idx := strings.IndexByte(rem, ':')
		if idx < 0 {
			break
		}
		// Double colons belong to Cloud Control resource type names such as
		// "Volcengine::VKE::NodePool", never error-code separators.
		if idx+1 < len(rem) && rem[idx+1] == ':' {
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
		rem = ""
	}
	return codes, rem
}

// unwrapCloudControlStatusPrefix advances past Volcengine Cloud Control's
// documented failure wrapper prefix when it appears at the start of s
// (e.g. "an error occurred when calling CreateResource operation:
// Volcengine::VKE::NodePool Handler returned status FAILED: ..." or
// "Volcengine::VKE::NodePool Handler returned status FAILED: ...").
func unwrapCloudControlStatusPrefix(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for _, marker := range []string{
		"handler returned status failed:",
		"status failed:",
	} {
		idx := indexFoldASCII(s, marker)
		if idx < 0 {
			continue
		}
		if isCloudControlStatusWrapperPrefix(strings.TrimSpace(s[:idx])) {
			return strings.TrimSpace(s[idx+len(marker):]), true
		}
	}
	return "", false
}

func isCloudControlStatusWrapperPrefix(prefix string) bool {
	if prefix == "" {
		return true
	}
	if hasPrefixFoldASCII(prefix, "an error occurred when calling ") {
		return true
	}
	return !strings.ContainsAny(prefix, " \t") && strings.Contains(prefix, "::")
}

func splitHandlerErrorCode(text string) (string, string) {
	const prefix = "(handlererrorcode:"
	idx := indexFoldASCII(text, prefix)
	if idx < 0 {
		return text, ""
	}
	before := strings.TrimSpace(text[:idx])
	rest := text[idx+len(prefix):]
	end := strings.IndexByte(rest, ')')
	if end < 0 {
		return before, ""
	}
	candidate := strings.TrimSpace(rest[:end])
	if !isErrorCodeToken(candidate) {
		return before, ""
	}
	return before, candidate
}

func parseStandaloneHandlerErrorCode(line string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(line), ".")
	const prefix = "(handlererrorcode:"
	if !hasPrefixFoldASCII(trimmed, prefix) || !strings.HasSuffix(trimmed, ")") {
		return ""
	}
	candidate := strings.TrimSpace(trimmed[len(prefix) : len(trimmed)-1])
	if !isErrorCodeToken(candidate) {
		return ""
	}
	return candidate
}

// indexFoldASCII returns the byte offset of the first ASCII case-insensitive
// match of asciiNeedle inside s, or -1 if absent. Matching directly on s's
// bytes avoids UTF-8 offset shifts when non-ASCII runes change byte length
// under strings.ToLower (e.g. 'ẞ' -> 'ß', 'İ' -> "i\u0307").
func indexFoldASCII(s, asciiNeedle string) int {
	n := len(asciiNeedle)
	if n == 0 {
		return 0
	}
	if n > len(s) {
		return -1
	}
	for i := 0; i <= len(s)-n; i++ {
		if equalFoldASCII(s[i:i+n], asciiNeedle) {
			return i
		}
	}
	return -1
}

func hasPrefixFoldASCII(s, asciiPrefix string) bool {
	return len(s) >= len(asciiPrefix) && equalFoldASCII(s[:len(asciiPrefix)], asciiPrefix)
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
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
	"concurrentmodification",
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

	code, message := util.ToString(event.ErrorCode), util.ToString(event.StatusMessage)
	if isRetryableCode(code) || isRetryableCode(message) {
		return FailureRetryable
	}
	// Bare HandlerInternalFailure (without a more specific non-retryable error
	// code such as permission, validation, or quota) is a transient handler error.
	var handlerFailure bool
	for _, c := range append(extractErrorCodes(code), extractErrorCodes(message)...) {
		if strings.EqualFold(c, "HandlerInternalFailure") {
			handlerFailure = true
		} else {
			return FailureTerminal
		}
	}
	if handlerFailure {
		return FailureRetryable
	}
	return FailureTerminal
}

func hasErrorCode(text string, match func(string) bool) bool {
	for _, code := range extractErrorCodes(text) {
		if match(code) {
			return true
		}
	}
	return false
}

func matchErrorCodes(err error, match func(string) bool) bool {
	if err == nil {
		return false
	}
	var opErr *OperationError
	if errors.As(err, &opErr) {
		return hasErrorCode(opErr.ErrorCode, match) || hasErrorCode(opErr.StatusMessage, match)
	}
	var ve volcengineerr.Error
	if errors.As(err, &ve) {
		return hasErrorCode(ve.Code(), match) || hasErrorCode(ve.Message(), match)
	}
	return false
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
	return hasErrorCode(text, isTerminalConflictCode)
}

// IsTerminalConflictError reports whether the outermost Cloud Control
// OperationError (or raw SDK error) failed due to a permanent naming or
// existence conflict (Conflict.Name, AlreadyExists, Duplicate).
func IsTerminalConflictError(err error) bool {
	return matchErrorCodes(err, isTerminalConflictCode)
}

// IsNameConflictError reports whether the outermost Cloud Control
// OperationError (or raw SDK error) failed due to a permanent naming collision
// (Conflict.Name).
func IsNameConflictError(err error) bool {
	return matchErrorCodes(err, isNameConflictCode)
}

func isRetryableCode(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if isTerminalConflictText(text) {
		return false
	}
	lower := strings.ToLower(text)
	for _, marker := range retryableMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isReplay reports whether an event predates the attempt that received
// it, i.e. Cloud Control replayed an earlier task for a reused client token.
// A zero EventTime cannot be judged and is treated as fresh.
func isReplay(eventTime, attemptStart time.Time, skew time.Duration) bool {
	if eventTime.IsZero() {
		return false
	}
	return eventTime.Before(attemptStart.Add(-skew))
}

// walkSDKErrors visits err and all nested SDK errors safely with depth tracking.
// Pinned volcengine-go-sdk BatchedErrors.OrigErr() allocates a new wrapper
// repeatedly when multiple sub-errors exist and the first is a plain Go error;
// always read OrigErrs() on BatchedErrors and never compare arbitrary error
// interfaces with == (some SDK errors such as request.ErrInvalidParams are
// uncomparable value structs containing slices).
func walkSDKErrors(err error, visit func(cur error, depth int) bool) {
	const maxDepth = 16
	var walk func(cur error, depth int) bool
	walk = func(cur error, depth int) bool {
		if cur == nil || depth > maxDepth {
			return true
		}
		if !visit(cur, depth) {
			return false
		}
		var be volcengineerr.BatchedErrors
		if errors.As(cur, &be) {
			for _, sub := range be.OrigErrs() {
				if sub != nil {
					if !walk(sub, depth+1) {
						return false
					}
				}
			}
			return true
		}
		var ve volcengineerr.Error
		if errors.As(cur, &ve) {
			if orig := ve.OrigErr(); orig != nil {
				return walk(orig, depth+1)
			}
		}
		return true
	}
	walk(err, 0)
}

// contextCause extracts context.Canceled or context.DeadlineExceeded when the
// operation context itself was canceled/expired or the SDK explicitly reported
// RequestCanceled. It avoids misclassifying transient dial/transport timeouts
// whose Unwrap matches context.DeadlineExceeded while ctx is still active.
func contextCause(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		var netErr net.Error
		if ctx != nil && errors.As(err, &netErr) {
			return nil
		}
		return context.DeadlineExceeded
	}
	var found error
	var inCanceled bool
	walkSDKErrors(err, func(cur error, _ int) bool {
		if inCanceled {
			if errors.Is(cur, context.Canceled) {
				found = context.Canceled
				return false
			}
			if errors.Is(cur, context.DeadlineExceeded) {
				found = context.DeadlineExceeded
				return false
			}
		}
		var ve volcengineerr.Error
		if errors.As(cur, &ve) && ve.Code() == request.CanceledErrorCode {
			inCanceled = true
		}
		return true
	})
	return found
}

// isRetryableTransportError classifies SDK-level errors (before Cloud Control
// produced a ProgressEvent). Only conditions where the request may be retried
// with the same token qualify.
func isRetryableTransportError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if contextCause(ctx, err) != nil {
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
