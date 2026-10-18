// xscan: Kalshi market explorer + Grok-powered X/web scanner.
//
//	xscan markets  -series KXTRUMPSAY            list open markets
//	xscan market   KXTRUMPSAY-26OCT19-ZACH       market, rules, book, last trades
//	xscan scan     -q "..." -market TICKER ...   one Grok x_search/web_search judgment
//	xscan watch    -config config/watchlist.json loop over topics, emit JSONL signals
//	xscan stream   -rules "from:AP,from:Reuters" X API v2 filtered stream (push detection)
//	xscan edge     -price 0.42 -p 0.55           fee-aware edge / Kelly calculator
//	xscan balance  [-demo]                       authenticated smoke test
//
// Env: XAI_API_KEY, X_BEARER_TOKEN, KALSHI_API_KEY_ID, KALSHI_PRIVATE_KEY_PATH
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"kalshigoldmine/internal/fees"
	"kalshigoldmine/internal/kalshi"
	"kalshigoldmine/internal/scanner"
	sig "kalshigoldmine/internal/signal"
	"kalshigoldmine/internal/xai"
	"kalshigoldmine/internal/xstream"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "markets":
		err = cmdMarkets(ctx, os.Args[2:])
	case "market":
		err = cmdMarket(ctx, os.Args[2:])
	case "scan":
		err = cmdScan(ctx, os.Args[2:])
	case "watch":
		err = cmdWatch(ctx, os.Args[2:])
	case "stream":
		err = cmdStream(ctx, os.Args[2:])
	case "edge":
		err = cmdEdge(os.Args[2:])
	case "balance":
		err = cmdBalance(ctx, os.Args[2:])
	case "-h", "--help", "help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `xscan — Kalshi × Grok scanner

  markets  -series S | -event E | -q text   list open markets (combos excluded)
  market   TICKER                           rules, orderbook, recent trades
  scan     -q "question" [-market T|-series S] [-handles a,b] [-domains d]  one Grok judgment
  watch    -config FILE [-out signals.jsonl] [-once]                       loop topics
  stream   -rules "from:AP,from:Reuters" [-judge -series S]                X v2 filtered stream
  edge     -price P -p Q [-side yes|no] [-bankroll B] [-kelly 0.1]         fee math
  balance  [-demo]                                                         auth smoke test

env: XAI_API_KEY  X_BEARER_TOKEN  KALSHI_API_KEY_ID  KALSHI_PRIVATE_KEY_PATH
`)
}

func kalshiClient(demo bool, withAuth bool) (*kalshi.Client, error) {
	base := kalshi.ProdBaseURL
	if demo {
		base = kalshi.DemoBaseURL
	}
	if v := os.Getenv("KALSHI_BASE_URL"); v != "" {
		base = v
	}
	var opts []kalshi.Option
	if withAuth {
		id, path := os.Getenv("KALSHI_API_KEY_ID"), os.Getenv("KALSHI_PRIVATE_KEY_PATH")
		if id == "" || path == "" {
			return nil, fmt.Errorf("set KALSHI_API_KEY_ID and KALSHI_PRIVATE_KEY_PATH")
		}
		s, err := kalshi.LoadSigner(id, path)
		if err != nil {
			return nil, err
		}
		opts = append(opts, kalshi.WithSigner(s))
	}
	return kalshi.New(base, opts...), nil
}

func xaiClient() (*xai.Client, error) {
	key := os.Getenv("XAI_API_KEY")
	if key == "" {
		return nil, fmt.Errorf("set XAI_API_KEY (console.x.ai)")
	}
	return xai.New(key), nil
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ---- markets ----

func cmdMarkets(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("markets", flag.ExitOnError)
	series := fs.String("series", "", "series ticker, e.g. KXTRUMPSAY")
	event := fs.String("event", "", "event ticker")
	q := fs.String("q", "", "case-insensitive substring of title")
	status := fs.String("status", "open", "unopened|open|paused|closed|settled")
	limit := fs.Int("limit", 50, "max rows to print")
	pages := fs.Int("pages", 3, "max API pages (200 per page)")
	asJSON := fs.Bool("json", false, "print JSON")
	demo := fs.Bool("demo", false, "use demo environment")
	fs.Parse(args)

	c, err := kalshiClient(*demo, false)
	if err != nil {
		return err
	}
	ms, err := c.AllMarkets(ctx, kalshi.MarketsQuery{SeriesTicker: *series, EventTicker: *event, Status: *status, Limit: 200, ExcludeMVE: true}, *pages)
	if err != nil {
		return err
	}
	var rows []kalshi.Market
	for _, m := range ms {
		if *q != "" && !strings.Contains(strings.ToLower(m.Title+" "+m.YesSubTitle), strings.ToLower(*q)) {
			continue
		}
		rows = append(rows, m)
		if len(rows) >= *limit {
			break
		}
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(rows)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "TICKER\tBID\tASK\tLAST\tVOL24H\tOI\tCLOSE\tTITLE")
	for _, m := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%.0f\t%.0f\t%s\t%s\n", m.Ticker, m.YesBid, m.YesAsk, m.LastPrice,
			m.Volume24h.Float(), m.OpenInterest.Float(), m.CloseTime.Format("01-02 15:04Z"), trunc(m.Title+" · "+m.YesSubTitle, 70))
	}
	tw.Flush()
	fmt.Fprintf(os.Stderr, "%d markets (%d fetched)\n", len(rows), len(ms))
	return nil
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// ---- market ----

func cmdMarket(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("market", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	demo := fs.Bool("demo", false, "use demo environment")
	fs.Parse(args)
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: xscan market TICKER")
	}
	ticker := fs.Arg(0)
	c, err := kalshiClient(*demo, false)
	if err != nil {
		return err
	}
	m, err := c.Market(ctx, ticker)
	if err != nil {
		return err
	}
	book, _ := c.Orderbook(ctx, ticker, 5)
	trades, _, _ := c.Trades(ctx, ticker, 5, "")
	ser, _ := c.Series(ctx, strings.SplitN(ticker, "-", 2)[0])
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"market": m, "orderbook": book, "trades": trades, "series": ser})
	}
	fmt.Printf("%s\n%s\n", m.Ticker, m.Title)
	if m.YesSubTitle != "" {
		fmt.Printf("yes: %s\n", m.YesSubTitle)
	}
	fmt.Printf("status=%s  bid=%s ask=%s last=%s  vol24h=%.0f oi=%.0f  closes=%s\n", m.Status, m.YesBid, m.YesAsk, m.LastPrice,
		m.Volume24h.Float(), m.OpenInterest.Float(), m.CloseTime.Format(time.RFC3339))
	fmt.Printf("fee_type=%s x%.2f  settlement: ", ser.FeeType, ser.FeeMultiplier)
	for _, s := range ser.SettlementSources {
		fmt.Printf("%s %s; ", s.Name, s.URL)
	}
	fmt.Println()
	fmt.Printf("\nRULES: %s\n", m.RulesPrimary)
	if m.RulesSecondary != "" {
		fmt.Printf("%s\n", trunc(m.RulesSecondary, 600))
	}
	bb, bs := book.BestYesBid()
	ba, as := book.BestYesAsk()
	fmt.Printf("\nBOOK  best YES bid %.4f x %.0f   best YES ask %.4f x %.0f  (NO bids: %d levels, YES bids: %d levels)\n", bb, bs, ba, as, len(book.No), len(book.Yes))
	fmt.Println("\nLAST TRADES")
	for _, t := range trades {
		fmt.Printf("  %s  yes=%s  count=%s  taker=%s\n", t.CreatedTime.Format("15:04:05"), t.YesPrice, t.Count, t.TakerSide)
	}
	return nil
}

// ---- scan ----

func cmdScan(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("scan", flag.ExitOnError)
	q := fs.String("q", "", "question to answer (required)")
	market := fs.String("market", "", "market ticker to anchor on")
	series := fs.String("series", "", "series ticker (picks the most active open market)")
	contains := fs.String("contains", "", "narrow series pick by title substring")
	handles := fs.String("handles", "", "comma-separated allowed X handles (≤20)")
	excluded := fs.String("exclude", "", "comma-separated excluded X handles")
	domains := fs.String("domains", "", "comma-separated web_search domains")
	window := fs.Int("window", 30, "lookback window in minutes")
	model := fs.String("model", xai.DefaultModel, "xAI model")
	turns := fs.Int("max-turns", 2, "max tool turns")
	images := fs.Bool("images", false, "enable image understanding")
	dry := fs.Bool("dry-run", false, "print the request and exit without calling xAI")
	asJSON := fs.Bool("json", false, "print only the JSON signal")
	fs.Parse(args)
	if *q == "" {
		return fmt.Errorf("-q is required")
	}
	kc, err := kalshiClient(false, false)
	if err != nil {
		return err
	}
	cfg := scanner.Config{Model: *model, MaxTurns: *turns, WindowMinutes: *window}
	t := scanner.Topic{ID: "cli", MarketTicker: *market, SeriesTicker: *series, TitleContains: *contains, Query: *q,
		Handles: splitCSV(*handles), ExcludedHandles: splitCSV(*excluded), WebDomains: splitCSV(*domains), WindowMinutes: *window, Images: *images}
	if *dry {
		sc := scanner.New(cfg, kc, nil)
		m, err := sc.ResolveMarket(ctx, t)
		if err != nil {
			return err
		}
		req := sc.BuildRequest(t, m, nil, time.Now())
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(req)
	}
	xc, err := xaiClient()
	if err != nil {
		return err
	}
	sc := scanner.New(cfg, kc, xc)
	s, err := sc.ScanOnce(ctx, t)
	if err != nil && s == nil {
		return err
	}
	return printSignal(s, *asJSON)
}

func printSignal(s *sig.Signal, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(s)
	}
	fmt.Printf("signal %s  topic=%s  model=%s  %dms  $%.4f\n", s.ID, s.Topic, s.Model, s.LatencyMS, s.CostUSD)
	if s.Market.Ticker != "" {
		fmt.Printf("market %s  bid=%.2f ask=%.2f  %s\n", s.Market.Ticker, s.Market.YesBid, s.Market.YesAsk, s.Market.Title)
	}
	fmt.Printf("relevant=%v event=%v dir=%s p_new=%.3f conf=%.2f quality=%d rumor=%v priced=%v %s\n",
		s.Relevant, s.EventDetected, s.Direction, s.PNew, s.Confidence, s.EvidenceQuality, s.IsRumor, s.AlreadyPriced, s.TimeSensitivity)
	if s.Market.Ticker != "" {
		fmt.Printf("edge: YES %+.3f  NO %+.3f  tradable=%v  new_posts=%d\n", s.EdgeYes, s.EdgeNo, s.Tradable, s.NewPosts)
	}
	fmt.Printf("summary: %s\n", s.Summary)
	for _, p := range s.Posts {
		fmt.Printf("  [%s] @%s %s — %s\n", p.Supports, p.Handle, p.PostedAt, trunc(strings.ReplaceAll(p.Text, "\n", " "), 140))
		fmt.Printf("      %s\n", p.URL)
	}
	if len(s.ToolCalls) > 0 {
		fmt.Printf("tools: %s\n", strings.Join(s.ToolCalls, ", "))
	}
	return nil
}

// ---- watch ----

func cmdWatch(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	cfgPath := fs.String("config", "config/watchlist.json", "watchlist JSON")
	out := fs.String("out", "", "append JSONL signals to this file")
	once := fs.Bool("once", false, "run every topic once and exit")
	fs.Parse(args)

	cfg, err := scanner.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	kc := kalshi.New(cfg.KalshiBaseURL)
	xc, err := xaiClient()
	if err != nil {
		return err
	}
	sc := scanner.New(cfg, kc, xc)

	var f *os.File
	if *out != "" {
		if f, err = os.OpenFile(*out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err != nil {
			return err
		}
		defer f.Close()
	}
	emit := func(s *sig.Signal) {
		b, _ := json.Marshal(s)
		fmt.Println(string(b))
		if f != nil {
			f.Write(append(b, '\n'))
		}
	}
	if *once {
		for _, t := range cfg.Topics {
			if t.Disabled {
				continue
			}
			s, err := sc.ScanOnce(ctx, t)
			if err != nil {
				fmt.Fprintf(os.Stderr, "topic=%s: %v\n", t.ID, err)
			}
			if s != nil {
				emit(s)
			}
		}
		fmt.Fprintf(os.Stderr, "spent $%.4f\n", sc.SpentUSD())
		return nil
	}
	ch := make(chan *sig.Signal, 16)
	go sc.Run(ctx, ch)
	for s := range ch {
		emit(s)
	}
	fmt.Fprintf(os.Stderr, "stopped; spent $%.4f this hour\n", sc.SpentUSD())
	return nil
}

// ---- stream ----

func cmdStream(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("stream", flag.ExitOnError)
	rules := fs.String("rules", "", "comma-separated rule values, e.g. \"from:AP,from:Reuters\" (replaces existing rules)")
	keep := fs.Bool("keep-rules", false, "do not touch existing rules")
	judge := fs.Bool("judge", false, "run a Grok judgment for every post (needs XAI_API_KEY)")
	series := fs.String("series", "", "series to anchor judgments on")
	market := fs.String("market", "", "market ticker to anchor judgments on")
	fs.Parse(args)

	tok := os.Getenv("X_BEARER_TOKEN")
	if tok == "" {
		return fmt.Errorf("set X_BEARER_TOKEN (X API v2 app bearer token)")
	}
	xs := xstream.New(tok)
	if !*keep {
		var rs []xstream.Rule
		for i, v := range splitCSV(*rules) {
			rs = append(rs, xstream.Rule{Value: v, Tag: fmt.Sprintf("r%d", i+1)})
		}
		if len(rs) == 0 {
			return fmt.Errorf("provide -rules or -keep-rules")
		}
		if err := xs.ReplaceRules(ctx, rs); err != nil {
			return err
		}
	}
	var sc *scanner.Scanner
	if *judge {
		kc, err := kalshiClient(false, false)
		if err != nil {
			return err
		}
		xc, err := xaiClient()
		if err != nil {
			return err
		}
		sc = scanner.New(scanner.Config{WindowMinutes: 15, MaxTurns: 1}, kc, xc)
	}
	fmt.Fprintln(os.Stderr, "streaming… (ctrl-c to stop)")
	return xs.Stream(ctx, func(p xstream.Post) error {
		b, _ := json.Marshal(p)
		fmt.Println(string(b))
		if sc != nil {
			t := scanner.Topic{ID: "stream:" + p.Username, MarketTicker: *market, SeriesTicker: *series, Handles: []string{p.Username},
				Query: fmt.Sprintf("@%s just posted: %q. Does this change the market's probability?", p.Username, p.Text), WindowMinutes: 15}
			s, err := sc.ScanOnce(ctx, t)
			if err != nil {
				fmt.Fprintf(os.Stderr, "judge: %v\n", err)
			}
			if s != nil {
				printSignal(s, true)
			}
		}
		return nil
	})
}

// ---- edge ----

func cmdEdge(args []string) error {
	fs := flag.NewFlagSet("edge", flag.ExitOnError)
	price := fs.Float64("price", 0, "ask price of the side you would buy (dollars)")
	p := fs.Float64("p", 0, "your probability that YES resolves")
	side := fs.String("side", "yes", "yes|no")
	mult := fs.Float64("mult", 1, "series fee multiplier")
	bankroll := fs.Float64("bankroll", 10000, "bankroll in dollars")
	kf := fs.Float64("kelly", 0.1, "Kelly fraction")
	maxUSD := fs.Float64("max", 300, "max dollars per market")
	fs.Parse(args)
	if *price <= 0 || *price >= 1 || *p <= 0 || *p >= 1 {
		return fmt.Errorf("need 0<price<1 and 0<p<1")
	}
	win := *p
	if *side == "no" {
		win = 1 - *p
	}
	fee := fees.FeePerContract(*price, *mult)
	edge := fees.EdgeBuy(*price, win, *mult)
	k := fees.Kelly(*price, win, *mult)
	usd, n := fees.Size(*bankroll, *kf, k, *price, *maxUSD)
	fmt.Printf("side=%s price=%.4f p(win)=%.3f\n", *side, *price, win)
	fmt.Printf("taker fee/contract = $%.4f   all-in cost = %.4f   break-even p = %.4f\n", fee, *price+fee, *price+fee)
	fmt.Printf("edge after fees    = %+.4f per contract (%+.1f%% ROI)\n", edge, 100*edge/(*price+fee))
	fmt.Printf("full Kelly = %.3f   %.0f%% Kelly stake = $%.2f = %d contracts\n", k, *kf*100, usd, n)
	fmt.Printf("min edge to trade at this price (fee + 3%% safety) = %.4f\n", fees.MinEdgeToTrade(*price, *mult, 0.03))
	return nil
}

// ---- balance ----

func cmdBalance(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("balance", flag.ExitOnError)
	demo := fs.Bool("demo", false, "use demo environment")
	fs.Parse(args)
	c, err := kalshiClient(*demo, true)
	if err != nil {
		return err
	}
	b, err := c.Balance(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("balance=$%s portfolio=$%s (signer=%s)\n", b.BalanceDollars, b.PortfolioValueDollars, c.Signer.Algorithm())
	return nil
}
