package cliproxy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

const (
	claudeModelsRefreshInterval = 30 * time.Minute
	// Auths load just after start; retry the first fetch until one is there.
	claudeModelsStartRetry = 20 * time.Second
	claudeModelsMaxTries   = 3
)

// startClaudeModelsUpdater loads the cached Claude model list, then fetches
// Anthropic's list at start and every 30 minutes. A failed fetch keeps the
// last good list.
func (s *Service) startClaudeModelsUpdater(ctx context.Context) {
	if s.configPath != "" {
		registry.SetClaudeModelsCachePath(filepath.Join(filepath.Dir(s.configPath), "claude-models.json"))
	}
	registry.SetClaudeModelsRefresher(s.refreshClaudeModels)
	go func() {
		wait := time.Duration(0)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if err := s.refreshClaudeModels(ctx); err != nil {
				log.Warnf("claude models: fetch failed, keeping the current list: %v", err)
				if errors.Is(err, errNoClaudeAccount) {
					wait = claudeModelsStartRetry
					continue
				}
			}
			wait = claudeModelsRefreshInterval
		}
	}()
}

var errNoClaudeAccount = errors.New("no enabled Claude login")

// refreshClaudeModels asks Anthropic with up to three enabled Claude logins,
// one after another, until one answers.
func (s *Service) refreshClaudeModels(ctx context.Context) error {
	if s == nil || s.coreManager == nil {
		return errNoClaudeAccount
	}
	cfg := s.currentConfig()
	var failures []string
	tries := 0
	for _, auth := range s.coreManager.List() {
		if auth == nil || auth.Disabled || auth.Status == coreauth.StatusDisabled ||
			!strings.EqualFold(auth.Provider, "claude") || auth.AuthKind() == coreauth.AuthKindAPIKey {
			continue
		}
		if tries == claudeModelsMaxTries {
			break
		}
		tries++
		models, err := executor.FetchClaudeModels(ctx, cfg, auth)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", auth.ID, err))
			continue
		}
		changed, count, err := registry.SetClaudeModelsFromAPI(models)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", auth.ID, err))
			continue
		}
		if changed {
			log.Infof("claude models: %d models from Anthropic (auth=%s), list updated", count, auth.ID)
		} else {
			log.Debugf("claude models: %d models from Anthropic (auth=%s), no change", count, auth.ID)
		}
		return nil
	}
	if tries == 0 {
		return errNoClaudeAccount
	}
	return errors.New(strings.Join(failures, "; "))
}
