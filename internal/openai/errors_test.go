package openai

// Classification tests: each case is a (status, body) pair and
// the class opencode's classifyProviderFailure would assign it.

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestClassifyHTTPError(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		header    http.Header
		class     ErrorClass
		retryable bool
		retryAfter time.Duration
	}{
		{"401 auth", 401, `{"error":{"message":"Incorrect API key","code":"invalid_request_error"}}`, nil, ClassAuth, false, 0},
		{"403 auth", 403, `{"error":{"message":"Forbidden","code":"permission_denied"}}`, nil, ClassAuth, false, 0},
		{"400 bad api key text", 400, `{"error":{"message":"Incorrect API key provided: sk-xxx"}}`, nil, ClassAuth, false, 0},
		{"429 rate limit", 429, `{"error":{"message":"Rate limit exceeded","code":"rate_limit_exceeded"}}`, nil, ClassRateLimit, true, 0},
		{"429 with retry-after", 429, `{"error":{"message":"slow down","code":"rate_limit_exceeded"}}`, http.Header{"Retry-After": {"3"}}, ClassRateLimit, true, 3 * time.Second},
		{"429 quota text is quota not throttle", 429, `{"error":{"message":"You have insufficient quota for this request"}}`, nil, ClassQuota, false, 0},
		{"429 cerebras token throttle is rate limit", 429, `{"error":{"message":"token_quota_exceeded: too many tokens processed"}}`, nil, ClassRateLimit, true, 0},
		{"429 overflow wording is still throttle", 429, `{"error":{"message":"too many tokens processed, please slow down"}}`, nil, ClassRateLimit, true, 0},
		{"402 quota", 402, `{"error":{"message":"Insufficient quota","code":"insufficient_quota"}}`, nil, ClassQuota, false, 0},
		{"500 overloaded", 500, `{"error":{"message":"Internal server error","code":"internal_error"}}`, nil, ClassOverloaded, true, 0},
		{"503 overloaded with retry-after", 503, `{"error":{"message":"Service unavailable"}}`, http.Header{"Retry-After": {"120"}}, ClassOverloaded, true, 120 * time.Second},
		{"502 overloaded", 502, `<html><body>Bad Gateway</body></html>`, nil, ClassOverloaded, true, 0},
		{"408 overloaded", 408, `{"error":{"message":"Request timed out"}}`, nil, ClassOverloaded, true, 0},
		{"400 context overflow code", 400, `{"error":{"message":"too long","code":"context_length_exceeded"}}`, nil, ClassOverflow, false, 0},
		{"400 prompt too long", 400, `{"error":{"message":"Prompt is too long. Reduce the length of the messages."}}`, nil, ClassOverflow, false, 0},
		{"400 maximum context length", 400, `{"error":{"message":"This model's maximum context length is 128000 tokens"}}`, nil, ClassOverflow, false, 0},
		{"400 context window exceeded", 400, `{"error":{"message":"context window exceeded"}}`, nil, ClassOverflow, false, 0},
		{"413 payload too large", 413, `{"error":{"message":"Request entity too large"}}`, nil, ClassOverflow, false, 0},
		{"400 model not found", 400, `{"error":{"message":"The model does not exist","code":"model_not_found"}}`, nil, ClassInvalidRequest, false, 0},
		{"400 generic", 400, `{"error":{"message":"Bad request"}}`, nil, ClassInvalidRequest, false, 0},
		{"400 content filter", 400, `{"error":{"message":"Blocked","code":"content_filter"}}`, nil, ClassContentFilter, false, 0},
		{"400 safety code", 400, `{"error":{"message":"Blocked","code":"safety"}}`, nil, ClassContentFilter, false, 0},
		{"400 policy text", 400, `{"error":{"message":"This request was rejected by the safety system"}}`, nil, ClassContentFilter, false, 0},
		{"404 invalid request", 404, `{"error":{"message":"Not found"}}`, nil, ClassInvalidRequest, false, 0},
		{"500 server code on 400 stays invalid", 400, `{"error":{"message":"bad input","code":"server_error"}}`, nil, ClassInvalidRequest, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyHTTPError(tc.status, tc.body, tc.header)
			if err.Class != tc.class {
				t.Errorf("class = %q, want %q (error %q)", err.Class, tc.class, err.Message)
			}
			if err.Retryable() != tc.retryable {
				t.Errorf("retryable = %v, want %v", err.Retryable(), tc.retryable)
			}
			if err.Status != tc.status {
				t.Errorf("status = %d, want %d", err.Status, tc.status)
			}
			if err.RetryAfter != tc.retryAfter {
				t.Errorf("retryAfter = %s, want %s", err.RetryAfter, tc.retryAfter)
			}
		})
	}
}

func TestErrorDetail(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"openai shape", `{"error":{"message":"Incorrect API key"}}`, "Incorrect API key"},
		{"string error", `{"error":"boom"}`, "boom"},
		{"top-level message", `{"message":"went wrong"}`, "went wrong"},
		{"aws Message", `{"Message":"went wrong"}`, "went wrong"},
		{"problem detail", `{"detail":"nope"}`, "nope"},
		{"errors array", `{"errors":[{"message":"first"}]}`, "first"},
		{"plain text", `Service temporarily unavailable`, "Service temporarily unavailable"},
		{"html page is not a message", `<html><body>Bad Gateway</body></html>`, ""},
		{"empty", ``, ""},
		{"not json, not html", `rate limited`, "rate limited"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := errorDetail(tc.body); got != tc.want {
				t.Errorf("errorDetail(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
	// A very long body is truncated.
	long := strings.Repeat("x", 3000)
	if got := errorDetail(long); len(got) > maxErrorBodyChars+10 {
		t.Errorf("errorDetail(long) = %d chars, want it truncated near %d", len(got), maxErrorBodyChars)
	}
}

func TestProviderErrorUserMessages(t *testing.T) {
	cases := []struct {
		name string
		err  *ProviderError
		want string // substring
	}{
		{"auth names the key", &ProviderError{Class: ClassAuth, Status: 401, Message: "provider returned 401: Incorrect API key"}, "API key"},
		{"rate limit", &ProviderError{Class: ClassRateLimit, Status: 429, Message: "provider returned 429: slow down"}, "rate-limiting"},
		{"rate limit with retry-after", &ProviderError{Class: ClassRateLimit, Status: 429, Message: "provider returned 429", RetryAfter: 5 * time.Second}, "5s"},
		{"quota", &ProviderError{Class: ClassQuota, Status: 402, Message: "provider returned 402"}, "Usage limit"},
		{"overloaded", &ProviderError{Class: ClassOverloaded, Status: 503, Message: "provider returned 503"}, "overloaded"},
		{"overflow names the window", &ProviderError{Class: ClassOverflow, Status: 400, Message: "provider returned 400: too long"}, "context window"},
		{"content filter", &ProviderError{Class: ClassContentFilter, Status: 400, Message: "provider returned 400: Blocked"}, "refused"},
		{"network names the host", &ProviderError{Class: ClassNetwork, Message: "could not reach api.example.com: dial tcp: lookup failed"}, "api.example.com"},
		{"invalid request keeps the detail", &ProviderError{Class: ClassInvalidRequest, Status: 400, Message: "provider returned 400: The model does not exist"}, "does not exist"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.UserMessage(); !strings.Contains(got, tc.want) {
				t.Errorf("UserMessage() = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

func TestNetworkAndCutErrorsAreRetryable(t *testing.T) {
	if got := networkError(errForTest("dial tcp: connection refused"), "http://127.0.0.1:18080/v1"); got.Class != ClassNetwork || !got.Retryable() {
		t.Errorf("networkError = %+v, want class network retryable", got)
	}
	if got := cutStreamError(); got.Class != ClassNetwork || !got.Retryable() {
		t.Errorf("cutStreamError = %+v, want class network retryable", got)
	}
	if got := unreadableEventError(errForTest("unexpected end")); got.Class != ClassUnknown || !got.Retryable() {
		t.Errorf("unreadableEventError = %+v, want class unknown retryable", got)
	}
}

func errForTest(msg string) error { return &testError{msg} }

type testError struct{ msg string }

func (e *testError) Error() string { return e.msg }
