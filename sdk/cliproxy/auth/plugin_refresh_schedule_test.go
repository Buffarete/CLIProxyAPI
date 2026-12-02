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
//  6. The real OpenCode Go plugin puts its access token in the api_key attribute,
//     so the login looks like an API key. It must still refresh (fix #20 missed this).
//  7. The host can drop NextRefreshAfter on reload. A plugin login that holds a
//     refresh token must still refresh before its expiry.
//  8. A plugin login with no refresh token (a real API key) must never refresh.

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

type fakePluginStorage struct{ refreshable bool }

func (s *fakePluginStorage) SaveTokenToFile(string) error { return nil }
func (s *fakePluginStorage) PluginRefreshable() bool      { return s.refreshable }

// realPluginLogin matches what the OpenCode Go plugin hands the host: the token in
// the api_key attribute, the expiry in metadata, and plugin-owned storage.
func realPluginLogin(expiry time.Time, refreshable bool) *Auth {
	return &Auth{
		ID:         "opencode-go-real.json",
		Provider:   "opencode-go",
		Status:     StatusActive,
		Storage:    &fakePluginStorage{refreshable: refreshable},
		Attributes: map[string]string{"api_key": "access", "base_url": "https://example.invalid"},
		Metadata: map[string]any{
			"type":    "opencode-go",
			"expired": expiry.UTC().Format(time.RFC3339),
		},
	}
}

func TestRealPluginLoginRefreshesBeforeExpiry(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(30 * 24 * time.Hour)
	mgr := NewManager(nil, nil, nil)
	login := realPluginLogin(expiry, true)

	if mgr.shouldRefresh(login, now) {
		t.Fatal("shouldRefresh = true 30 days before expiry, want false")
	}
	at, ok := nextRefreshCheckAt(now, login, time.Minute)
	if !ok {
		t.Fatal("nextRefreshCheckAt did not schedule a refreshable plugin login")
	}
	if !at.Before(expiry) || at.Before(expiry.Add(-pluginRefreshLead)) {
		t.Fatalf("nextRefreshCheckAt = %v, want within %v before expiry %v", at, pluginRefreshLead, expiry)
	}
	if !mgr.shouldRefresh(login, at) {
		t.Fatalf("shouldRefresh = false at scheduled time %v, want true", at)
	}
	if !mgr.shouldRefresh(login, expiry.Add(time.Hour)) {
		t.Fatal("shouldRefresh = false for an expired plugin login, want true")
	}
	if at, ok := nextRefreshCheckAt(expiry.Add(time.Hour), login, time.Minute); !ok || !at.Equal(expiry.Add(time.Hour)) {
		t.Fatalf("nextRefreshCheckAt after expiry = %v, %v; want now, true", at, ok)
	}
}

func TestPluginLoginWithoutRefreshTokenNeverRefreshes(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	mgr := NewManager(nil, nil, nil)
	login := realPluginLogin(now.Add(-time.Hour), false)
	if mgr.shouldRefresh(login, now) {
		t.Fatal("shouldRefresh = true for a plugin API key, want false")
	}
	if _, ok := nextRefreshCheckAt(now, login, time.Minute); ok {
		t.Fatal("nextRefreshCheckAt scheduled a plugin API key")
	}
}
