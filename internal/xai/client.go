// Package xai is a minimal client for the xAI Responses API with the
// server-side x_search and web_search tools.
//
// Verified against docs.x.ai/developers/tools/x-search on 2026-10-18:
//   - endpoint POST https://api.x.ai/v1/responses
//   - tools: {"type":"x_search", allowed_x_handles|excluded_x_handles (≤20, no @),
//     from_date/to_date "YYYY-MM-DD" (day-granular, to_date exclusive),
//     enable_image_understanding, enable_video_understanding}
//   - request-level max_turns caps tool round-trips; store:false avoids retention;
//     include:["no_inline_citations"] keeps [[n]](url) markup out of the text
//   - structured output via text.format = {type:"json_schema", strict:true, schema}
//   - response: output[] items (custom_tool_call, message{content[]{output_text,
//     annotations[]{url_citation}}}), top-level citations[], usage.server_side_tool_usage_details
//   - pricing (Sep 21 2026): $5 per 1k posts fetched, $10 per 1k profiles, plus tokens
//   - Live Search `search_parameters` on chat completions is deprecated (HTTP 410)
package xai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultBaseURL = "https://api.x.ai/v1"
	// DefaultModel is the low-latency, no-reasoning model recommended for a
	// high-volume scanner (grok-4-fast / grok-4-1-fast were retired 2026-05-15).
	DefaultModel = "grok-4.20-non-reasoning"
	// JudgeModel is a reasoning model for the second-opinion pass.
	JudgeModel = "grok-4.7"
)

// Tool is a server-side tool definition, sent verbatim.
type Tool map[string]any

// XSearch builds an x_search tool. allowed and excluded are mutually
// exclusive; each holds at most 20 handles without '@'. from/to are
// "YYYY-MM-DD" (UTC, to exclusive) or "".
func XSearch(allowed, excluded []string, from, to string, images bool) Tool {
	t := Tool{"type": "x_search"}
	if len(allowed) > 0 {
		t["allowed_x_handles"] = cleanHandles(allowed, 20)
	} else if len(excluded) > 0 {
		t["excluded_x_handles"] = cleanHandles(excluded, 20)
	}
	if from != "" {
		t["from_date"] = from
	}
	if to != "" {
		t["to_date"] = to
	}
	if images {
		t["enable_image_understanding"] = true
	}
	return t
}

// WebSearch builds a web_search tool, optionally restricted to domains.
func WebSearch(allowedDomains, excludedDomains []string) Tool {
	t := Tool{"type": "web_search"}
	if len(allowedDomains) > 0 {
		t["allowed_domains"] = allowedDomains
	} else if len(excludedDomains) > 0 {
		t["excluded_domains"] = excludedDomains
	}
	return t
}

func cleanHandles(in []string, max int) []string {
	out := make([]string, 0, len(in))
	for _, h := range in {
		h = strings.TrimPrefix(strings.TrimSpace(h), "@")
		if h != "" {
			out = append(out, h)
		}
		if len(out) == max {
			break
		}
	}
	return out
}

// Message is one input turn.
type Message struct {
	Role    string `json:"role"` // system | user | assistant
	Content string `json:"content"`
}

// TextFormat requests structured output.
type TextFormat struct {
	Type   string          `json:"type"` // json_schema | text
	Name   string          `json:"name,omitempty"`
	Strict bool            `json:"strict,omitempty"`
	Schema json.RawMessage `json:"schema,omitempty"`
}

// Request is the body for POST /responses.
type Request struct {
	Model           string     `json:"model"`
	Input           []Message  `json:"input"`
	Tools           []Tool     `json:"tools,omitempty"`
	MaxTurns        int        `json:"max_turns,omitempty"`
	Store           *bool      `json:"store,omitempty"`
	Include         []string   `json:"include,omitempty"`
	Text            *TextCfg   `json:"text,omitempty"`
	Reasoning       *Reasoning `json:"reasoning,omitempty"`
	Temperature     *float64   `json:"temperature,omitempty"`
	MaxOutputTokens int        `json:"max_output_tokens,omitempty"`
}

type TextCfg struct {
	Format *TextFormat `json:"format,omitempty"`
}

type Reasoning struct {
	Effort string `json:"effort,omitempty"` // none | low | medium | high | xhigh
}

// Annotation is a url_citation attached to output text.
type Annotation struct {
	Type       string `json:"type"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	StartIndex int    `json:"start_index"`
	EndIndex   int    `json:"end_index"`
}

type ContentPart struct {
	Type        string       `json:"type"` // output_text | ...
	Text        string       `json:"text"`
	Annotations []Annotation `json:"annotations"`
}

// OutputItem is one element of Response.Output.
type OutputItem struct {
	Type    string          `json:"type"` // message | custom_tool_call | reasoning | ...
	ID      string          `json:"id,omitempty"`
	Name    string          `json:"name,omitempty"` // x_keyword_search | x_semantic_search | x_user_search | x_thread_fetch | web_search ...
	Input   json.RawMessage `json:"input,omitempty"`
	Status  string          `json:"status,omitempty"`
	Role    string          `json:"role,omitempty"`
	Content []ContentPart   `json:"content,omitempty"`
}

// ToolUsage is usage.server_side_tool_usage_details.
type ToolUsage struct {
	XSearchCalls   int `json:"x_search_calls"`
	XPostsFetched  int `json:"x_posts_fetched"`
	XUsersFetched  int `json:"x_users_fetched"`
	WebSearchCalls int `json:"web_search_calls"`
}

type Usage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	NumSourcesUsed  int       `json:"num_sources_used"`
	ServerSideTools ToolUsage `json:"server_side_tool_usage_details"`
}

// Response is the body of a completed /responses call.
type Response struct {
	ID        string       `json:"id"`
	Status    string       `json:"status"` // completed | incomplete | failed
	Model     string       `json:"model"`
	Output    []OutputItem `json:"output"`
	Citations []string     `json:"citations"`
	Usage     Usage        `json:"usage"`
	Error     *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}

// Text concatenates all output_text parts (xAI does not send output_text).
func (r *Response) Text() string {
	var b strings.Builder
	for _, it := range r.Output {
		if it.Type != "message" {
			continue
		}
		for _, c := range it.Content {
			if c.Type == "output_text" || c.Type == "text" {
				b.WriteString(c.Text)
			}
		}
	}
	return b.String()
}

// AllCitations unions top-level citations and url_citation annotations.
func (r *Response) AllCitations() []string {
	seen := map[string]bool{}
	var out []string
	add := func(u string) {
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	for _, u := range r.Citations {
		add(u)
	}
	for _, it := range r.Output {
		for _, c := range it.Content {
			for _, a := range c.Annotations {
				add(a.URL)
			}
		}
	}
	return out
}

// ToolCalls lists the server-side tool invocations the model made.
func (r *Response) ToolCalls() []string {
	var out []string
	for _, it := range r.Output {
		if it.Type == "custom_tool_call" || strings.HasSuffix(it.Type, "_call") {
			out = append(out, it.Name)
		}
	}
	return out
}

// Pricing in USD per million tokens plus per-item tool fees (docs.x.ai/developers/pricing, Sep 2026).
type Pricing struct {
	InputPerM, CachedPerM, OutputPerM float64
	PerXPost, PerXUser, PerWebCall    float64
}

// PricingFor returns list prices for known models (verify before relying on it).
func PricingFor(model string) Pricing {
	p := Pricing{PerXPost: 5.0 / 1000, PerXUser: 10.0 / 1000, PerWebCall: 5.0 / 1000}
	switch {
	case strings.HasPrefix(model, "grok-4.7"), strings.HasPrefix(model, "grok-4.6"):
		p.InputPerM, p.CachedPerM, p.OutputPerM = 2.00, 0.50, 6.00
	case strings.HasPrefix(model, "grok-4.5"):
		p.InputPerM, p.CachedPerM, p.OutputPerM = 2.00, 0.30, 6.00
	default: // grok-4.3, grok-4.20-*
		p.InputPerM, p.CachedPerM, p.OutputPerM = 1.25, 0.20, 2.50
	}
	return p
}

// EstimatedCostUSD prices a response from its usage block.
func (r *Response) EstimatedCostUSD() float64 {
	p := PricingFor(r.Model)
	u := r.Usage
	cached := float64(u.InputTokensDetails.CachedTokens)
	in := math.Max(0, float64(u.InputTokens)-cached)
	cost := in/1e6*p.InputPerM + cached/1e6*p.CachedPerM + float64(u.OutputTokens)/1e6*p.OutputPerM
	cost += float64(u.ServerSideTools.XPostsFetched)*p.PerXPost +
		float64(u.ServerSideTools.XUsersFetched)*p.PerXUser +
		float64(u.ServerSideTools.WebSearchCalls)*p.PerWebCall
	return cost
}

// Client calls the xAI API.
type Client struct {
	BaseURL    string
	APIKey     string
	HTTP       *http.Client
	MaxRetries int
}

// New returns a client; apiKey is the XAI_API_KEY value.
func New(apiKey string) *Client {
	return &Client{
		BaseURL:    DefaultBaseURL,
		APIKey:     apiKey,
		HTTP:       &http.Client{Timeout: 90 * time.Second},
		MaxRetries: 3,
	}
}

// APIError is a non-2xx reply.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	b := e.Body
	if len(b) > 400 {
		b = b[:400] + "…"
	}
	return fmt.Sprintf("xai: HTTP %d: %s", e.Status, b)
}

// Create runs one Responses call with retry on 429/5xx.
func (c *Client) Create(ctx context.Context, req Request) (*Response, error) {
	if c.APIKey == "" {
		return nil, errors.New("xai: missing API key (set XAI_API_KEY)")
	}
	if req.Model == "" {
		req.Model = DefaultModel
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var last error
	for attempt := 0; attempt <= c.MaxRetries; attempt++ {
		if attempt > 0 {
			delay := time.Duration(math.Pow(2, float64(attempt-1))*float64(time.Second)) +
				time.Duration(rand.Int63n(int64(500*time.Millisecond)))
			if ra, ok := last.(*retryAfter); ok && ra.wait > 0 {
				delay = ra.wait
			}
			t := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			case <-t.C:
			}
		}
		resp, err := c.once(ctx, body)
		if err == nil {
			return resp, nil
		}
		last = err
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status != 429 && apiErr.Status < 500 {
			return nil, err // client error: don't retry
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if ra, ok := last.(*retryAfter); ok {
		return nil, ra.err
	}
	return nil, last
}

type retryAfter struct {
	err  error
	wait time.Duration
}

func (r *retryAfter) Error() string { return r.err.Error() }
func (r *retryAfter) Unwrap() error { return r.err }

func (c *Client) once(ctx context.Context, body []byte) (*Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/responses", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		apiErr := &APIError{Status: res.StatusCode, Body: string(data)}
		if res.StatusCode == 429 {
			wait := time.Duration(0)
			if s := res.Header.Get("Retry-After"); s != "" {
				if secs, err := strconv.Atoi(s); err == nil {
					wait = time.Duration(secs) * time.Second
				}
			}
			return nil, &retryAfter{err: apiErr, wait: wait}
		}
		return nil, apiErr
	}
	var out Response
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("xai: decode response: %w", err)
	}
	if out.Error != nil {
		return nil, fmt.Errorf("xai: %s: %s", out.Error.Type, out.Error.Message)
	}
	return &out, nil
}
