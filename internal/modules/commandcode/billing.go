// Usage view: /alpha/billing/credits + /alpha/billing/subscriptions
// + /alpha/usage/summary (phase 4). The shapes come from two
// independent secondary sources that read them out of the
// shipping CLI bundle (WinPulse Docs/providers/command-code.md,
// from command-code@1.51.3 dist/cli.mjs; xhd2015/agent-pro, a Go
// package with the same calls) — neither was verified against a
// live account, so every field is decoded leniently and a shape
// that does not parse is an error, not a guess.
//
// The CLI's usage overlay runs whoami first and alone (its org
// id scopes the rest), then credits + subscriptions concurrently,
// then the summary last (since = the subscription's period
// start). Losing credits loses the answer; losing subscriptions
// or the summary is not fatal (pay-as-you-go with no subscription
// is a complete answer). All four are read-only GETs, so polling
// costs no credits. All are undocumented and can change.

package commandcode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// planGrant is one entry of the CLI's own display table: the
// monthly credit grant in USD for a plan id. The table sizes the
// monthly row (monthlyCredits is only the remainder: spent =
// grant − remainder), so a plan this build cannot size draws no
// denominator and the row is labelled estimated. Matching is on
// the whole id, lowercased, "_" folded to "-": the CLI matches
// on prefix, which would mis-size a future individual-pro-v2.
var planGrants = map[string]struct {
	name  string
	grant float64
}{
	"individual-go":       {"Go", 10},
	"individual-provider": {"Provider", 15},
	"individual-pro":      {"Pro", 30},
	"individual-pro-v1":   {"Pro", 80},
	"individual-goat":     {"GOAT", 70},
	"individual-max":      {"Max", 150},
	"individual-ultra":    {"Ultra", 300},
	"teams-pro":           {"Teams Pro", 40},
}

// normalizePlanID folds a plan id for the grant table.
func normalizePlanID(id string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(id)), "_", "-")
}

// planInfo returns the display name and monthly grant for a plan
// id, or false when this build cannot size it.
func planInfo(id string) (name string, grant float64, ok bool) {
	p, ok := planGrants[normalizePlanID(id)]
	if !ok {
		return "", 0, false
	}
	return p.name, p.grant, true
}

// whoamiLimits is GET /alpha/whoami?limits=1: the org id that
// scopes the billing reads, the account names, and the org
// limits (fetched, like the CLI, but not shown: the usage view
// is the plan, the balances and the windows).
type whoamiLimits struct {
	Org struct {
		ID    string `json:"id"`
		Login string `json:"login"`
	} `json:"org"`
	User struct {
		UserName string `json:"userName"`
	} `json:"user"`
}

// billingCredits is GET /alpha/billing/credits?orgId=...: the
// remaining balances in USD, and the 5-hour and weekly windows
// (resetAt is epoch milliseconds; drawn only when limited).
type billingCredits struct {
	Credits struct {
		PlanID           string  `json:"planId"`
		MonthlyCredits   float64 `json:"monthlyCredits"`
		PurchasedCredits float64 `json:"purchasedCredits"`
		FreeCredits      float64 `json:"freeCredits"`
	} `json:"credits"`
	WindowLimits struct {
		Limited  bool `json:"limited"`
		FiveHour struct {
			Used    float64 `json:"used"`
			Cap     float64 `json:"cap"`
			ResetAt any     `json:"resetAt"`
		} `json:"fiveHour"`
		Weekly struct {
			Used    float64 `json:"used"`
			Cap     float64 `json:"cap"`
			ResetAt any     `json:"resetAt"`
		} `json:"weekly"`
	} `json:"windowLimits"`
}

// billingSubscription is GET /alpha/billing/subscriptions?orgId=...:
// the plan, its status and its billing period. data is null when
// there is no plan. The period bounds may be ISO strings or epoch
// numbers.
type billingSubscription struct {
	Data *struct {
		PlanID             string `json:"planId"`
		Status             string `json:"status"`
		CurrentPeriodStart any    `json:"currentPeriodStart"`
		CurrentPeriodEnd   any    `json:"currentPeriodEnd"`
	} `json:"data"`
}

// usageSummary is GET /alpha/usage/summary?orgId=...&since=...:
// the period spend in USD and the request count.
type usageSummary struct {
	TotalCost  float64 `json:"totalCost"`
	TotalCount int64   `json:"totalCount"`
}

// parseBillingTime decodes a billing timestamp: an ISO string, or
// an epoch number in milliseconds (or seconds, by magnitude).
func parseBillingTime(v any) time.Time {
	switch t := v.(type) {
	case string:
		if ts, err := time.Parse(time.RFC3339, t); err == nil {
			return ts
		}
	case float64:
		if t > 1e12 {
			return time.UnixMilli(int64(t)).UTC()
		}
		if t > 0 {
			return time.Unix(int64(t), 0).UTC()
		}
	}
	return time.Time{}
}

// getBillingJSON is one authenticated billing GET, decoded into
// out. A non-200 is classified like the /alpha/generate failures
// (a 401 reads as auth, not as a network blip).
func (c *AlphaClient) getBillingJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("could not reach %s: %w", c.baseURL, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	// The Go client xhd2015/agent-pro sends User-Agent: cli on
	// these reads: Cloudflare answers key-only requests with no
	// User-Agent with 403 (error code 1010).
	req.Header.Set("User-Agent", "cli")
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return alphaNetworkError(err, c.baseURL)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return classifyAlphaError(resp.StatusCode, string(body), resp.Header)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("Command Code %s returned an unreadable reply: %w", path, err)
	}
	return nil
}

// fetchWhoamiLimits reads GET /alpha/whoami?limits=1.
func (c *AlphaClient) fetchWhoamiLimits(ctx context.Context) (*whoamiLimits, error) {
	var who whoamiLimits
	if err := c.getBillingJSON(ctx, "/alpha/whoami?limits=1", &who); err != nil {
		return nil, err
	}
	return &who, nil
}

// fetchCredits reads GET /alpha/billing/credits?orgId=....
func (c *AlphaClient) fetchCredits(ctx context.Context, orgID string) (*billingCredits, error) {
	var credits billingCredits
	if err := c.getBillingJSON(ctx, "/alpha/billing/credits?orgId="+orgID, &credits); err != nil {
		return nil, err
	}
	return &credits, nil
}

// fetchSubscriptions reads GET /alpha/billing/subscriptions?orgId=....
func (c *AlphaClient) fetchSubscriptions(ctx context.Context, orgID string) (*billingSubscription, error) {
	var sub billingSubscription
	if err := c.getBillingJSON(ctx, "/alpha/billing/subscriptions?orgId="+orgID, &sub); err != nil {
		return nil, err
	}
	return &sub, nil
}

// fetchSummary reads GET /alpha/usage/summary?orgId=...&since=...,
// with since passed verbatim (the subscription's period start).
func (c *AlphaClient) fetchSummary(ctx context.Context, orgID, since string) (*usageSummary, error) {
	var sum usageSummary
	if err := c.getBillingJSON(ctx, "/alpha/usage/summary?orgId="+orgID+"&since="+since, &sum); err != nil {
		return nil, err
	}
	return &sum, nil
}

// FetchUsage reads the usage overlay: whoami first (its org id
// scopes the rest), then credits + subscriptions concurrently,
// then the summary last. Losing credits loses the answer; a
// failed subscriptions or summary read is recorded on the Usage
// instead of failing it. Without a subscription period there is
// no since for the summary, so it is skipped.
func (c *AlphaClient) FetchUsage(ctx context.Context) (*module.Usage, error) {
	who, err := c.fetchWhoamiLimits(ctx)
	if err != nil {
		return nil, err
	}
	if who.Org.ID == "" {
		return nil, fmt.Errorf("Command Code whoami returned no org id")
	}
	type credRes struct {
		credits *billingCredits
		err     error
	}
	type subRes struct {
		sub *billingSubscription
		err error
	}
	credCh := make(chan credRes, 1)
	subCh := make(chan subRes, 1)
	go func() {
		credits, err := c.fetchCredits(ctx, who.Org.ID)
		credCh <- credRes{credits, err}
	}()
	go func() {
		sub, err := c.fetchSubscriptions(ctx, who.Org.ID)
		subCh <- subRes{sub, err}
	}()
	cred := <-credCh
	if cred.err != nil {
		return nil, cred.err
	}
	sub := <-subCh

	usage := &module.Usage{
		MonthlyRemaining:   math.Max(0, cred.credits.Credits.MonthlyCredits),
		PurchasedRemaining: math.Max(0, cred.credits.Credits.PurchasedCredits),
		FreeRemaining:      math.Max(0, cred.credits.Credits.FreeCredits),
		WindowsLimited:     cred.credits.WindowLimits.Limited,
	}
	if who.Org.Login != "" {
		usage.Account = who.Org.Login
	} else if who.User.UserName != "" {
		usage.Account = who.User.UserName
	}
	if usage.WindowsLimited {
		usage.FiveHourUsed = cred.credits.WindowLimits.FiveHour.Used
		usage.FiveHourCap = cred.credits.WindowLimits.FiveHour.Cap
		usage.FiveHourReset = parseBillingTime(cred.credits.WindowLimits.FiveHour.ResetAt)
		usage.WeeklyUsed = cred.credits.WindowLimits.Weekly.Used
		usage.WeeklyCap = cred.credits.WindowLimits.Weekly.Cap
		usage.WeeklyReset = parseBillingTime(cred.credits.WindowLimits.Weekly.ResetAt)
	}
	// The plan id: the subscription's, else the credits'.
	planID := cred.credits.Credits.PlanID
	if sub.err != nil {
		usage.SubscriptionsErr = sub.err.Error()
	} else if sub.sub != nil && sub.sub.Data != nil {
		usage.Status = sub.sub.Data.Status
		usage.PeriodStart = parseBillingTime(sub.sub.Data.CurrentPeriodStart)
		usage.PeriodEnd = parseBillingTime(sub.sub.Data.CurrentPeriodEnd)
		if sub.sub.Data.PlanID != "" {
			planID = sub.sub.Data.PlanID
		}
	}
	if planID != "" {
		usage.PlanID = planID
		if name, grant, ok := planInfo(planID); ok {
			usage.PlanName = name
			usage.PlanGrant = grant
		}
	}
	// The summary, since the period start — only when a period
	// is known.
	if !usage.PeriodStart.IsZero() {
		since := usage.PeriodStart.Format(time.RFC3339)
		sum, err := c.fetchSummary(ctx, who.Org.ID, since)
		if err != nil {
			usage.SummaryErr = err.Error()
		} else {
			usage.Spent = math.Max(0, sum.TotalCost)
			usage.SpentKnown = true
			usage.Requests = sum.TotalCount
			// The off-plan pool: remaining + spent, both halves
			// actually reported — absent is not zero.
			remaining := usage.MonthlyRemaining + usage.PurchasedRemaining + usage.FreeRemaining
			if pool := remaining + usage.Spent; pool > 0 {
				usage.PoolUsedPct = 100 * usage.Spent / pool
				usage.PoolKnown = true
			}
		}
	}
	return usage, nil
}
