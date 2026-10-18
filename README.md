# kalshi-goldmine

Research and tooling for an automated Kalshi trading bot that uses real-time X signal
through the xAI Grok API. The full research report (10-agent survey of the Kalshi API,
Grok API, market opportunities, strategy, risk, legal, and architecture) lives in the
Claude doc linked from the session; this repo holds the Go scanner it describes.

## What is here

```
cmd/xscan/            CLI: market explorer, Grok scanner, X stream, fee calculator
internal/kalshi/      Trade API v2 client (REST + WebSocket), RSA-PSS / Ed25519 signing
internal/xai/         xAI Responses API client with x_search / web_search tools
internal/signal/      strict JSON schema, classifier prompt, Signal record
internal/scanner/     per-topic scheduler, market anchoring, dedupe, cost meter
internal/xstream/     X API v2 filtered stream (push detection path)
internal/fees/        Kalshi fee formula, fee-adjusted edge, Kelly sizing
config/               watchlist.example.json
```

Verified live on 2026-10-18: the Kalshi client parses the current fixed-point
(`*_dollars`, `*_fp`) payloads, the orderbook (bids only, both sides), trades,
candlesticks, series fee metadata, and exchange status. The signer is unit-tested
against `rsa.VerifyPSS` and `ed25519.Verify`. The xAI request shape follows
docs.x.ai (Responses API, `x_search` tool, strict `json_schema` output); a live call
needs `XAI_API_KEY` and was not exercised in this session. The X stream connector
follows the public v2 docs and needs `X_BEARER_TOKEN`.

## Build

```
brew install go            # Go 1.23+
go build -o bin/xscan ./cmd/xscan
go test ./...
```

## Commands

```
bin/xscan markets -series KXTRUMPSAY             # open markets in a series (combos excluded)
bin/xscan markets -q "senate" -limit 30          # substring search on titles
bin/xscan market  KXTRUMPSAY-26OCT19-ZACH        # rules, fee type, book, last trades
bin/xscan edge    -price 0.42 -p 0.55 -bankroll 10000 -kelly 0.1
bin/xscan scan    -dry-run -series KXTRUMPSAY -q "Has Trump said the target word?" -handles Acyn,atrupar
bin/xscan scan    -series CONTROLS -contains Democrat -q "Any new race calls?" -handles DecisionDeskHQ,AP_Politics
bin/xscan watch   -config config/watchlist.example.json -out signals.jsonl
bin/xscan stream  -rules "from:DecisionDeskHQ,from:AP_Politics" -judge -series CONTROLS
bin/xscan balance -demo                          # authenticated smoke test
```

Environment: `XAI_API_KEY` (console.x.ai), `X_BEARER_TOKEN` (developer.x.com, pay-per-use),
`KALSHI_API_KEY_ID` + `KALSHI_PRIVATE_KEY_PATH` (PEM; RSA PKCS#1 or Ed25519 PKCS#8),
optional `KALSHI_BASE_URL`.

## How a scan works

1. Resolve the market: an explicit ticker, or the most active open market in a series.
2. Build the prompt from the market title, `rules_primary` / `rules_secondary`, the live
   bid/ask as the prior, the settlement source URLs, and the topic question.
3. Call `POST /v1/responses` with `x_search` (allowed handles, today's date window) and
   optionally `web_search` on the settlement domains; `max_turns` caps cost.
4. Parse the strict JSON (`p_new`, `confidence`, `evidence_quality`, `is_rumor`,
   `already_priced`, cited posts), clamp, dedupe posts across scans.
5. Compute the fee-adjusted edge for YES and NO at the current asks and emit a JSON line.

Every signal records latency and an estimated dollar cost from `usage` so you can meter
spend; `hourly_budget_usd` in the config stops the loop when exceeded.

## Cost warning

`x_search` bills $5 per 1,000 posts fetched plus tokens, roughly $0.10 to $0.25 per
call. Twenty topics every minute is five figures a month. Use long intervals in
`watch`, and use `stream -judge` (X filtered stream triggers a Grok judgment only when
a watched account posts) as the production pattern.

## Not yet built

Order execution with risk gates, the two-stage classifier (fast model + reasoning
judge), SQLite persistence, Prometheus metrics, Telegram alerts, and the replay
harness. The report's architecture and roadmap sections lay these out.
