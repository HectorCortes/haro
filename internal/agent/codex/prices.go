package codex

import "github.com/HectorCortes/haro/internal/agent"

// longRequest is the input tokens over which one request costs twice the input
// and 1.5 times the output. Haro only has the total of an attempt, so it uses
// the standard price and marks the cost of a larger one as incomplete.
const longRequest = 272_000

// price has the rates of a model. write is 0 for one without a price of its own
// to write in the cache, which then costs as the input.
func price(input, read, write, output float64) agent.Price {
	p := agent.Price{Input: input, CacheRead: read, Output: output, LongRequest: longRequest}
	if write > 0 {
		p.CacheWrite = &write
	}
	return p
}

// prices is the built-in list, in USD per million tokens, standard tier, checked
// on 2026-12-29 in https://developers.openai.com/api/docs/pricing.
//
// It is only an estimate: Codex reports no cost.
var prices = map[string]agent.Price{
	"gpt-5.6-sol":   price(5.00, 0.50, 6.25, 30.00),
	"gpt-5.6-terra": price(2.00, 0.20, 2.50, 12.00),
	"gpt-5.6-luna":  price(0.20, 0.02, 0.25, 1.20),
	"gpt-5.5":       price(5.00, 0.50, 0, 30.00),
	"gpt-5.4":       price(2.50, 0.25, 0, 15.00),
	// It lists no price for long requests.
	"gpt-5.4-mini":  {Input: 0.75, CacheRead: 0.075, Output: 4.50},
	"gpt-6.3-astra": price(8.00, 0.40, 10.00, 40.00),
	"gpt-6.2-astra": price(8.00, 0.40, 10.00, 40.00),
	"gpt-6-astra":   price(10.00, 1.00, 12.50, 50.00),
	"gpt-6.2-sol":   price(2.00, 0.10, 2.50, 10.00),
	"gpt-6.1-sol":   price(2.00, 0.10, 2.50, 10.00),
	"gpt-6-sol":     price(2.00, 0.20, 2.50, 10.00),
	"gpt-6.1-terra": price(1.00, 0.05, 1.25, 5.00),
	"gpt-6-luna":    price(0.10, 0.01, 0.125, 0.50),
}

// Price implements agent.Pricer. A project override wins over the built-in
// table. No ending is removed from a model name.
func (Adapter) Price(model string, overrides map[string]agent.Price) (agent.Price, bool) {
	table, known := prices[model]
	if p, ok := overrides[model]; ok && model != "" {
		p.LongRequest = table.LongRequest
		return p, true
	}
	return table, known
}
