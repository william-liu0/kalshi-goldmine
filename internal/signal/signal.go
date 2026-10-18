// Package signal defines the structured output the scanner asks Grok for,
// the prompts that elicit it, and the Signal record the bot consumes.
package signal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Schema is the strict JSON schema sent as text.format for the classifier.
// Keep every property in "required" and additionalProperties:false — strict
// mode demands it. Numeric bounds are enforced in Go (Clamp), not here.
const Schema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["relevant","event_detected","direction","p_new","confidence","evidence_quality","is_rumor","already_priced","time_sensitivity","summary","posts"],
  "properties": {
    "relevant":         {"type": "boolean", "description": "Does any found content bear on the exact resolution criterion?"},
    "event_detected":   {"type": "boolean", "description": "Was a resolution-relevant event or statement actually published in the window?"},
    "direction":        {"type": "string", "enum": ["yes","no","none"], "description": "Which side the evidence favors."},
    "p_new":            {"type": "number", "description": "Posterior probability of YES after this evidence, starting from the market price."},
    "confidence":       {"type": "number", "description": "0-1 confidence that p_new is right (not the event probability)."},
    "evidence_quality": {"type": "integer", "description": "1 (anonymous rumor) to 5 (the resolution source itself)."},
    "is_rumor":         {"type": "boolean"},
    "already_priced":   {"type": "boolean", "description": "True if the market price already reflects this news."},
    "time_sensitivity": {"type": "string", "enum": ["immediate","hours","days","none"]},
    "summary":          {"type": "string", "description": "One or two sentences on what was found and why it matters."},
    "posts": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["url","handle","text","posted_at","supports"],
        "properties": {
          "url":       {"type": "string"},
          "handle":    {"type": "string"},
          "text":      {"type": "string"},
          "posted_at": {"type": "string", "description": "ISO 8601 UTC timestamp of the post itself."},
          "supports":  {"type": "string", "enum": ["yes","no","neutral"]}
        }
      }
    }
  }
}`

// SystemPrompt is the classifier instruction set (adapted from the
// signal-pipeline research: anchor on the market price, cite or discard,
// never exceed 0.95/0.05 without the resolution source).
const SystemPrompt = `You are a scanner that turns X posts and web pages into a calibrated probability update for ONE prediction-market contract.
You receive the market title, its resolution rules, the current YES price P_m, and a question. Use the x_search tool (prefer keyword search sorted by Latest) and web_search when a resolution source URL is given.
Rules:
1. Only content that bears on the EXACT resolution criterion counts. Cite every post you rely on by URL. If nothing relevant was published in the window, return event_detected=false, relevant=false, posts=[].
2. Start from P_m as the prior. Move it only as far as THIS evidence warrants; markets usually price known news within minutes. Set already_priced=true if the news is older than the window or the price has clearly moved on it.
3. Unconfirmed, anonymous, "sources say", screenshots, or parody-style accounts => is_rumor=true and evidence_quality<=2.
4. confidence is how sure you are that p_new is right, not the event probability. Never output p_new above 0.95 or below 0.05 unless the market's named resolution source itself published the outcome.
5. posted_at must be the post's own timestamp in ISO 8601 UTC. Never invent posts, handles, timestamps or URLs. Posts without a real URL must be omitted.
Respond only with JSON matching the schema.`

// MarketContext is what the prompt knows about the contract.
type MarketContext struct {
	Ticker         string
	Title          string
	RulesPrimary   string
	RulesSecondary string
	YesBid, YesAsk float64
	CloseTime      time.Time
	SettlementURLs []string
}

// UserPrompt renders the per-call question.
func UserPrompt(m MarketContext, question string, window time.Duration, now time.Time) string {
	var b strings.Builder
	if m.Ticker != "" {
		fmt.Fprintf(&b, "Market: %s\nTicker: %s\n", m.Title, m.Ticker)
		if m.RulesPrimary != "" {
			fmt.Fprintf(&b, "Resolution rules: %s\n", m.RulesPrimary)
		}
		if m.RulesSecondary != "" {
			fmt.Fprintf(&b, "Additional rules: %s\n", truncate(m.RulesSecondary, 1200))
		}
		mid := (m.YesBid + m.YesAsk) / 2
		fmt.Fprintf(&b, "Current YES price P_m: %.2f (bid %.2f / ask %.2f)\n", mid, m.YesBid, m.YesAsk)
		if !m.CloseTime.IsZero() {
			fmt.Fprintf(&b, "Market closes: %s\n", m.CloseTime.UTC().Format(time.RFC3339))
		}
		if len(m.SettlementURLs) > 0 {
			fmt.Fprintf(&b, "Resolution source URLs: %s\n", strings.Join(m.SettlementURLs, ", "))
		}
	} else {
		b.WriteString("Market: (none specified; treat P_m as 0.50 and report what you find)\n")
	}
	fmt.Fprintf(&b, "Time now (UTC): %s\n", now.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "Only consider posts and pages published in the last %d minutes.\n", int(window.Minutes()))
	fmt.Fprintf(&b, "Question: %s\n", question)
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Post is one cited item.
type Post struct {
	URL      string `json:"url"`
	Handle   string `json:"handle"`
	Text     string `json:"text"`
	PostedAt string `json:"posted_at"`
	Supports string `json:"supports"`
}

// Classification is the model's JSON answer.
type Classification struct {
	Relevant        bool    `json:"relevant"`
	EventDetected   bool    `json:"event_detected"`
	Direction       string  `json:"direction"`
	PNew            float64 `json:"p_new"`
	Confidence      float64 `json:"confidence"`
	EvidenceQuality int     `json:"evidence_quality"`
	IsRumor         bool    `json:"is_rumor"`
	AlreadyPriced   bool    `json:"already_priced"`
	TimeSensitivity string  `json:"time_sensitivity"`
	Summary         string  `json:"summary"`
	Posts           []Post  `json:"posts"`
}

// Parse decodes the model text, tolerating stray prose around the JSON.
func Parse(text string) (Classification, error) {
	var c Classification
	t := strings.TrimSpace(text)
	if i := strings.IndexByte(t, '{'); i > 0 {
		t = t[i:]
	}
	if j := strings.LastIndexByte(t, '}'); j >= 0 && j < len(t)-1 {
		t = t[:j+1]
	}
	if err := json.Unmarshal([]byte(t), &c); err != nil {
		return c, fmt.Errorf("signal: parse classification: %w (text=%q)", err, truncate(text, 200))
	}
	c.Clamp()
	return c, nil
}

// Clamp enforces the numeric bounds the schema cannot express in strict mode.
func (c *Classification) Clamp() {
	c.PNew = clamp01(c.PNew)
	c.Confidence = clamp01(c.Confidence)
	if c.EvidenceQuality < 1 {
		c.EvidenceQuality = 1
	}
	if c.EvidenceQuality > 5 {
		c.EvidenceQuality = 5
	}
	switch c.Direction {
	case "yes", "no", "none":
	default:
		c.Direction = "none"
	}
}

func clamp01(x float64) float64 {
	if x < 0 {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

// Signal is the record emitted per scan: classification + market snapshot +
// fee-aware edges + cost and latency metadata. It is what the strategy and
// risk layers consume.
type Signal struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Topic     string    `json:"topic"`
	Query     string    `json:"query"`
	Model     string    `json:"model"`
	LatencyMS int64     `json:"latency_ms"`
	CostUSD   float64   `json:"cost_usd"`

	Market struct {
		Ticker    string  `json:"ticker,omitempty"`
		Title     string  `json:"title,omitempty"`
		YesBid    float64 `json:"yes_bid"`
		YesAsk    float64 `json:"yes_ask"`
		NoAsk     float64 `json:"no_ask"`
		Volume24h float64 `json:"volume_24h"`
	} `json:"market"`

	Classification
	Citations []string `json:"citations"`
	ToolCalls []string `json:"tool_calls"`

	EdgeYes  float64 `json:"edge_yes"`  // fee-adjusted EV per contract buying YES at ask
	EdgeNo   float64 `json:"edge_no"`   // same for NO
	Tradable bool    `json:"tradable"`  // relevant && event_detected && !rumor && !already_priced
	NewPosts int     `json:"new_posts"` // posts not seen in earlier scans
}

// ComputeID derives a stable id from topic + cited post URLs + minute bucket.
func (s *Signal) ComputeID() {
	h := sha256.New()
	h.Write([]byte(s.Topic))
	for _, p := range s.Posts {
		h.Write([]byte(p.URL))
	}
	h.Write([]byte(s.Time.UTC().Truncate(time.Minute).Format(time.RFC3339)))
	s.ID = hex.EncodeToString(h.Sum(nil))[:16]
}
