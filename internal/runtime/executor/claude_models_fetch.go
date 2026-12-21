package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const (
	claudeModelsFetchTimeout = 30 * time.Second
	claudeModelsMaxPages     = 10
)

// FetchClaudeModels reads GET /v1/models with one Claude login, the way
// Claude Code's SDK client calls it: OAuth bearer, the oauth beta, Claude
// Code's user agent and TLS fingerprint. It follows every page.
func FetchClaudeModels(ctx context.Context, cfg *config.Config, auth *cliproxyauth.Auth) ([]registry.AnthropicModel, error) {
	token, baseURL := claudeCreds(auth)
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("no access token")
	}
	if baseURL == "" {
		baseURL = "https://api.anthropic.com"
	}
	ctx, cancel := context.WithTimeout(ctx, claudeModelsFetchTimeout)
	defer cancel()
	client := helps.NewUtlsHTTPClient(ctx, cfg, auth, 0)
	userAgent := helps.ResolveClaudeDeviceProfile(auth, token, nil, cfg).UserAgent

	var models []registry.AnthropicModel
	afterID := ""
	for page := 0; page < claudeModelsMaxPages; page++ {
		query := url.Values{"beta": {"true"}, "limit": {"100"}}
		if afterID != "" {
			query.Set("after_id", afterID)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/models?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		if isClaudeOAuthToken(token) {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Anthropic-Beta", claudeOAuthBeta)
		} else {
			req.Header.Set("X-Api-Key", token)
		}
		req.Header.Set("Anthropic-Version", "2023-06-01")
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			detail := strings.TrimSpace(string(body))
			if len(detail) > 200 {
				detail = detail[:200]
			}
			return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, detail)
		}
		parsed, err := registry.ParseAnthropicModelsPage(body)
		if err != nil {
			return nil, err
		}
		models = append(models, parsed.Data...)
		if !parsed.HasMore || parsed.LastID == "" || parsed.LastID == afterID {
			return models, nil
		}
		afterID = parsed.LastID
	}
	return nil, fmt.Errorf("more than %d pages", claudeModelsMaxPages)
}
