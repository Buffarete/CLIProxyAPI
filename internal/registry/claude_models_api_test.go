package registry

import "testing"

func TestClaudeModelVersion(t *testing.T) {
	cases := []struct {
		id     string
		family string
		major  int
		minor  int
		ok     bool
	}{
		{"claude-opus-5-6", "opus", 5, 6, true},
		{"claude-opus-5-6[1m]", "opus", 5, 6, true},
		{"claude-opus-5", "opus", 5, 0, true},
		{"claude-sonnet-5-5-20261001", "sonnet", 5, 5, true},
		{"claude-opus-4-20250514", "opus", 4, 0, true},
		{"claude-3-7-sonnet-20250219", "sonnet", 3, 7, true},
		{"claude-haiku-5.5", "haiku", 5, 5, true},
		{"route/claude-opus-5-6", "opus", 5, 6, true},
		{"gpt-5", "", 0, 0, false},
		{"claude-nova", "", 0, 0, false},
	}
	for _, c := range cases {
		family, major, minor, ok := ClaudeModelVersion(c.id)
		if family != c.family || major != c.major || minor != c.minor || ok != c.ok {
			t.Errorf("%s: got %s %d.%d %v", c.id, family, major, minor, ok)
		}
	}
	if !ClaudeModelAtLeast("claude-opus-5-6", "opus", 5, 5) || ClaudeModelAtLeast("claude-opus-5", "opus", 5, 5) {
		t.Error("ClaudeModelAtLeast")
	}
}

// Trimmed from a real /v1/models answer (2026-12-21).
const anthropicModelsFixture = `{"data":[
{"type":"model","id":"claude-sonnet-5-6","display_name":"Claude Sonnet 5.6","created_at":"2026-12-21T00:00:00Z","line":"sonnet","max_input_tokens":1000000,"max_tokens":128000,"capabilities":{"effort":{"supported":true,"low":{"supported":true},"medium":{"supported":true},"high":{"supported":true},"xhigh":{"supported":true},"max":{"supported":true}},"image_input":{"supported":true},"server_tools":{"supported":true,"web_search":{"supported":true}},"thinking":{"supported":true,"types":{"enabled":{"supported":false},"adaptive":{"supported":true},"disabled":{"supported":false},"between_tools":{"supported":false}}}},"lifecycle":"active"},
{"type":"model","id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5","created_at":"2026-09-28T00:00:00Z","line":"sonnet","max_input_tokens":1000000,"max_tokens":128000,"capabilities":{"effort":{"supported":true,"low":{"supported":true},"max":{"supported":true}},"thinking":{"supported":true,"types":{"adaptive":{"supported":true},"between_tools":{"supported":true}}}},"lifecycle":"active"},
{"type":"model","id":"claude-opus-4-6","line":"opus","capabilities":{"thinking":{"supported":true,"types":{"enabled":{"supported":true},"adaptive":{"supported":true},"disabled":{"supported":true}}}},"lifecycle":"active"},
{"type":"model","id":"claude-nova-1","display_name":"Claude Nova 1","line":"nova","max_input_tokens":200000,"max_tokens":64000,"capabilities":{},"lifecycle":"active"},
{"type":"model","id":"claude-3-opus-20240229","lifecycle":"retired"}
],"has_more":false,"last_id":"claude-3-opus-20240229"}`

func TestClaudeModelsFromAPI(t *testing.T) {
	page, err := ParseAnthropicModelsPage([]byte(anthropicModelsFixture))
	if err != nil {
		t.Fatal(err)
	}
	seed := []*ModelInfo{
		{ID: "claude-sonnet-5-5", Description: "seed sonnet", Thinking: &ThinkingSupport{ZeroAllowed: true}},
		{ID: "claude-opus-4-6", Thinking: &ThinkingSupport{Min: 1024, Max: 128000}},
	}
	got := ClaudeModelsFromAPI(page.Data, seed)
	byID := map[string]*ModelInfo{}
	for _, m := range got {
		byID[m.ID] = m
	}
	if len(got) != 4 || byID["claude-3-opus-20240229"] != nil {
		t.Fatalf("want 4 models without the retired one, got %d", len(got))
	}

	s56 := byID["claude-sonnet-5-6"]
	if s56.DisplayName != "Claude Sonnet 5.6" || s56.ContextLength != 1000000 || s56.MaxCompletionTokens != 128000 || s56.Type != "claude" {
		t.Errorf("sonnet 5.6 fields: %+v", s56)
	}
	if s56.Description != "" {
		t.Errorf("sonnet 5.6 must not take another model's description: %q", s56.Description)
	}
	if th := s56.Thinking; th == nil || th.ZeroAllowed || !th.DynamicAllowed || th.DisableType != "" || len(th.Levels) != 5 || th.Levels[3] != "xhigh" {
		t.Errorf("sonnet 5.6 thinking: %+v", s56.Thinking)
	}
	if s56.NativeCapabilities == nil || s56.NativeCapabilities.WebSearch == nil || !*s56.NativeCapabilities.WebSearch {
		t.Error("sonnet 5.6 web search")
	}

	s55 := byID["claude-sonnet-5-5"]
	if s55.Description != "seed sonnet" || s55.Thinking.DisableType != "between_tools" || !s55.Thinking.ZeroAllowed {
		t.Errorf("sonnet 5.5: %+v %+v", s55, s55.Thinking)
	}
	if th := byID["claude-opus-4-6"].Thinking; th.Min != 1024 || th.Max != 128000 || !th.ZeroAllowed {
		t.Errorf("opus 4.6 keeps the seed budget range: %+v", th)
	}
	if nova := byID["claude-nova-1"]; nova.ContextLength != 200000 || nova.Thinking != nil {
		t.Errorf("unknown family: %+v", nova)
	}
}
