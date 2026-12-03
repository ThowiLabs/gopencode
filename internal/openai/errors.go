// Provider error classification, mirroring opencode's
// packages/ai/src/provider-error.ts (classifyProviderFailure) and
// packages/core/src/session/to-session-error.ts.
//
// A failure from the provider (or from the network on the way to
// it) is classified into one class, which decides two things: the
// message the user sees, and whether the request may succeed if
// sent again. The rules follow opencode's:
//
//   - Deterministic rejections carry affirmative evidence — a 4xx
//     status, a quota/auth/policy code — and never retry.
//   - Rate limits (429), provider-side failures (5xx) and transport
//     failures retry; unrecognized failures retry too, because
//     transient failures arrive in shapes no classifier
//     anticipates, while deterministic rejections almost always
//     carry a status or a known code.
package openai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ErrorClass is one kind of provider failure. The values match the
// session error types of opencode's to-session-error.ts
// (provider.auth, provider.rate-limit, …) in short form.
type ErrorClass string

const (
	// ClassAuth: the provider rejected the credentials (401/403,
	// bad API key). Never retried: sending the same key again
	// cannot succeed.
	ClassAuth ErrorClass = "auth"
	// ClassRateLimit: the provider throttled the request (429).
	// Retried, honouring Retry-After when the provider sent one.
	ClassRateLimit ErrorClass = "rate_limit"
	// ClassQuota: the account's usage cap was hit (402, quota
	// codes, or a 429 whose body names a quota). Never retried:
	// waiting does not raise the cap.
	ClassQuota ErrorClass = "quota"
	// ClassOverloaded: the provider failed on its side (5xx, 408,
	// 409, overloaded/server_error codes). Retried.
	ClassOverloaded ErrorClass = "overloaded"
	// ClassOverflow: the request exceeds the model's context
	// window (context_length_exceeded, "prompt is too long",
	// 413). Never retried: the same request is still too long.
	ClassOverflow ErrorClass = "overflow"
	// ClassContentFilter: the provider refused the request on
	// policy grounds (content_filter, safety codes). Never
	// retried.
	ClassContentFilter ErrorClass = "content_filter"
	// ClassNetwork: the provider could not be reached, or the
	// stream broke mid-reply. Retried.
	ClassNetwork ErrorClass = "network"
	// ClassInvalidRequest: the request itself was rejected (other
	// 4xx, model_not_found, bad schema). Never retried.
	ClassInvalidRequest ErrorClass = "invalid_request"
	// ClassUnknown: a failure no classifier recognised. Retried,
	// like opencode's UnknownProvider: transient failures are
	// exactly the ones that arrive in unpredictable shapes.
	ClassUnknown ErrorClass = "unknown"
)

// ProviderError is a classified provider (or network) failure. It
// is the error ChatCompletionStream returns when a turn fails:
// the agent loop shows UserMessage to the user, and Retryable
// decides whether the client already retried it (a returned error
// already exhausted the retry policy, so the loop must not retry
// it again itself).
type ProviderError struct {
	Class ErrorClass
	// Status is the HTTP status of the failed response, 0 when
	// the failure never got a response (network, cut stream).
	Status int
	// RetryAfter is the delay the provider asked for before
	// retrying (Retry-After / Retry-After-Ms headers), 0 when
	// the provider asked for none.
	RetryAfter time.Duration
	// Message is the technical message: status plus the
	// provider's own explanation when it gave one.
	Message string
	// Body is the raw response body the message was taken from
	// (truncated), kept for diagnosis; it is not shown to the
	// user.
	Body string
	// Cause is the underlying error for network failures.
	Cause error
}

func (e *ProviderError) Error() string { return e.Message }

// Unwrap exposes the underlying network error, if any.
func (e *ProviderError) Unwrap() error { return e.Cause }

// Retryable reports whether sending the request again may
// succeed. It mirrors opencode's AIError.isRetryable: rate
// limits, provider-side failures, transport failures and
// unrecognized failures retry; auth, quota, policy, invalid
// requests and overflows do not.
func (e *ProviderError) Retryable() bool {
	switch e.Class {
	case ClassRateLimit, ClassOverloaded, ClassNetwork, ClassUnknown:
		return true
	default:
		return false
	}
}

// UserMessage is the message the TUI shows for this failure: the
// provider's own explanation plus what the user can do about it,
// following to-session-error.ts (which names the problem — the
// network, the key, the limit — instead of repeating the status).
func (e *ProviderError) UserMessage() string {
	detail := providerDetail(e)
	switch e.Class {
	case ClassAuth:
		if detail != "" {
			return detail + " Check the provider API key."
		}
		return "The provider rejected the API key. Check the provider credentials."
	case ClassRateLimit:
		if e.RetryAfter > 0 {
			return fmt.Sprintf("The provider is rate-limiting requests. Retrying in %s.", e.RetryAfter.Round(time.Second))
		}
		return "The provider is rate-limiting requests. Try again in a moment."
	case ClassQuota:
		return "Usage limit reached. Connect a provider with remaining quota or switch models."
	case ClassOverloaded:
		return "The provider is overloaded or unavailable right now. Try again in a moment."
	case ClassOverflow:
		return "The request is too long for this model's context window. Shorten the conversation or switch models."
	case ClassContentFilter:
		if detail != "" {
			return "The provider refused the request: " + detail
		}
		return "The provider refused the request (content filter)."
	case ClassNetwork:
		if detail != "" {
			return detail
		}
		return "Can't reach the provider. Check the network connection."
	case ClassInvalidRequest:
		if detail != "" {
			return detail
		}
		return "The provider rejected the request."
	default:
		if detail != "" {
			return detail
		}
		return "The provider request failed."
	}
}

// providerDetail is the provider's own explanation inside Message
// (the part after "provider returned NNN: "), or "" when Message
// carries none.
func providerDetail(e *ProviderError) string {
	if e.Status == 0 {
		return e.Message
	}
	prefix := fmt.Sprintf("provider returned %d: ", e.Status)
	if strings.HasPrefix(e.Message, prefix) {
		return strings.TrimPrefix(e.Message, prefix)
	}
	return ""
}

// providerMessage builds the technical message for an HTTP
// failure: "provider returned <status>" plus the provider's own
// message when the body carried one (opencode's executor keeps
// the raw body so the provider's explanation is never dropped).
func providerMessage(status int, detail string) string {
	if detail != "" {
		return fmt.Sprintf("provider returned %d: %s", status, detail)
	}
	return fmt.Sprintf("provider returned %d", status)
}

// maxErrorBodyChars bounds how much of an error body is kept, like
// opencode's MAX_BODY_CHARS (2000).
const maxErrorBodyChars = 2000

// errorDetail extracts the human-readable message from an error
// body, trying the layouts providers use in priority order
// (opencode's providerErrorMessage): {"error":{"message":…}},
// {"error":"…"}, {"message":…}, {"Message":…} (AWS),
// {"detail":…} (RFC 9457), {"errors":[{"message":…}]}.
// A body that is not JSON is used as-is unless it is HTML (a
// gateway error page is markup, not an explanation).
func errorDetail(body string) string {
	text := strings.TrimSpace(body)
	if text == "" {
		return ""
	}
	var doc any
	if err := json.Unmarshal([]byte(text), &doc); err == nil {
		if msg := errorMessageFromJSON(doc); msg != "" {
			return msg
		}
	}
	if strings.HasPrefix(strings.ToLower(text), "<!doctype") || strings.HasPrefix(strings.ToLower(text), "<html") {
		return ""
	}
	if len(text) > maxErrorBodyChars {
		return text[:maxErrorBodyChars] + "…"
	}
	return text
}

func errorMessageFromJSON(doc any) string {
	obj, ok := doc.(map[string]any)
	if !ok {
		return ""
	}
	if errObj, ok := obj["error"].(map[string]any); ok {
		if msg, ok := errObj["message"].(string); ok && strings.TrimSpace(msg) != "" {
			return msg
		}
	}
	if msg, ok := obj["error"].(string); ok && strings.TrimSpace(msg) != "" {
		return msg
	}
	for _, key := range []string{"message", "Message", "detail"} {
		if msg, ok := obj[key].(string); ok && strings.TrimSpace(msg) != "" {
			return msg
		}
	}
	if errs, ok := obj["errors"].([]any); ok && len(errs) > 0 {
		if first, ok := errs[0].(map[string]any); ok {
			if msg, ok := first["message"].(string); ok && strings.TrimSpace(msg) != "" {
				return msg
			}
		}
	}
	return ""
}

// errorCodes collects the provider's error codes from a body and a
// message: the "code" / "type" fields of the error object (and of
// the top level), lowercased, like opencode's providerCodes scan
// of the data, the raw body and the message.
func errorCodes(body, message string) []string {
	var codes []string
	add := func(v any) {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			codes = append(codes, strings.ToLower(strings.TrimSpace(s)))
		}
	}
	var doc any
	if err := json.Unmarshal([]byte(body), &doc); err == nil {
		if obj, ok := doc.(map[string]any); ok {
			add(obj["code"])
			add(obj["type"])
			if errObj, ok := obj["error"].(map[string]any); ok {
				add(errObj["code"])
				add(errObj["type"])
			}
		}
	}
	// A gateway that rewrites the code keeps the original as a
	// "[code]" label at the start of the message.
	if m := gatewayCodeLabel.FindStringSubmatch(message); m != nil {
		codes = append(codes, strings.ToLower(m[1]))
	}
	return codes
}

var gatewayCodeLabel = regexp.MustCompile(`^[^:\n]+: \[([A-Za-z0-9_.-]+)\]`)

func hasCode(codes []string, want ...string) bool {
	for _, c := range codes {
		for _, w := range want {
			if c == w {
				return true
			}
		}
	}
	return false
}

func hasCodeContaining(codes []string, substr ...string) bool {
	for _, c := range codes {
		for _, s := range substr {
			if strings.Contains(c, s) {
				return true
			}
		}
	}
	return false
}

// --- Classification patterns (opencode's provider-error.ts) ---

var (
	// Overflow: the request exceeds the model's context window.
	overflowCodes = []string{"context_length_exceeded", "model_context_window_exceeded", "request_too_large"}
	overflowText  = []*regexp.Regexp{
		regexp.MustCompile(`(?i)prompt is too long`),
		regexp.MustCompile(`(?i)input is too long for (?:the )?(?:requested|selected) model`),
		regexp.MustCompile(`(?i)input tokens exceeds? the model'?s? context limit`),
		regexp.MustCompile(`(?i)exceeded this model context window limit`),
		regexp.MustCompile(`(?i)exceeds the context window`),
		regexp.MustCompile(`(?i)exceeds (?:the )?(?:model'?s )?maximum context length`),
		regexp.MustCompile(`(?i)input token count.*exceeds the maximum`),
		regexp.MustCompile(`(?i)tokens in request more than max tokens allowed`),
		regexp.MustCompile(`(?i)reduce the length of the messages`),
		regexp.MustCompile(`(?i)maximum context length is \d+ tokens?`),
		regexp.MustCompile(`(?i)exceeds (?:the )?maximum allowed input length of [\d,]+ tokens?`),
		regexp.MustCompile(`(?i)input(?: \(\d+ tokens\))? is longer than the model'?s context length`),
		regexp.MustCompile(`(?i)exceeds the limit of \d+`),
		regexp.MustCompile(`(?i)exceeds the available context size`),
		regexp.MustCompile(`(?i)greater than the context length`),
		regexp.MustCompile(`(?i)context window exceeds limit`),
		regexp.MustCompile(`(?i)context window exceeded`),
		regexp.MustCompile(`(?i)exceeded model token limit`),
		regexp.MustCompile(`(?i)context[_ ]length[_ ]exceeded`),
		regexp.MustCompile(`(?i)context length is only \d+ tokens?`),
		regexp.MustCompile(`(?i)input length.*exceeds.*context length`),
		regexp.MustCompile(`(?i)prompt (?:too long|exceeds max length)`),
		regexp.MustCompile(`(?i)too large for model with \d+ maximum context length`),
		regexp.MustCompile(`(?i)model_context_window_exceeded`),
		regexp.MustCompile(`(?i)too many tokens`),
		regexp.MustCompile(`(?i)token limit exceeded`),
	}
	// Phrases that look like overflow but are throttles or
	// output-limit rejections instead.
	overflowExclusions = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^(throttling error|service unavailable):`),
		regexp.MustCompile(`(?i)rate limit`),
		regexp.MustCompile(`(?i)too many requests`),
		regexp.MustCompile(`(?i)max[_ ]tokens must be less than`),
		regexp.MustCompile(`(?i)too many tokens(?: per day)?, please wait`),
	}
	payloadTooLargeText = []*regexp.Regexp{
		regexp.MustCompile(`(?i)request entity too large`),
		regexp.MustCompile(`(?i)payload too large`),
		regexp.MustCompile(`(?i)request too large`),
	}
	contentPolicyCodes = []string{
		"content_filter", "content_moderation", "responsibleaipolicyviolation",
		"content_policy_violation", "image_content_policy_violation", "cyber_policy",
		"refusal", "datainspectionfailed", "moderation_blocked", "safety",
		"prohibited_content", "blocklist", "image_safety", "content_blocked",
		"sensitive_words_detected",
	}
	contentPolicyText = regexp.MustCompile(`(?i)violating our usage policy|blocked by content filtering policy|content[-_\s]?policy|rejected (?:as a result of our|by the) safety system|detected potentially unsafe or sensitive content|rejected in accordance with our terms of use`)
	quotaCodes        = []string{
		"insufficient_quota", "usage_not_included", "billing_error",
		"gousagelimiterror", "budgetlimiterror", "freeusagelimiterror", "creditlimitexceeded",
	}
	// Quota phrasing on a 429 body. "token_quota_exceeded" is a
	// per-minute token throttle (a rate limit), not a cap, so it
	// is excluded by checking it first.
	quotaText = []*regexp.Regexp{
		regexp.MustCompile(`(?i)insufficient[-_\s]?(?:quota|balance)`),
		regexp.MustCompile(`(?i)quota[-_\s]?exceeded`),
		regexp.MustCompile(`(?i)budget exceeded`),
		regexp.MustCompile(`(?i)usage limit`),
		regexp.MustCompile(`(?i)limit exhausted`),
		regexp.MustCompile(`(?i)package has expired`),
		regexp.MustCompile(`(?i)plan does not yet include`),
	}
	authCodes = []string{"authentication_error", "permission_error", "permission_denied", "api_key_invalid"}
	authText  = regexp.MustCompile(`(?i)incorrect api key provided`)
	rateLimitText = regexp.MustCompile(`(?i)rate increased too quickly|rate[-_\s]?limit|too[_\s]?many[_\s]?requests`)
	serverCodes   = []string{
		"api_error", "internal_error", "internalserverexception",
		"modelstreamerrorexception", "overloaded_error", "server_error",
		"server_is_overloaded", "slow_down", "serviceunavailableexception",
	}
	serverText = regexp.MustCompile(`(?i)\b(?:try again|(?:please |you can )?retry (?:the |this |your )?request|try (?:the |this |your )?request again|(?:currently |temporarily )?at capacity|overloaded|temporarily unavailable|service[-_\s]?unavailable|(?:server|internal)[-_\s]?error|server (?:is )?busy|provider returned (?:an )?error|resource[-_\s]?exhausted|upstream (?:connect|connection|request))\b`)
	invalidRequestCodes = []string{
		"model_not_found", "invalid_prompt", "invalid_request",
		"invalid_request_error", "validationexception",
	}
)

func matchAny(res []*regexp.Regexp, text string) bool {
	for _, re := range res {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

func isOverflowMessage(text string) bool {
	return !matchAny(overflowExclusions, text) && matchAny(overflowText, text)
}

func isPayloadTooLarge(text string) bool { return matchAny(payloadTooLargeText, text) }

// classifyHTTPError classifies a failed HTTP response, mirroring
// opencode's classifyProviderFailure: status first, then the
// provider's codes and message, then the raw body. header carries
// the response headers (for Retry-After).
func classifyHTTPError(status int, body string, header http.Header) *ProviderError {
	detail := errorDetail(body)
	message := providerMessage(status, detail)
	codes := errorCodes(body, message)
	text := strings.TrimSpace(message + "\n" + body)
	clientScoped := status == 0 || (status >= 400 && status < 500)
	retryAfter := ParseRetryAfter(header)

	err := &ProviderError{Status: status, Message: message, Body: body, RetryAfter: retryAfter}
	switch {
	case clientScoped && (hasCode(codes, overflowCodes...) ||
		(status != 429 && !hasCode(codes, "throttlingexception") && isOverflowMessage(text))):
		err.Class = ClassOverflow
	case status == 413 || isPayloadTooLarge(text):
		err.Class = ClassOverflow
	case hasCode(codes, contentPolicyCodes...) || (clientScoped && contentPolicyText.MatchString(message)):
		err.Class = ClassContentFilter
	case status == 402 || hasCode(codes, quotaCodes...) ||
		(status == 429 && !strings.Contains(strings.ToLower(text), "token_quota_exceeded") && matchAny(quotaText, text)):
		err.Class = ClassQuota
		err.RetryAfter = retryAfter
	case status == 401 || status == 403 || hasCode(codes, authCodes...) ||
		(status == 400 && authText.MatchString(text)):
		err.Class = ClassAuth
	case status == 429 || hasCode(codes, "rate_limit", "too_many_requests", "throttlingexception") ||
		hasCodeContaining(codes, "rate_limit") || rateLimitText.MatchString(text):
		err.Class = ClassRateLimit
		err.RetryAfter = retryAfter
	case status == 408 || status == 409 || status >= 500 ||
		((status == 0 || status < 400) &&
			((!hasCode(codes, invalidRequestCodes...) && serverText.MatchString(text)) ||
				hasCode(codes, serverCodes...) || hasCodeContaining(codes, "exhausted", "unavailable"))):
		err.Class = ClassOverloaded
		err.RetryAfter = retryAfter
	case hasCode(codes, invalidRequestCodes...):
		err.Class = ClassInvalidRequest
	case status >= 400 && status < 500:
		err.Class = ClassInvalidRequest
	default:
		err.Class = ClassUnknown
	}
	return err
}

// classifyHTTPErrorBody is classifyHTTPError for a body already
// read as bytes (the stream reader's error path).
func classifyHTTPErrorBody(status int, body []byte, header http.Header) *ProviderError {
	return classifyHTTPError(status, string(body), header)
}

// networkError classifies a failure to reach the provider at all
// (DNS, refused connection, TLS, a read that broke mid-stream):
// opencode's Transport error, retried, naming the host so a DNS
// outage does not read like a broken model.
func networkError(err error, baseURL string) *ProviderError {
	target := baseURL
	if u, uerr := url.Parse(baseURL); uerr == nil && u.Hostname() != "" {
		target = u.Hostname()
	}
	return &ProviderError{
		Class:   ClassNetwork,
		Message: fmt.Sprintf("could not reach %s: %v", target, err),
		Cause:   err,
	}
}

// cutStreamError classifies a stream that ended without [DONE]
// and without a finish reason: the provider closed the reply
// mid-sentence, so the request is retried from scratch.
func cutStreamError() *ProviderError {
	return &ProviderError{
		Class:   ClassNetwork,
		Message: "the provider closed the stream before the reply finished (no [DONE])",
	}
}

// unreadableEventError classifies a stream event the client could
// not parse: the provider sent something outside the SSE shape.
func unreadableEventError(err error) *ProviderError {
	return &ProviderError{
		Class:   ClassUnknown,
		Message: fmt.Sprintf("provider sent an unreadable stream event: %v", err),
		Cause:   err,
	}
}

// ParseRetryAfter reads the delay a provider asked for before
// retrying, from the `retry-after-ms` header (milliseconds) or
// the `retry-after` header (seconds, or an HTTP date), like
// opencode's executor. The result is capped at MaxRetryAfter;
// 0 means the provider asked for no delay.
func ParseRetryAfter(header http.Header) time.Duration {
	if header == nil {
		return 0
	}
	if v := strings.TrimSpace(header.Get("Retry-After-Ms")); v != "" {
		if ms, err := parseRetryAfterMillis(v); err == nil {
			return clampRetryAfter(ms)
		}
	}
	if v := strings.TrimSpace(header.Get("Retry-After")); v != "" {
		if secs, err := parseRetryAfterSeconds(v); err == nil {
			return clampRetryAfter(secs * 1000)
		}
		if t, err := http.ParseTime(v); err == nil {
			return clampRetryAfter(t.Sub(time.Now()).Milliseconds())
		}
	}
	return 0
}

func parseRetryAfterMillis(v string) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(v), 10, 64)
}

func parseRetryAfterSeconds(v string) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(v), 10, 64)
}

// clampRetryAfter bounds a provider-requested delay at zero below
// and MaxRetryAfter above, so a hostile or buggy retry-after
// cannot stall a call for hours (opencode's RETRY_AFTER_MAX).
func clampRetryAfter(ms int64) time.Duration {
	if ms < 0 {
		return 0
	}
	if ms > int64(MaxRetryAfter/time.Millisecond) {
		return MaxRetryAfter
	}
	return time.Duration(ms) * time.Millisecond
}
