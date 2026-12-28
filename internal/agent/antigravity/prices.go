package antigravity

import (
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// prices is the built-in list, in USD per million tokens, standard tier,
// global, checked on 2026-12-28. Sources:
// https://aistudio.google.com/docs/pricing and
// https://cloud.google.com/gemini-enterprise-agent-platform/generative-ai/pricing,
// and https://platform.claude.com/docs/en/about-claude/pricing for Claude.
//
// This is only an estimate: Antigravity reports no cost, and the calculation
// was compared with real use only for gemini-helium.
//
// The table leaves out gemini-3.1-pro-preview, because a request over 200,000
// tokens costs more and Haro only has the total of the attempt, and
// gemini-pro-orchestrator, because it mixes models. Their cost stays unknown.
//
// The flash rows are the prices from 2027-01-01; until then they are half of
// that.
var prices = map[string]agent.Price{
	"gemini-helium":     {Input: 1.50, Output: 7.50, CacheRead: 0.075},
	"gemini-4-hydrogen": {Input: 1.50, Output: 7.50, CacheRead: 0.075},
	"gemini-4-neon":     {Input: 3.00, Output: 15.00, CacheRead: 0.15},
	"gemini-4-carbon":   {Input: 4.00, Output: 20.00, CacheRead: 0.20},
	"gemini-4-argon":    {Input: 4.00, Output: 20.00, CacheRead: 0.20},
	"claude-opus-5-5":   {Input: 4.00, Output: 20.00, CacheRead: 0.20},
	"claude-sonnet-5-5": {Input: 2.00, Output: 10.00, CacheRead: 0.10},
	"gemini-3.8-flash":  {Input: 1.50, Output: 7.50, CacheRead: 0.15},
	"gemini-3.7-flash":  {Input: 1.50, Output: 7.50, CacheRead: 0.15},
	"gemini-3.6-flash":  {Input: 1.50, Output: 7.50, CacheRead: 0.15},
}

// effortSuffixes are the endings of a model id that only choose the effort;
// they do not change the price.
var effortSuffixes = []string{"-low", "-medium", "-high", "-xhigh", "-max"}

func baseModel(model string) string {
	for _, suffix := range effortSuffixes {
		if strings.HasSuffix(model, suffix) {
			return strings.TrimSuffix(model, suffix)
		}
	}
	return ""
}

// Price implements agent.Pricer. An exact id wins over its base id, and a
// project override wins over the built-in table.
func (Adapter) Price(model string, overrides map[string]agent.Price) (agent.Price, bool) {
	if model == "" {
		return agent.Price{}, false
	}
	base := baseModel(model)
	if p, ok := overrides[model]; ok {
		return p, true
	}
	if p, ok := overrides[base]; ok && base != "" {
		return p, true
	}
	if p, ok := prices[model]; ok {
		return p, true
	}
	if p, ok := prices[base]; ok && base != "" {
		return p, true
	}
	return agent.Price{}, false
}
