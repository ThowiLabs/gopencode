package commandcode

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// Error classification for /alpha/generate, mirroring
// internal/openai/errors.go (classifyHTTPError) so the agent
// loop treats a CommandCode failure exactly like an OpenAI one:
// the same *openai.ProviderError type, so isOverflowError,
// Retryable and UserMessage all work unchanged — and a returned
// error already exhausted the retry policy, so the loop must not
// retry it again itself.
//
// One CommandCode-specific rule: a 403 whose code is
// MODEL_NOT_IN_PLAN or upgrade_required (the Go plan has no API
// access for that model) is a quota/plan failure, not an auth
// failure — the message must say "switch models", not wrongly
// blame the key. Auth, quota and plan failures are never
// retried; rate limits (429), provider failures (5xx) and
// transport failures are, honouring Retry-After.

// classifyAlphaError classifies a failed HTTP response from the
// gateway: status first, then the provider's codes and message,
// then the raw body.
func classifyAlphaError(status int, body string, header http.Header) *openai.ProviderError {
	detail := alphaErrorDetail(body)
	message := alphaProviderMessage(status, detail)
	codes := alphaErrorCodes(body, message)
	text := strings.TrimSpace(message + "\n" + body)
	clientScoped := status == 0 || (status >= 400 && status < 500)
	retryAfter := openai.ParseRetryAfter(header)

	err := &openai.ProviderError{Status: status, Message: message, Body: body, RetryAfter: retryAfter}
	switch {
	case clientScoped && (hasAlphaCode(codes, alphaOverflowCodes...) ||
		(status != 429 && isAlphaOverflowMessage(text))):
		err.Class = openai.ClassOverflow
	case status == 413 || matchAnyAlpha(alphaPayloadTooLargeText, text):
		err.Class = openai.ClassOverflow
	case hasAlphaCode(codes, alphaContentPolicyCodes...) ||
		(clientScoped && alphaContentPolicyText.MatchString(message)):
		err.Class = openai.ClassContentFilter
	case status == 402 || hasAlphaCode(codes, alphaQuotaCodes...) ||
		hasAlphaCode(codes, alphaPlanCodes...) ||
		((status == 429 || status == 0) && !strings.Contains(strings.ToLower(text), "token_quota_exceeded") && matchAnyAlpha(alphaQuotaText, text)):
		err.Class = openai.ClassQuota
		err.RetryAfter = retryAfter
	case status == 401 || status == 403 || hasAlphaCode(codes, alphaAuthCodes...) ||
		(status == 400 && alphaAuthText.MatchString(text)):
		err.Class = openai.ClassAuth
	case status == 429 || hasAlphaCode(codes, "rate_limit", "too_many_requests", "throttlingexception") ||
		hasAlphaCodeContaining(codes, "rate_limit") || alphaRateLimitText.MatchString(text):
		err.Class = openai.ClassRateLimit
		err.RetryAfter = retryAfter
	case status == 408 || status == 409 || status >= 500 ||
		((status == 0 || status < 400) &&
			((!hasAlphaCode(codes, alphaInvalidRequestCodes...) && alphaServerText.MatchString(text)) ||
				hasAlphaCode(codes, alphaServerCodes...) || hasAlphaCodeContaining(codes, "exhausted", "unavailable"))):
		err.Class = openai.ClassOverloaded
		err.RetryAfter = retryAfter
	case hasAlphaCode(codes, alphaInvalidRequestCodes...):
		err.Class = openai.ClassInvalidRequest
	case status >= 400 && status < 500:
		err.Class = openai.ClassInvalidRequest
	default:
		err.Class = openai.ClassUnknown
	}
	return err
}

// classifyAlphaStreamError classifies an "error" event the
// gateway sent mid-stream: the same rules with no HTTP status,
// so a plan or quota message still lands in the right class
// instead of reading as a generic stream failure. The message is
// the gateway's own words (there is no status to prefix).
func classifyAlphaStreamError(msg string) *openai.ProviderError {
	err := classifyAlphaError(0, msg, nil)
	err.Message = strings.TrimSpace(msg)
	if err.Message == "" {
		err.Message = "Command Code stream error"
	}
	return err
}

// alphaNetworkError classifies a failure to reach the gateway at
// all (DNS, refused connection, TLS, a read that broke
// mid-stream): retried, naming the host so a DNS outage does not
// read like a broken model.
func alphaNetworkError(err error, baseURL string) *openai.ProviderError {
	target := baseURL
	if u, uerr := url.Parse(baseURL); uerr == nil && u.Hostname() != "" {
		target = u.Hostname()
	}
	return &openai.ProviderError{
		Class:   openai.ClassNetwork,
		Message: fmt.Sprintf("could not reach %s: %v", target, err),
		Cause:   err,
	}
}

// alphaCutStreamError classifies a stream that ended without a
// terminal event and without a finish reason: the gateway closed
// the reply mid-sentence, so the request is retried from
// scratch. (A tool call left pending when the stream is cut is
// an incomplete call instead — reported, never executed — see
// ndjson.go.)
func alphaCutStreamError() *openai.ProviderError {
	return &openai.ProviderError{
		Class:   openai.ClassNetwork,
		Message: "Command Code closed the stream before the reply finished (no terminal event)",
	}
}

// alphaUnreadableEventError classifies a stream line the client
// could not parse as NDJSON: unrecognized, so retried, like
// opencode's unknown failures.
func alphaUnreadableEventError(err error) *openai.ProviderError {
	return &openai.ProviderError{
		Class:   openai.ClassUnknown,
		Message: fmt.Sprintf("Command Code sent an unreadable stream event: %v", err),
		Cause:   err,
	}
}

// alphaProviderMessage builds the technical message for an HTTP
// failure: "provider returned <status>" plus the gateway's own
// message when the body carried one.
func alphaProviderMessage(status int, detail string) string {
	if detail != "" {
		return fmt.Sprintf("provider returned %d: %s", status, detail)
	}
	return fmt.Sprintf("provider returned %d", status)
}

// alphaErrorDetail extracts the human-readable message from an
// error body, trying the layouts gateways use in priority order:
// {"error":{"message":…}}, {"error":"…"}, {"message":…},
// {"detail":…}. A body that is not JSON is used as-is unless it
// is HTML (a gateway error page is markup, not an explanation).
func alphaErrorDetail(body string) string {
	text := strings.TrimSpace(body)
	if text == "" {
		return ""
	}
	var doc any
	if err := json.Unmarshal([]byte(text), &doc); err == nil {
		if msg := alphaErrorMessageFromJSON(doc); msg != "" {
			return msg
		}
	}
	if strings.HasPrefix(strings.ToLower(text), "<!doctype") || strings.HasPrefix(strings.ToLower(text), "<html") {
		return ""
	}
	if len(text) > 2000 {
		return text[:2000] + "…"
	}
	return text
}

func alphaErrorMessageFromJSON(doc any) string {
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

// alphaErrorCodes collects the gateway's error codes from a body
// and a message: the "code" / "type" fields of the error object
// (and of the top level), lowercased.
func alphaErrorCodes(body, message string) []string {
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
	return codes
}

func hasAlphaCode(codes []string, want ...string) bool {
	for _, c := range codes {
		for _, w := range want {
			if c == w {
				return true
			}
		}
	}
	return false
}

func hasAlphaCodeContaining(codes []string, substr ...string) bool {
	for _, c := range codes {
		for _, s := range substr {
			if strings.Contains(c, s) {
				return true
			}
		}
	}
	return false
}

func matchAnyAlpha(res []*regexp.Regexp, text string) bool {
	for _, re := range res {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

func isAlphaOverflowMessage(text string) bool {
	return !matchAnyAlpha(alphaOverflowExclusions, text) && matchAnyAlpha(alphaOverflowText, text)
}

var (
	alphaOverflowCodes = []string{"context_length_exceeded", "model_context_window_exceeded", "request_too_large"}
	alphaOverflowText  = []*regexp.Regexp{
		regexp.MustCompile(`(?i)prompt is too long`),
		regexp.MustCompile(`(?i)input is too long for (?:the )?(?:requested|selected) model`),
		regexp.MustCompile(`(?i)exceeds the context window`),
		regexp.MustCompile(`(?i)exceeds (?:the )?(?:model'?s )?maximum context length`),
		regexp.MustCompile(`(?i)maximum context length is \d+ tokens?`),
		regexp.MustCompile(`(?i)context[_ ]length[_ ]exceeded`),
		regexp.MustCompile(`(?i)context length is only \d+ tokens?`),
		regexp.MustCompile(`(?i)context window exceeded`),
		regexp.MustCompile(`(?i)too many tokens`),
		regexp.MustCompile(`(?i)token limit exceeded`),
	}
	alphaOverflowExclusions = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^(throttling error|service unavailable):`),
		regexp.MustCompile(`(?i)rate limit`),
		regexp.MustCompile(`(?i)too many requests`),
		regexp.MustCompile(`(?i)max[_ ]tokens must be less than`),
	}
	alphaPayloadTooLargeText = []*regexp.Regexp{
		regexp.MustCompile(`(?i)request entity too large`),
		regexp.MustCompile(`(?i)payload too large`),
		regexp.MustCompile(`(?i)request too large`),
	}
	alphaContentPolicyCodes = []string{
		"content_filter", "content_moderation", "responsibleaipolicyviolation",
		"content_policy_violation", "prohibited_content", "blocklist",
		"content_blocked", "sensitive_words_detected",
	}
	alphaContentPolicyText = regexp.MustCompile(`(?i)violating our usage policy|blocked by content filtering policy|content[-_\s]?policy|rejected (?:as a result of our|by the) safety system|detected potentially unsafe or sensitive content`)
	alphaQuotaCodes        = []string{
		"insufficient_quota", "usage_not_included", "billing_error",
		"gousagelimiterror", "budgetlimiterror", "freeusagelimiterror", "creditlimitexceeded",
	}
	// alphaPlanCodes: the Go plan has no API access for this
	// model — a plan failure, not a bad key. The gateway sends
	// either code with 403 and the message "Your Go plan doesn't
	// include API access. Upgrade to Pro or higher…".
	alphaPlanCodes = []string{"model_not_in_plan", "upgrade_required"}
	alphaQuotaText = []*regexp.Regexp{
		regexp.MustCompile(`(?i)insufficient[-_\s]?(?:quota|balance)`),
		regexp.MustCompile(`(?i)quota[-_\s]?exceeded`),
		regexp.MustCompile(`(?i)budget exceeded`),
		regexp.MustCompile(`(?i)usage limit`),
		regexp.MustCompile(`(?i)limit exhausted`),
		regexp.MustCompile(`(?i)package has expired`),
		regexp.MustCompile(`(?i)plan does not yet include`),
		regexp.MustCompile(`(?i)doesn't include api access`),
	}
	alphaAuthCodes      = []string{"authentication_error", "permission_error", "permission_denied", "api_key_invalid"}
	alphaAuthText       = regexp.MustCompile(`(?i)incorrect api key provided`)
	alphaRateLimitText  = regexp.MustCompile(`(?i)rate increased too quickly|rate[-_\s]?limit|too[_\s]?many[_\s]?requests`)
	alphaServerCodes    = []string{"api_error", "internal_error", "overloaded_error", "server_error", "server_is_overloaded", "slow_down"}
	alphaServerText     = regexp.MustCompile(`(?i)\b(?:try again|(?:please |you can )?retry (?:the |this |your )?request|try (?:the |this |your )?request again|(?:currently |temporarily )?at capacity|overloaded|temporarily unavailable|service[-_\s]?unavailable|(?:server|internal)[-_\s]?error|server (?:is )?busy|provider returned (?:an )?error|resource[-_\s]?exhausted|upstream (?:connect|connection|request))\b`)
	alphaInvalidRequestCodes = []string{"model_not_found", "invalid_prompt", "invalid_request", "invalid_request_error", "validationexception"}
)

// alphaRetryDelay is the wait before retry number attempt
// (0-based: the first retry waits the base delay), mirroring
// internal/openai/retry.go: exponential backoff from 2 s capped
// at 10 s per gap, up to +20% jitter, never below a
// provider-requested Retry-After (capped at 15 minutes).
// With noRetryBackoff the gap is 0: retries happen at once,
// Retry-After ignored.
// Zero base/max mean the openai defaults; tests set them small
// so a retry does not sleep for seconds.
func (c *AlphaClient) alphaRetryDelay(attempt int, retryAfter time.Duration) time.Duration {
	if c.noRetryBackoff {
		return 0
	}
	base := c.retryBaseDelay
	if base <= 0 {
		base = openai.DefaultRetryBaseDelay
	}
	max := c.retryMaxDelay
	if max <= 0 {
		max = openai.DefaultRetryMaxDelay
	}
	d := base
	for i := 0; i < attempt; i++ {
		d *= 2
		if d >= max {
			d = max
			break
		}
	}
	if d > max {
		d = max
	}
	d = time.Duration(float64(d) * (1 + rand.Float64()*0.2))
	if retryAfter > 0 {
		if retryAfter > openai.MaxRetryAfter {
			retryAfter = openai.MaxRetryAfter
		}
		if retryAfter > d {
			d = retryAfter
		}
	}
	return d
}
