// Package client is how the CLI and the runners talk to the core, and the wire types
// the core shares with them. It imports neither the store nor DBOS, not even through another
// package, so a holder of a token never links the core's database or workflows.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// MaxWait caps ?wait= on a poll: no handler holds a request open longer.
const MaxWait = 25 * time.Second

// Principal is who is calling: the answer of GET /v1/whoami.
type Principal struct {
	Caller string   `json:"role"`           // session | runner | run | page; "role" is the name on the wire
	Kind   string   `json:"kind,omitempty"` // run tokens: worker | mayor | watch
	Run    string   `json:"run,omitempty"`  // run tokens: the run's workflow id
	Work   string   `json:"work,omitempty"` // run tokens of a Work's run: the Work's workflow id
	Step   string   `json:"step,omitempty"` // a worker's plan step
	Uses   []string `json:"uses,omitempty"` // the connections the run may use
}

// Message is one message to a running task, carried in messages[] of any response to its token
// .
type Message struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Client is how the CLI and the runners talk to the core. It is safe for use by many
// goroutines (a runner shares one).
type Client struct {
	URL      string
	token    string
	HTTP     *http.Client
	mu       sync.Mutex
	header   http.Header // the last response's headers
	messages []Message   // the last maxMessages
}

// maxMessages bounds the messages a client keeps: a long-lived one must not grow without end.
const maxMessages = 50

// Error is a refusal or failure the core answered with.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return fmt.Sprintf("core: %s (HTTP %d)", e.Msg, e.Status) }

// New makes a client for the core at url with a bearer token.
func New(url, token string) *Client {
	// longer than MaxWait, so a long poll is never cut by the client
	return &Client{URL: strings.TrimRight(url, "/"), token: token, HTTP: &http.Client{Timeout: MaxWait + 10*time.Second}}
}

// FromEnv makes a client from PW_CORE_URL and PW_TOKEN.
func FromEnv() (*Client, error) {
	u, tok := os.Getenv("PW_CORE_URL"), os.Getenv("PW_TOKEN")
	if tok == "" {
		return nil, errors.New("no token: set PW_TOKEN (and PW_CORE_URL), or run pw in the town folder")
	}
	if u == "" {
		u = "http://127.0.0.1:7480"
	}
	return New(u, tok), nil
}

// Do sends in as JSON (when not nil) and decodes a 2xx body into out (when not nil). It returns
// the status; a status of 400 or more is an *Error. messages[] in any body is kept for
// PrintMessages.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, fmt.Errorf("%s %s: %w", method, path, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body)
	if err != nil {
		return 0, fmt.Errorf("%s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("core unreachable at %s: %w", c.URL, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("%s %s: %w", method, path, err)
	}
	var env struct {
		Error    string    `json:"error"`
		Messages []Message `json:"messages"`
	}
	json.Unmarshal(b, &env) // a body that is not an object carries neither
	c.mu.Lock()
	c.header = resp.Header
	if c.messages = append(c.messages, env.Messages...); len(c.messages) > maxMessages {
		c.messages = slices.Clone(c.messages[len(c.messages)-maxMessages:])
	}
	c.mu.Unlock()
	if resp.StatusCode >= 400 {
		if env.Error == "" {
			env.Error = http.StatusText(resp.StatusCode)
		}
		return resp.StatusCode, &Error{Status: resp.StatusCode, Msg: env.Error}
	}
	if out != nil && len(b) > 0 && resp.StatusCode != http.StatusNoContent {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: response: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

// Raw GETs a body that is not JSON (a transcript).
func (c *Client) Raw(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("core unreachable at %s: %w", c.URL, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err == nil && resp.StatusCode >= 400 {
		var env struct{ Error string }
		json.Unmarshal(b, &env)
		err = &Error{Status: resp.StatusCode, Msg: env.Error}
	}
	return b, err
}

// WorkEntry and WorkLog are v1's investigation work log, read only by the dead Thread page (3b).
type WorkEntry struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Ref  string    `json:"ref"`
	By   string    `json:"by"`
	Text string    `json:"text"`
	USD  float64   `json:"cost_usd,omitempty"`
}

type WorkLog struct {
	ID      string      `json:"id"`
	Thread  string      `json:"thread"`
	Goal    string      `json:"goal"`
	Outcome *string     `json:"outcome"`
	Answer  *string     `json:"answer,omitempty"`
	Rounds  int         `json:"rounds"`
	CostUSD float64     `json:"cost_usd"`
	Entries []WorkEntry `json:"entries"`
}

// Work is one Work as GET /v1/work lists it and POST /v1/work starts it.
type Work struct {
	ID        string          `json:"id"`  // work-<n>
	Ref       string          `json:"ref"` // its workflow id
	Key       string          `json:"key"`
	Title     string          `json:"title"`
	Theme     string          `json:"theme"`
	Source    string          `json:"source"`
	Watch     string          `json:"watch,omitempty"`
	State     json.RawMessage `json:"state,omitempty"`
	Progress  json.RawMessage `json:"progress,omitempty"`
	Nodes     []string        `json:"nodes"`
	StartedAt time.Time       `json:"started_at"`
	Waits     []Wait          `json:"waits,omitempty"`
}

// Wait is one open wait for a person (GET /v1/inbox): the item to reply to, the workflow waiting
// (a Work or a proposal), the question and its options (none: any text).
type Wait struct {
	Item     string    `json:"item"`
	Work     string    `json:"work"`
	Question string    `json:"question"`
	Options  []string  `json:"options,omitempty"`
	Message  string    `json:"message"`
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
}

// Spend is the answer of GET /v1/spend: today (UTC) against the limits, by who and by watch, and the last 30 days.
type Spend struct {
	TodayUSD float64            `json:"today_usd"`
	LimitUSD float64            `json:"limit_usd"` // limits.town_day_usd
	Stopped  bool               `json:"stopped"`
	Limits   map[string]float64 `json:"limits"`
	ByWho    map[string]float64 `json:"by_who"`
	ByWatch  map[string]float64 `json:"by_watch"`
	Days     []SpendDay         `json:"days"`
}

// SpendDay is one day's total.
type SpendDay struct {
	Day string  `json:"day"`
	USD float64 `json:"usd"`
}

// Put sends a raw body (a transcript).
func (c *Client) Put(ctx context.Context, path, contentType string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.URL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", contentType)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("core unreachable at %s: %w", c.URL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &Error{Status: resp.StatusCode, Msg: strings.TrimSpace(string(b))}
	}
	return nil
}

// Whoami asks the core who this token is.
func (c *Client) Whoami(ctx context.Context) (Principal, error) {
	var p Principal
	_, err := c.Do(ctx, http.MethodGet, "/v1/whoami", nil, &p)
	return p, err
}

// Messages are the messages to this task collected from the core's responses so far.
func (c *Client) Messages() []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.messages)
}

// LastHeader is the headers of the last response.
func (c *Client) LastHeader() http.Header {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.header
}

// PrintMessages writes each collected message in the fixed banner.
func (c *Client) PrintMessages(w io.Writer) {
	for _, m := range c.Messages() {
		fmt.Fprintf(w, "--- message from the overseer (%s) ---\n%s\n--- end of message ---\n", m.At.UTC().Format("2006-01-02T15:04Z"), m.Text)
	}
}
