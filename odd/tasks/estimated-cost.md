# Estimated cost for Antigravity CLI

Objective: show an estimated cost for the work done with Antigravity CLI (`agy`), which reports tokens but no cost, without changing what Claude Code and OpenCode report or the output of executions that do not use Antigravity.

## Decisions

- The cost of an Antigravity attempt is its tokens multiplied by the list price of its model, in USD per million tokens: input (which does not include cached input), output (which includes thinking) and cache read. Cache write is not priced because Antigravity does not report it.
- `cost_usd` means the known total everywhere: usage views, attempt views (`haro step output` and report history), and `haro report`. `estimated_cost_usd` sits beside it with the estimated part, also in totals that mix reported and estimated costs; the rest of `cost_usd` was reported by the CLIs.
- A model without a known price has no cost: it stays unknown, never `0`. `incomplete.cost` marks it.
- Haro includes a price table checked on 2026-12-28, standard tier, global. A project can add a model or change a price in `prices` in `.haro/config.yaml`, with all three rates, without a new version of Haro. Exact ids win over base ids (the id without the effort ending), and project entries win over the built-in table. Missing, negative, non-finite or unknown settings are rejected at load.
- The estimate is calculated once, when the attempt ends or when its usage is recovered, with the prices in effect then, and is stored in the existing usage JSON. Changing a price later does not alter past executions. State stays version 8: no DDL, no new package and no price snapshot file. The small limit is accepted: if Haro dies during an attempt and the project changes a price before the next command recovers its usage, that recovered attempt uses the later price.
- Past Antigravity attempts are not backfilled; a missing estimate stays unknown. A project without `prices` keeps the same configuration and works with v0.3.0. A project that uses `prices` needs the newer Haro.
- The built-in table covers the official catalogue checked on 2026-12-28, including models that need a paid plan; it never says Antigravity offers only two models (`agy models` lists only what an account can use, and the free plan has two). `gemini-3.1-pro-preview` (a request over 200,000 tokens costs more and Haro only has the attempt total) and `gemini-pro-orchestrator` (it mixes models) stay unknown on purpose. The flash rows use their prices from 2027-01-01; until then they are half of the table.
- If Antigravity does not report which model answered, Haro uses the requested model; without one, the cost is unknown.
- An execution that used no Pricer harness keeps emitting numeric `cost_usd` (including `0`) in the report. An all-unknown Antigravity execution omits `cost_usd` and `estimated_cost_usd`.

## Prices and sources

Checked on 2026-12-28, USD per million tokens, paid standard tier, global:

- `gemini-helium`, `gemini-4-hydrogen`: 1.50 input, 7.50 output, 0.075 cached input. Source: https://aistudio.google.com/docs/pricing
- `gemini-4-neon`: 3.00, 15.00, 0.15; `gemini-4-carbon`, `gemini-4-argon`: 4.00, 20.00, 0.20. Source: https://cloud.google.com/gemini-enterprise-agent-platform/generative-ai/pricing
- `claude-opus-5-5`: 4.00, 20.00, 0.20; `claude-sonnet-5-5`: 2.00, 10.00, 0.10. Source: https://platform.claude.com/docs/en/about-claude/pricing
- `gemini-3.8-flash`, `gemini-3.7-flash`, `gemini-3.6-flash`: 1.50, 7.50, 0.15 from 2027-01-01; half until then.
- Effort endings ignored for the price: `-low`, `-medium`, `-high`, `-xhigh`, `-max`.

The calculation was compared with real use only for `gemini-helium` (two runs against the part of the weekly quota they used). How Antigravity reports tokens and model ids for models that need a paid plan was not tried. With the free quota the user pays nothing; the figure is what the work would cost at list price. From 2027-01-12 Google charges cache writes for Gemini models, including `gemini-helium`, at 1.25 times the input price, and Claude models charge them already; Antigravity does not report those tokens, so the estimate can be lower than the real cost.

## What changed

- `internal/agent/agent.go`: `Price` with YAML decoding that requires all three rates, `Price.Cost`, the optional `Pricer` interface and `Usage.EstimatedCostUSD`.
- `internal/agent/antigravity/prices.go`: built-in table with checked date, sources and reasons for the unpriced models; `(Adapter) Price` resolution.
- `internal/config/config.go`: `Config.Prices` and finite/non-negative validation; config version remains 1.
- `internal/store/store.go`: additive `Usage.EstimatedCostUSD`; state version remains 8.
- `internal/engine/usage.go`: estimated fields in usage views and aggregation, estimation once in `used` (a session method), cost rules in `attemptUsage`, one cost helper shared with attempt views.
- `internal/engine/run.go`: `AttemptView` known total and estimated part through `newAttemptView`.
- `internal/engine/close.go`: report total and estimated part from history attempts, preserving numeric `0` for executions without Antigravity and omitting an all-unknown Antigravity total.
- `internal/project/template/config.yaml`: commented `prices` example.
- Documents: `README.md`, `internal/project/guide.md`, `docs/product/first-version.md`. The v0.3.0 release notes are unchanged.
- Production code added roughly 236 net lines (about 262 added across the Go files plus `prices.go`), and 10 lines in the config template.

## Evidence

- Unit tests in `internal/config/config_test.go` check valid, zero and overridden prices and rejection of missing rates, negative or non-finite values and unknown fields.
- Unit tests in `internal/agent/antigravity/antigravity_test.go` check every built-in model with all five effort endings, override precedence, the two unpriced models and unknown ids, zero price, and `Price.Cost` requiring the three priced kinds.
- End-to-end tests in `e2e/antigravity_test.go` and `e2e/usage_test.go` exercise the real parser, store, engine and CLI output: full flow, mixed Antigravity and Claude totals, step usage, command approval continuation (both attempts, no double count), cancellation/timeout/interrupt (estimate with incomplete cost), project price overrides fixed per attempt, unpriced model, requested-model fallback and missing model, crash recovery with a price change before recovery (later changes do not alter the recovered attempt), and a stored record without `estimated_cost_usd` staying unknown.
- Existing non-Antigravity usage tests assert `estimated_cost_usd` is absent and report cost values stay the same; Claude and OpenCode parser tests are unchanged.
- The first verification found that an empty price entry (`gemini-helium:` or `gemini-helium: null`) was accepted as a price of zero because yaml.v3 does not call `UnmarshalYAML` for null. `Prices.UnmarshalYAML` now rejects a null or empty entry when loading the configuration, naming the model; tests cover both, an empty mapping, and `prices:` without entries matching no `prices`.
- A real review with `gemini-helium-low` used 47634 input, 3105 output and 104267 cached input tokens: 0.103 USD with this table, while the weekly quota went from 7% to 3%. The two earlier runs gave a weekly quota of about 2.50 USD, so 0.103 USD is about 4% of it.
- No real `agy` was run while implementing, per the task. Checks: `go test ./...`, `go vet ./...`, `golangci-lint run ./...` (0 issues).
