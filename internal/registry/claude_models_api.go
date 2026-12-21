package registry

// Buff Cloud fork: the Claude model list comes from Anthropic's /v1/models,
// read with a Claude account's own login, so a new model routes with no code
// change. models.json stays as the seed: it fills what the API does not give
// (descriptions, budget ranges) and is the list until the first fetch.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

// AnthropicModelsPage is one page of GET /v1/models.
type AnthropicModelsPage struct {
	Data    []AnthropicModel `json:"data"`
	HasMore bool             `json:"has_more"`
	LastID  string           `json:"last_id"`
}

// AnthropicModel is one model as /v1/models describes it.
type AnthropicModel struct {
	ID             string                     `json:"id"`
	DisplayName    string                     `json:"display_name"`
	CreatedAt      string                     `json:"created_at"`
	Line           string                     `json:"line"`
	Lifecycle      string                     `json:"lifecycle"`
	MaxInputTokens int                        `json:"max_input_tokens"`
	MaxTokens      int                        `json:"max_tokens"`
	Capabilities   anthropicModelCapabilities `json:"capabilities"`
}

type anthropicSupported struct {
	Supported bool `json:"supported"`
}

type anthropicModelCapabilities struct {
	Effort   map[string]json.RawMessage `json:"effort"`
	Thinking *struct {
		Supported bool                          `json:"supported"`
		Types     map[string]anthropicSupported `json:"types"`
	} `json:"thinking"`
	ImageInput  *anthropicSupported `json:"image_input"`
	ServerTools *struct {
		WebSearch *anthropicSupported `json:"web_search"`
	} `json:"server_tools"`
}

var claudeEffortOrder = []string{"low", "medium", "high", "xhigh", "max"}

// ParseAnthropicModelsPage decodes one /v1/models page.
func ParseAnthropicModelsPage(data []byte) (AnthropicModelsPage, error) {
	var page AnthropicModelsPage
	if err := json.Unmarshal(data, &page); err != nil {
		return page, fmt.Errorf("decode /v1/models page: %w", err)
	}
	return page, nil
}

// ClaudeModelVersion parses a Claude model ID into family and version:
// claude-opus-5-6[1m] is opus 5.6, claude-opus-5 is opus 5.0,
// claude-sonnet-4-5-20250929 is sonnet 4.5, claude-3-7-sonnet-20250219 is
// sonnet 3.7. ok is false when the ID names no family and version.
func ClaudeModelVersion(model string) (family string, major, minor int, ok bool) {
	model = strings.ToLower(strings.TrimSpace(model))
	if slash := strings.LastIndexByte(model, '/'); slash >= 0 {
		model = model[slash+1:]
	}
	if i := strings.IndexByte(model, '['); i > 0 {
		model = model[:i]
	}
	if i := strings.Index(model, "claude-"); i >= 0 {
		model = model[i+len("claude-"):]
	} else {
		return "", 0, 0, false
	}
	var numbers []int
	for _, token := range strings.Split(strings.ReplaceAll(model, ".", "-"), "-") {
		if n, err := strconv.Atoi(token); err == nil {
			if len(token) <= 2 {
				numbers = append(numbers, n)
			}
			continue
		}
		if family == "" && token != "" {
			family = token
		}
	}
	if family == "" || len(numbers) == 0 {
		return "", 0, 0, false
	}
	major = numbers[0]
	if len(numbers) > 1 {
		minor = numbers[1]
	}
	return family, major, minor, true
}

// ClaudeModelAtLeast reports whether model is in family at version major.minor or later.
func ClaudeModelAtLeast(model, family string, major, minor int) bool {
	f, ma, mi, ok := ClaudeModelVersion(model)
	if !ok || f != family {
		return false
	}
	return ma > major || (ma == major && mi >= minor)
}

// ClaudeModelIs reports whether model is exactly family major.minor, in any spelling.
func ClaudeModelIs(model, family string, major, minor int) bool {
	f, ma, mi, ok := ClaudeModelVersion(model)
	return ok && f == family && ma == major && mi == minor
}

// claudeTemplate picks the seed entry a fetched model starts from: the same
// ID, else the newest seed model of the same family.
func claudeTemplate(m AnthropicModel, seed []*ModelInfo) *ModelInfo {
	for _, s := range seed {
		if s != nil && s.ID == m.ID {
			return cloneModelInfo(s)
		}
	}
	family, _, _, ok := ClaudeModelVersion(m.ID)
	if !ok && m.Line == "" {
		return nil
	}
	if m.Line != "" {
		family = strings.ToLower(m.Line)
	}
	var best *ModelInfo
	bestMajor, bestMinor := -1, -1
	for _, s := range seed {
		if s == nil {
			continue
		}
		f, ma, mi, okS := ClaudeModelVersion(s.ID)
		if !okS || f != family {
			continue
		}
		if ma > bestMajor || (ma == bestMajor && mi > bestMinor) {
			best, bestMajor, bestMinor = s, ma, mi
		}
	}
	if best == nil {
		return nil
	}
	t := cloneModelInfo(best)
	t.Description = ""
	return t
}

// ClaudeModelsFromAPI turns /v1/models entries into the Claude model list.
// What the API states wins; the seed fills the rest. Retired models drop out.
func ClaudeModelsFromAPI(models []AnthropicModel, seed []*ModelInfo) []*ModelInfo {
	out := make([]*ModelInfo, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] || strings.EqualFold(m.Lifecycle, "retired") {
			continue
		}
		seen[id] = true
		info := claudeTemplate(m, seed)
		if info == nil {
			info = &ModelInfo{SupportedOutputModalities: []string{"text"}}
		}
		info.ID = id
		info.Object = "model"
		info.Type = "claude"
		info.OwnedBy = "anthropic"
		if m.DisplayName != "" {
			info.DisplayName = m.DisplayName
		}
		if t, err := time.Parse(time.RFC3339, m.CreatedAt); err == nil {
			info.Created = t.Unix()
		}
		if m.MaxInputTokens > 0 {
			info.ContextLength = m.MaxInputTokens
		}
		if m.MaxTokens > 0 {
			info.MaxCompletionTokens = m.MaxTokens
		}
		applyAnthropicCapabilities(info, m.Capabilities)
		out = append(out, info)
	}
	return out
}

func applyAnthropicCapabilities(info *ModelInfo, caps anthropicModelCapabilities) {
	if caps.ImageInput != nil {
		info.SupportedInputModalities = []string{"text"}
		if caps.ImageInput.Supported {
			info.SupportedInputModalities = append(info.SupportedInputModalities, "image")
		}
	}
	if caps.ServerTools != nil && caps.ServerTools.WebSearch != nil {
		web := caps.ServerTools.WebSearch.Supported
		if info.NativeCapabilities == nil {
			info.NativeCapabilities = &NativeCapabilities{}
		}
		info.NativeCapabilities.WebSearch = &web
	}
	if caps.Thinking == nil {
		return
	}
	if !caps.Thinking.Supported {
		info.Thinking = nil
		return
	}
	types := caps.Thinking.Types
	thinking := &ThinkingSupport{
		DynamicAllowed: types["adaptive"].Supported,
		ZeroAllowed:    types["disabled"].Supported || types["between_tools"].Supported,
		Levels:         anthropicEffortLevels(caps.Effort),
	}
	if types["between_tools"].Supported && !types["disabled"].Supported {
		thinking.DisableType = "between_tools"
	}
	// The API gives no budget range; manual (enabled) thinking keeps the seed's.
	if types["enabled"].Supported && info.Thinking != nil {
		thinking.Min, thinking.Max = info.Thinking.Min, info.Thinking.Max
	}
	info.Thinking = thinking
}

func anthropicEffortLevels(effort map[string]json.RawMessage) []string {
	if len(effort) == 0 {
		return nil
	}
	var support anthropicSupported
	if raw, ok := effort["supported"]; ok && json.Unmarshal(raw, &support.Supported) == nil && !support.Supported {
		return nil
	}
	var levels []string
	for _, level := range claudeEffortOrder {
		var s anthropicSupported
		if raw, ok := effort[level]; ok && json.Unmarshal(raw, &s) == nil && s.Supported {
			levels = append(levels, level)
		}
	}
	extra := make([]string, 0)
	for level, raw := range effort {
		var s anthropicSupported
		if level == "supported" || containsString(claudeEffortOrder, level) || json.Unmarshal(raw, &s) != nil || !s.Supported {
			continue
		}
		extra = append(extra, level)
	}
	sort.Strings(extra)
	return append(levels, extra...)
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

var claudeModelsRefresher struct {
	mu sync.RWMutex
	fn func(context.Context) error
}

// SetClaudeModelsRefresher registers the function that fetches Anthropic's list.
func SetClaudeModelsRefresher(fn func(context.Context) error) {
	claudeModelsRefresher.mu.Lock()
	claudeModelsRefresher.fn = fn
	claudeModelsRefresher.mu.Unlock()
}

// RefreshClaudeModels fetches Anthropic's list now. It is a no-op until the
// service registers its refresher.
func RefreshClaudeModels(ctx context.Context) error {
	claudeModelsRefresher.mu.RLock()
	fn := claudeModelsRefresher.fn
	claudeModelsRefresher.mu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

// The fetched Claude list. Empty until the first fetch or cache load; then
// GetClaudeModels serves it instead of the seed.
var claudeAPIModels struct {
	mu        sync.RWMutex
	models    []*ModelInfo
	cachePath string
}

func fetchedClaudeModels() []*ModelInfo {
	claudeAPIModels.mu.RLock()
	defer claudeAPIModels.mu.RUnlock()
	return claudeAPIModels.models
}

// claudeLookupModels is the fetched list, then seed entries it lacks, so a
// request for an older ID still finds its capabilities.
func claudeLookupModels() []*ModelInfo {
	fetched := fetchedClaudeModels()
	seed := getModels().Claude
	if len(fetched) == 0 {
		return seed
	}
	have := make(map[string]bool, len(fetched))
	out := make([]*ModelInfo, 0, len(fetched)+len(seed))
	for _, m := range fetched {
		have[m.ID] = true
		out = append(out, m)
	}
	for _, m := range seed {
		if m != nil && !have[m.ID] {
			out = append(out, m)
		}
	}
	return out
}

// SetClaudeModelsCachePath names the file that keeps the last good /v1/models
// answer and loads it, so a restart with Anthropic unreachable keeps the same models.
func SetClaudeModelsCachePath(path string) {
	claudeAPIModels.mu.Lock()
	claudeAPIModels.cachePath = path
	claudeAPIModels.mu.Unlock()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Warnf("claude models: cache unreadable, using the seed: %v", err)
		}
		return
	}
	var models []AnthropicModel
	if err := json.Unmarshal(data, &models); err != nil {
		log.Warnf("claude models: cache %s rejected, using the seed: %v", path, err)
		return
	}
	list := ClaudeModelsFromAPI(models, getModels().Claude)
	if len(list) == 0 {
		return
	}
	storeClaudeModels(list)
	log.Infof("claude models: loaded %d from cache %s", len(list), path)
}

// SetClaudeModelsFromAPI stores a fetched list, writes the cache and
// re-registers the Claude accounts' models when the list changed. An empty
// list is rejected so a bad answer never empties the routes.
func SetClaudeModelsFromAPI(models []AnthropicModel) (changed bool, count int, err error) {
	list := ClaudeModelsFromAPI(models, getModels().Claude)
	if len(list) == 0 {
		return false, 0, fmt.Errorf("no usable models in the answer")
	}
	if !storeClaudeModels(list) {
		return false, len(list), nil
	}
	claudeAPIModels.mu.RLock()
	path := claudeAPIModels.cachePath
	claudeAPIModels.mu.RUnlock()
	if path != "" {
		if errWrite := writeClaudeModelsCache(path, models); errWrite != nil {
			log.Warnf("claude models: cache not written: %v", errWrite)
		}
	}
	return true, len(list), nil
}

func storeClaudeModels(list []*ModelInfo) bool {
	claudeAPIModels.mu.Lock()
	changed := modelSectionChanged(claudeAPIModels.models, list)
	if changed {
		claudeAPIModels.models = list
	}
	claudeAPIModels.mu.Unlock()
	if changed {
		notifyModelRefresh([]string{"claude"})
	}
	return changed
}

func writeClaudeModelsCache(path string, models []AnthropicModel) error {
	data, err := json.Marshal(models)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
