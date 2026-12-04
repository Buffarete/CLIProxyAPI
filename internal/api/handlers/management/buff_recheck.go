package management

// Buff Cloud fork: POST /buff/recheck, behind Buff Cloud's Recheck and refresh
// buttons.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	claudeauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/claude"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/linked"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/buffcloud"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// PostBuffRecheck serves POST /v8/management/buff/recheck. The body names the
// accounts, {"ids": ["linked-claude_7.json"]}; an empty list or body means every
// account. All of them are read at once: a Claude account through the OAuth
// usage endpoint behind Claude Code's /usage (no model request, no tokens), a
// Codex account through wham/usage. Each success replaces the account's reading
// and clears its cooldown; a failure leaves the account as it was. An account
// read in the last two minutes is not read again. The answer has one result per
// account ({id, at, cached, error}) and GET /buff/accounts' list after the reads.
func (h *Handler) PostBuffRecheck(c *gin.Context) {
	if h.authManager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "core auth manager unavailable"})
		return
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": `body must be {"ids": ["<account id>", ...]}`})
			return
		}
	}
	known := map[string]bool{}
	var all []string
	for _, auth := range h.authManager.List() {
		if auth != nil && isAuthFileListable(auth) {
			known[auth.ID] = true
			// A disabled account has no plan to read; leave it out of a refresh-all.
			if !auth.Disabled && auth.Status != coreauth.StatusDisabled {
				all = append(all, auth.ID)
			}
		}
	}
	ids := all
	if len(body.IDs) > 0 {
		ids = nil
		for _, id := range body.IDs {
			id = strings.TrimSpace(id)
			if !known[id] {
				c.JSON(http.StatusNotFound, gin.H{"error": "no account " + id})
				return
			}
			ids = append(ids, id)
		}
	}
	ctx := c.Request.Context()
	results := make([]buffRecheckResult, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			results[i] = h.recheckOne(ctx, id, time.Now())
		}(i, id)
	}
	wg.Wait()
	now := time.Now()
	c.JSON(http.StatusOK, gin.H{
		"rechecked":   ids,
		"results":     results,
		"recheckedAt": now.UnixMilli(),
		"settings":    h.buffSettings(),
		"accounts":    h.buffAccounts(ctx, now, true),
	})
}

// buffRecheckFresh is how long a recheck's reading stands: a press within it
// answers with that reading instead of reading the account again.
const buffRecheckFresh = 2 * time.Minute

var (
	buffRecheckMu   sync.Mutex
	buffRecheckLast = map[string]time.Time{}
	// buffClaudeUsage reads a Claude account through Claude Code; tests replace it.
	buffClaudeUsage = buffcloud.ReadClaudeUsage
)

type buffRecheckResult struct {
	ID string `json:"id"`
	// At is when the reading was taken (epoch ms); null when it failed.
	At     *int64 `json:"at"`
	Cached bool   `json:"cached,omitempty"`
	Error  string `json:"error,omitempty"`
}

// readClaudeUsage reads a Claude account's plan windows from the OAuth usage
// endpoint, the source behind Claude Code's /usage. It costs no tokens and makes
// no model request. A linked account's token is refreshed from its Claude Code
// dir first; when that or the read fails, a linked account falls back to the
// CLI's own /usage text.
func (h *Handler) readClaudeUsage(ctx context.Context, id string, auth *coreauth.Auth, now time.Time) (http.Header, error) {
	claudeAuth := claudeauth.NewClaudeAuthWithProxyURL(nil, h.authProxyURL(auth))
	if exp, ok := auth.AccessTokenExpirationTime(); ok && time.Until(exp) < 2*time.Minute {
		if fresh, err := h.authManager.ForceRefreshAuth(ctx, id); err == nil && fresh != nil {
			auth = fresh
		}
	}
	if dir := linked.Dir(auth.Metadata); dir != "" {
		if err := linked.Prepare(ctx, claudeAuth.Client(), auth.Metadata, now); err != nil {
			return buffClaudeUsage(ctx, dir, now)
		}
	}
	token, _ := auth.Metadata["access_token"].(string)
	if strings.TrimSpace(token) == "" {
		if dir := linked.Dir(auth.Metadata); dir != "" {
			return buffClaudeUsage(ctx, dir, now)
		}
		// Nothing to read: an account with no token still has its cooldown
		// cleared below, as a press with no reading always did.
		return nil, nil
	}
	body, err := claudeAuth.FetchOAuthUsage(ctx, token)
	if errors.Is(err, claudeauth.ErrOAuthUsageNotAllowed) {
		// The organization blocks plan OAuth, so there is no usage to read. The
		// account keeps its cooldown cleared and reports no reading.
		return nil, nil
	}
	if err != nil {
		if dir := linked.Dir(auth.Metadata); dir != "" {
			return buffClaudeUsage(ctx, dir, now)
		}
		return nil, err
	}
	return buffcloud.ClaudeUsageHeaders(body, now)
}

// authProxyURL is the proxy one account's OAuth read goes through: its own
// override, else the proxy configured for the whole server.
func (h *Handler) authProxyURL(auth *coreauth.Auth) string {
	if auth != nil {
		if proxyURL := strings.TrimSpace(auth.ProxyURL); proxyURL != "" {
			return proxyURL
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cfg == nil {
		return ""
	}
	return strings.TrimSpace(h.cfg.ProxyURL)
}

// recheckOne reads one account's usage now: a Claude account through the OAuth
// usage endpoint behind Claude Code's /usage, a Codex account through
// wham/usage. On success its cooldown is cleared and the new reading replaces
// the old one; on failure the account is left as it was and the error says why.
func (h *Handler) recheckOne(ctx context.Context, id string, now time.Time) buffRecheckResult {
	result := buffRecheckResult{ID: id}
	buffRecheckMu.Lock()
	last, seen := buffRecheckLast[id]
	buffRecheckMu.Unlock()
	if seen && now.Sub(last) < buffRecheckFresh {
		result.At, result.Cached = epochMs(last), true
		return result
	}
	auth, ok := h.authManager.GetByID(id)
	if !ok || auth == nil {
		result.Error = "no account"
		return result
	}
	var headers http.Header
	switch {
	case strings.EqualFold(auth.Provider, "claude"):
		read, err := h.readClaudeUsage(ctx, id, auth, now)
		if err != nil {
			result.Error = err.Error()
			return result
		}
		headers = read
	case strings.EqualFold(auth.Provider, "codex"):
		buffCodexProbe.Forget(id)
		usage := buffCodexProbe.Get(ctx, h.buffHTTPClient(auth), id, func() (buffcloud.CodexCredential, error) {
			return buffCodexCredential(auth)
		}, now)
		if usage.Error != "" {
			result.Error = usage.Error
			return result
		}
		headers = buffcloud.CodexUsageHeaders(usage)
	}
	if _, err := h.authManager.RecheckAuth(ctx, id); err != nil {
		result.Error = err.Error()
		return result
	}
	if headers != nil {
		h.authManager.ObserveQuota(id, headers, now)
	}
	buffRecheckMu.Lock()
	buffRecheckLast[id] = now
	buffRecheckMu.Unlock()
	result.At = epochMs(now)
	return result
}
