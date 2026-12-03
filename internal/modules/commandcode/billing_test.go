package commandcode

import (
	"context"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// fullBillingFake serves the whole usage overlay with the
// researched shapes: whoami with org + limits, credits with
// balances and limited windows, an active Go subscription, and
// a summary for the period.
func fullBillingFake(f *fakeAlphaServer) {
	f.whoamiLimitsBody = `{"org":{"id":"org_1","login":"acme"},"user":{"userName":"ada"},"orgLimits":[]}`
	f.creditsBody = `{"credits":{"planId":"individual-go","monthlyCredits":4,"purchasedCredits":1,"freeCredits":0.5},
		"windowLimits":{"limited":true,
		"fiveHour":{"used":1.2,"cap":5,"resetAt":1796000000000},
		"weekly":{"used":3,"cap":20,"resetAt":1796600000000}}}`
	f.subscriptionsBody = `{"data":{"planId":"individual-go","status":"active",
		"currentPeriodStart":"2026-12-01T00:00:00Z","currentPeriodEnd":"2027-01-01T00:00:00Z"}}`
	f.summaryBody = `{"totalCost":6.5,"totalCount":42,"totalTokensSaved":123}`
}

func TestFetchUsageFull(t *testing.T) {
	f, srv := newFakeAlpha(t, "")
	fullBillingFake(f)
	client := newAlphaClient("user_test-key", module.TransportOpts{})
	client.baseURL = srv.URL
	usage, err := client.FetchUsage(context.Background())
	if err != nil {
		t.Fatalf("FetchUsage: %v", err)
	}
	if usage.Account != "acme" {
		t.Errorf("Account = %q, want acme", usage.Account)
	}
	if usage.PlanID != "individual-go" || usage.PlanName != "Go" || usage.PlanGrant != 10 {
		t.Errorf("plan = %q/%q/$%v, want individual-go/Go/$10", usage.PlanID, usage.PlanName, usage.PlanGrant)
	}
	if usage.Status != "active" {
		t.Errorf("Status = %q, want active", usage.Status)
	}
	if usage.PeriodStart.Format("2006-01-02") != "2026-12-01" || usage.PeriodEnd.Format("2006-01-02") != "2027-01-01" {
		t.Errorf("period = %v–%v, want 2026-12-01–2027-01-01", usage.PeriodStart, usage.PeriodEnd)
	}
	if usage.MonthlyRemaining != 4 || usage.PurchasedRemaining != 1 || usage.FreeRemaining != 0.5 {
		t.Errorf("balances = %v/%v/%v, want 4/1/0.5", usage.MonthlyRemaining, usage.PurchasedRemaining, usage.FreeRemaining)
	}
	if !usage.WindowsLimited || usage.FiveHourUsed != 1.2 || usage.FiveHourCap != 5 {
		t.Errorf("five-hour = limited=%v used=%v cap=%v, want true/1.2/5", usage.WindowsLimited, usage.FiveHourUsed, usage.FiveHourCap)
	}
	if usage.WeeklyUsed != 3 || usage.WeeklyCap != 20 {
		t.Errorf("weekly = %v/%v, want 3/20", usage.WeeklyUsed, usage.WeeklyCap)
	}
	if usage.FiveHourReset.IsZero() || usage.WeeklyReset.IsZero() {
		t.Error("window resets are zero, want the epoch-ms resetAt parsed")
	}
	if !usage.SpentKnown || usage.Spent != 6.5 || usage.Requests != 42 {
		t.Errorf("spent = known=%v $%v over %d requests, want true/$6.5/42", usage.SpentKnown, usage.Spent, usage.Requests)
	}
	// Off-plan pool: remaining 5.5 + spent 6.5 = 12 → 54.17%.
	if !usage.PoolKnown || usage.PoolUsedPct < 54 || usage.PoolUsedPct > 55 {
		t.Errorf("pool = known=%v %.2f%%, want known/≈54.17%%", usage.PoolKnown, usage.PoolUsedPct)
	}
	if f.lastSummarySince == "" {
		t.Error("summary was not fetched with a since")
	}
}

// TestFetchUsageCreditsFailure: losing the credits read loses
// the answer.
func TestFetchUsageCreditsFailure(t *testing.T) {
	f, srv := newFakeAlpha(t, "")
	fullBillingFake(f)
	f.creditsStatus = 500
	f.creditsBody = "boom"
	client := newAlphaClient("user_test-key", module.TransportOpts{})
	client.baseURL = srv.URL
	if _, err := client.FetchUsage(context.Background()); err == nil {
		t.Error("FetchUsage with credits failing = no error, want one")
	}
}

// TestFetchUsageOptionalFailures: a failed subscriptions read
// (or a null plan) and a failed summary read do not fail the
// answer — they are recorded, the plan falls back to the
// credits' plan id, and the pool is not drawn without the
// summary.
func TestFetchUsageOptionalFailures(t *testing.T) {
	f, srv := newFakeAlpha(t, "")
	fullBillingFake(f)
	f.subscriptionsStatus = 500
	f.subscriptionsBody = "boom"
	f.summaryStatus = 500
	f.summaryBody = "boom"
	client := newAlphaClient("user_test-key", module.TransportOpts{})
	client.baseURL = srv.URL
	usage, err := client.FetchUsage(context.Background())
	if err != nil {
		t.Fatalf("FetchUsage: %v", err)
	}
	if usage.SubscriptionsErr == "" {
		t.Error("SubscriptionsErr empty with subscriptions failing, want it recorded")
	}
	// No period without a subscription: no summary, no pool.
	if usage.SpentKnown || usage.PoolKnown {
		t.Errorf("spent/pool known = %v/%v without a period, want false/false", usage.SpentKnown, usage.PoolKnown)
	}
	if usage.PlanID != "individual-go" {
		t.Errorf("PlanID = %q, want the credits' individual-go", usage.PlanID)
	}
	// A null plan reads the same way.
	f.subscriptionsStatus = 0
	f.subscriptionsBody = `{"data":null}`
	usage, err = client.FetchUsage(context.Background())
	if err != nil {
		t.Fatalf("FetchUsage with null plan: %v", err)
	}
	if usage.PlanID != "individual-go" || !usage.PeriodStart.IsZero() {
		t.Errorf("plan/period = %q/%v with a null subscription, want individual-go/zero", usage.PlanID, usage.PeriodStart)
	}
}

// TestFetchUsageSummaryFailure: a failed summary keeps the
// credits and the plan, records the failure, and draws no pool.
func TestFetchUsageSummaryFailure(t *testing.T) {
	f, srv := newFakeAlpha(t, "")
	fullBillingFake(f)
	f.summaryStatus = 500
	f.summaryBody = "boom"
	client := newAlphaClient("user_test-key", module.TransportOpts{})
	client.baseURL = srv.URL
	usage, err := client.FetchUsage(context.Background())
	if err != nil {
		t.Fatalf("FetchUsage: %v", err)
	}
	if usage.SummaryErr == "" {
		t.Error("SummaryErr empty with the summary failing, want it recorded")
	}
	if usage.SpentKnown || usage.PoolKnown {
		t.Errorf("spent/pool known = %v/%v with the summary failing, want false/false", usage.SpentKnown, usage.PoolKnown)
	}
	if usage.MonthlyRemaining != 4 || usage.PlanGrant != 10 {
		t.Errorf("balances/plan = $%v/$%v with the summary failing, want $4/$10", usage.MonthlyRemaining, usage.PlanGrant)
	}
}

// TestFetchUsageWhoamiFailure: losing whoami loses the answer
// (there is no org id to scope the rest with).
func TestFetchUsageWhoamiFailure(t *testing.T) {
	f, srv := newFakeAlpha(t, "")
	fullBillingFake(f)
	f.whoamiLimitsBody = `{"error":"bad key"}`
	// A whoami that answers 200 without an org id is the same loss.
	client := newAlphaClient("user_test-key", module.TransportOpts{})
	client.baseURL = srv.URL
	if _, err := client.FetchUsage(context.Background()); err == nil {
		t.Error("FetchUsage with a whoami without an org id = no error, want one")
	}
}

// TestPlanInfoUnknown: a plan this build cannot size keeps its
// id but draws no name and no grant — the monthly row is shown
// without a denominator instead of a wrong one.
func TestPlanInfoUnknown(t *testing.T) {
	if name, grant, ok := planInfo("individual-future"); ok || name != "" || grant != 0 {
		t.Errorf("planInfo(future) = %q/$%v/%v, want \"\"/$0/false", name, grant, ok)
	}
	if name, grant, ok := planInfo("Individual_GO"); !ok || name != "Go" || grant != 10 {
		t.Errorf("planInfo(Individual_GO) = %q/$%v/%v, want Go/$10/true", name, grant, ok)
	}
}
