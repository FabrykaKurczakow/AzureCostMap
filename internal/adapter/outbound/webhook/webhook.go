// Package webhook posts sync change notifications to a Slack incoming webhook or a
// Teams Workflows webhook. Bodies follow the Slack and Teams documented schemas;
// neither has been sent to a live endpoint.
//
// The webhook URL carries the post token, so it is a secret: no error this package
// returns contains it, only its host.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// Formats accepted by New.
const (
	FormatSlack = "slack"
	FormatTeams = "teams"
)

// DefaultTimeout bounds one post, connection and response included.
const DefaultTimeout = 10 * time.Second

// Client posts notifications to one webhook. It holds only configuration and the
// shared *http.Client (reused across posts, with a timeout) and is safe for concurrent use.
type Client struct {
	url        string
	host       string
	format     string
	httpClient *http.Client
}

// New builds a client for rawURL in format (FormatSlack or FormatTeams). Scheme policy
// (https only) is config.Validate's job; New only needs a parseable URL with a host. The
// returned error never contains rawURL.
func New(rawURL, format string, timeout time.Duration) (*Client, error) {
	if format != FormatSlack && format != FormatTeams {
		return nil, fmt.Errorf("unknown webhook format %q", format)
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("webhook URL is not an absolute URL with a host")
	}
	return &Client{url: rawURL, host: u.Hostname(), format: format, httpClient: &http.Client{
		Timeout: timeout,
		// Never follow a redirect: Go would send the secret URL as Referer to the new
		// host, a 307/308 would re-post the body (possibly over http), and a redirect to
		// a page answering 200 would read as delivered. A 3xx is a failed post.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Notify posts n. Any 2xx is accepted: Slack answers 200, a Teams flow 202 once it has
// accepted the request (delivery shows only in the flow's run history). A transport
// error or another status is returned, naming the host only.
func (c *Client) Notify(ctx context.Context, n model.Notification) (err error) {
	body, err := c.body(n)
	if err != nil {
		return fmt.Errorf("encoding webhook body: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return c.redact(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return c.redact(err)
	}
	defer func() {
		if cerr := resp.Body.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("closing webhook response from %s: %w", c.host, cerr)
		}
	}()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("webhook at %s answered HTTP %d", c.host, resp.StatusCode)
	}
	return nil
}

// redact replaces each *url.Error (whose text quotes the full URL) with its cause and
// names the host instead.
func (c *Client) redact(err error) error {
	var ue *url.Error
	for errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("posting to webhook at %s: %w", c.host, err)
}

// Names come from resource ids in the cost export, so the text is escaped for each
// renderer: Slack's three control characters (so "<!channel>" or "<url|x>" cannot become
// a mention or a link), and the markdown specials of an Adaptive Card TextBlock.
// Backslash escapes in Teams cards are not documented; a client that ignores them shows
// the backslash, which is the safe failure.
var (
	slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	teamsEscaper = strings.NewReplacer("*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`)
)

// body renders n in the client's format.
func (c *Client) body(n model.Notification) ([]byte, error) {
	lines := n.Lines()
	if c.format == FormatSlack {
		for i, l := range lines {
			lines[i] = slackEscaper.Replace(l)
		}
		return json.Marshal(slackMessage{Text: strings.Join(lines, "\n")})
	}
	blocks := make([]textBlock, 0, len(lines))
	for _, l := range lines {
		blocks = append(blocks, textBlock{Type: "TextBlock", Text: teamsEscaper.Replace(l), Wrap: true})
	}
	return json.Marshal(teamsMessage{
		Type: "message",
		Attachments: []teamsAttachment{{
			ContentType: "application/vnd.microsoft.card.adaptive",
			Content:     adaptiveCard{Type: "AdaptiveCard", Version: "1.4", Body: blocks},
		}},
	})
}

// The JSON names below are the third-party schemas' own (camelCase in Teams), not this
// project's snake_case API convention.

// slackMessage is a Slack incoming-webhook body.
type slackMessage struct {
	Text string `json:"text"`
}

// teamsMessage is the Adaptive Card envelope a Teams Workflows webhook accepts.
type teamsMessage struct {
	Type        string            `json:"type"`
	Attachments []teamsAttachment `json:"attachments"`
}

// teamsAttachment carries the card; ContentURL is always null in the documented schema.
type teamsAttachment struct {
	ContentType string       `json:"contentType"`
	ContentURL  *string      `json:"contentUrl"`
	Content     adaptiveCard `json:"content"`
}

type adaptiveCard struct {
	Type    string      `json:"type"`
	Version string      `json:"version"`
	Body    []textBlock `json:"body"`
}

// textBlock is one card line; one block per line, so no newline rendering is relied on.
type textBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Wrap bool   `json:"wrap"`
}
