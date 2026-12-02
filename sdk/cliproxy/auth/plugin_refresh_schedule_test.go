package auth

import (
	"testing"
	"time"
)

// Plugin providers (for example the OpenCode Go plugin) have no refresh lead in
// the host registry. They tell the host when to refresh through NextRefreshAfter.
// Before this fix, the host ignored that time for providers without a lead, so a
// plugin login was never refreshed and failed with 401 when its token expired.
//
// Ways this can fail:
//  1. A plugin login is never refreshed after NextRefreshAfter passes (the bug).
//  2. A plugin login is refreshed before NextRefreshAfter (too early, wastes calls).
//  3. The scheduler never wakes up for a plugin login, so shouldRefresh is never asked.
//  4. Logins without a lead, NextRefreshAfter or expiry start to refresh (behaviour change).
//  5. API key logins start to refresh.

func pluginLogin(expiry, nextRefresh time.Time) *Auth {
	return &Auth{
		ID:               "opencode-go-test.json",
		Provider:         "opencode-go",
		Status:           StatusActive,
		NextRefreshAfter: nextRefresh,
		Metadata: map[string]any{
			"type":          "opencode-go",
			"access_token":  "access",
			"refresh_token": "refresh",
			"expired":       expiry.UTC().Format(time.RFC3339),
		},
	}
}

func TestPluginLoginRefreshesAfterNextRefreshAfter(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(30 * 24 * time.Hour)
	nextRefresh := expiry.Add(-5 * time.Minute)
	mgr := NewManager(nil, nil, nil)

	before := pluginLogin(expiry, nextRefresh)
	if mgr.shouldRefresh(before, now) {
		t.Fatal("shouldRefresh = true before NextRefreshAfter, want false")
	}
	if at, ok := nextRefreshCheckAt(now, before, time.Minute); !ok || !at.Equal(nextRefresh) {
		t.Fatalf("nextRefreshCheckAt = %v, %v; want %v, true", at, ok, nextRefresh)
	}

	due := nextRefresh.Add(time.Second)
	if !mgr.shouldRefresh(before, due) {
		t.Fatal("shouldRefresh = false after NextRefreshAfter, want true")
	}
	if at, ok := nextRefreshCheckAt(due, before, time.Minute); !ok || !at.Equal(due) {
		t.Fatalf("nextRefreshCheckAt after NextRefreshAfter = %v, %v; want %v, true", at, ok, due)
	}

	expired := expiry.Add(time.Hour)
	if !mgr.shouldRefresh(before, expired) {
		t.Fatal("shouldRefresh = false for an expired plugin login, want true")
	}
}

func TestLoginWithoutLeadOrScheduleStaysUnrefreshed(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	mgr := NewManager(nil, nil, nil)

	noSchedule := pluginLogin(now.Add(-time.Hour), time.Time{})
	if mgr.shouldRefresh(noSchedule, now) {
		t.Fatal("shouldRefresh = true with no lead and no NextRefreshAfter, want false")
	}
	if _, ok := nextRefreshCheckAt(now, noSchedule, time.Minute); ok {
		t.Fatal("nextRefreshCheckAt scheduled a login with no lead and no NextRefreshAfter")
	}

	noExpiry := &Auth{ID: "x.json", Provider: "opencode-go", Status: StatusActive, NextRefreshAfter: now.Add(-time.Minute), Metadata: map[string]any{"type": "opencode-go"}}
	if mgr.shouldRefresh(noExpiry, now) {
		t.Fatal("shouldRefresh = true for a login with no expiry, want false")
	}

	apiKey := &Auth{ID: "k", Provider: "opencode-go", Status: StatusActive, NextRefreshAfter: now.Add(-time.Minute), Attributes: map[string]string{"api_key": "k"}, Metadata: map[string]any{"expired": now.Add(-time.Hour).Format(time.RFC3339)}}
	if mgr.shouldRefresh(apiKey, now) {
		t.Fatal("shouldRefresh = true for an API key login, want false")
	}
}
