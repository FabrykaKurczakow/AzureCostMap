package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

var update = flag.Bool("update", false, "rewrite the golden files")

var sample = model.Notification{
	Summary:  "Since last sync: 3 new (31.50 EUR), 0 reopened (0.00 EUR), 1 resolved (7.25 EUR), headline 100.00 EUR → 124.25 EUR (0.00 EUR from changed amounts and overlaps)",
	New:      []string{"orphan · disk-a · 20.50 EUR", "disk-retier · data-01 · 10.00 EUR"},
	Resolved: []string{"orphan · pip-old · 7.25 EUR"},
	MoreNew:  1,
}

// TestNotify_GoldenBodies posts the sample in each format to a test server and compares
// the received body with the golden file (hand-checked against the Slack and Teams
// documented payload schemas).
// Teams answers 202, which counts as accepted.
func TestNotify_GoldenBodies(t *testing.T) {
	t.Parallel()
	tests := []struct {
		format string
		status int
	}{
		{FormatSlack, http.StatusOK},
		{FormatTeams, http.StatusAccepted},
	}
	for _, tt := range tests {
		t.Run(tt.format, func(t *testing.T) {
			t.Parallel()
			var gotBody []byte
			var gotType, gotMethod string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotType = r.Method, r.Header.Get("Content-Type")
				var err error
				if gotBody, err = io.ReadAll(r.Body); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(tt.status)
			}))
			t.Cleanup(srv.Close)
			c, err := New(srv.URL+"/hook", tt.format, DefaultTimeout)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if err := c.Notify(context.Background(), sample); err != nil {
				t.Fatalf("Notify: %v", err)
			}
			if gotMethod != http.MethodPost || gotType != "application/json" {
				t.Errorf("method %q content-type %q, want POST application/json", gotMethod, gotType)
			}
			golden := filepath.Join("testdata", tt.format+".golden.json")
			if *update {
				if err := os.WriteFile(golden, gotBody, 0o600); err != nil {
					t.Fatalf("writing golden: %v", err)
				}
			}
			want, err := os.ReadFile(golden) // #nosec G304 -- fixed testdata path.
			if err != nil {
				t.Fatalf("reading golden: %v", err)
			}
			if !bytes.Equal(gotBody, want) {
				t.Errorf("body:\n%s\nwant:\n%s", gotBody, want)
			}
		})
	}
}

// TestNotify_BodyUnder28KB: a full message (5 + 5 items with maximum-length names) stays
// far under the Teams 28 KB message limit in both formats.
func TestNotify_BodyUnder28KB(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("n", 260)
	n := model.Notification{Summary: sample.Summary, MoreNew: 99, MoreResolved: 99}
	for i := range model.NotificationItemLimit {
		n.New = append(n.New, fmt.Sprintf("under-reserved-resource · %s%d · 1234567.89 EUR", long, i))
		n.Resolved = append(n.Resolved, fmt.Sprintf("under-reserved-resource · %s%d · 1234567.89 EUR", long, i))
	}
	for _, f := range []string{FormatSlack, FormatTeams} {
		c, err := New("https://example.com/hook", f, DefaultTimeout)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		b, err := c.body(n)
		if err != nil {
			t.Fatalf("body: %v", err)
		}
		if len(b) > 8*1024 {
			t.Errorf("%s body is %d bytes, want well under 28 KB", f, len(b))
		}
	}
}

// TestNotify_FailureNeverLeaksURL: a refused connection, a 500 and a timeout each return
// an error that, logged the way sync logs it, names the host but not the URL's path or
// query (where the post token lives).
func TestNotify_FailureNeverLeaksURL(t *testing.T) {
	t.Parallel()
	const secretPath = "/workflows/abc123/triggers/manual/paths/invoke"
	const secretQuery = "api-version=2016-06-01&sig=S3CR3TSIG"

	refused := httptest.NewServer(http.NotFoundHandler())
	refusedURL := refused.URL
	refused.Close()

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)

	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) }) // runs before slow.Close (cleanups are LIFO)

	tests := []struct {
		name string
		base string
	}{
		{"refused", refusedURL},
		{"http 500", failing.URL},
		{"timeout", slow.URL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			full := tt.base + secretPath + "?" + secretQuery
			c, err := New(full, FormatTeams, 200*time.Millisecond)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			err = c.Notify(context.Background(), sample)
			if err == nil {
				t.Fatal("Notify succeeded, want an error")
			}
			var logs bytes.Buffer
			logger := zerolog.New(&logs)
			logger.Warn().Err(err).Msg("webhook notification failed")
			for _, out := range []string{err.Error(), logs.String()} {
				for _, secret := range []string{full, secretPath, "abc123", secretQuery, "S3CR3TSIG"} {
					if strings.Contains(out, secret) {
						t.Errorf("output leaks %q: %s", secret, out)
					}
				}
				if !strings.Contains(out, "127.0.0.1") {
					t.Errorf("output %q does not name the host", out)
				}
			}
		})
	}
}

// TestNotify_DoesNotFollowRedirects: a 307 is a failed post naming the host only, and the
// redirect target receives nothing (no re-posted body, no Referer carrying the URL).
func TestNotify_DoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/elsewhere", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)

	c, err := New(redirector.URL+"/hook/S3CR3T", FormatSlack, DefaultTimeout)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = c.Notify(context.Background(), sample)
	if err == nil || !strings.Contains(err.Error(), "HTTP 307") || strings.Contains(err.Error(), "S3CR3T") {
		t.Errorf("err = %v, want an HTTP 307 failure without the URL", err)
	}
	if n := targetHits.Load(); n != 0 {
		t.Errorf("redirect target received %d requests, want 0", n)
	}
}

// TestBody_EscapesItemText: Slack control characters and Teams markdown specials in a
// name are escaped, so a crafted resource name cannot mention, link or format.
func TestBody_EscapesItemText(t *testing.T) {
	t.Parallel()
	n := model.Notification{Summary: "s", New: []string{"orphan · <!channel>&<http://x|y> · *b*_i_[l] · 1.00 EUR"}}
	slack, err := New("https://example.com/hook", FormatSlack, DefaultTimeout)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	b, err := slack.body(n)
	if err != nil {
		t.Fatalf("body: %v", err)
	}
	var sm slackMessage
	if err := json.Unmarshal(b, &sm); err != nil {
		t.Fatalf("decoding slack body: %v", err)
	}
	if want := "s\nNew:\n• orphan · &lt;!channel&gt;&amp;&lt;http://x|y&gt; · *b*_i_[l] · 1.00 EUR"; sm.Text != want {
		t.Errorf("slack text = %q, want %q", sm.Text, want)
	}

	teams, err := New("https://example.com/hook", FormatTeams, DefaultTimeout)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if b, err = teams.body(n); err != nil {
		t.Fatalf("body: %v", err)
	}
	var tm teamsMessage
	if err := json.Unmarshal(b, &tm); err != nil {
		t.Fatalf("decoding teams body: %v", err)
	}
	if got, want := tm.Attachments[0].Content.Body[2].Text, `• orphan · <!channel>&<http://x|y> · \*b\*\_i\_\[l\] · 1.00 EUR`; got != want {
		t.Errorf("teams item text = %q, want %q", got, want)
	}
}

// TestNew_Rejects: an unknown format or a URL without a host is refused, and the error
// does not echo the URL.
func TestNew_Rejects(t *testing.T) {
	t.Parallel()
	if _, err := New("https://example.com/x", "discord", DefaultTimeout); err == nil {
		t.Error("unknown format accepted")
	}
	_, err := New("/relative/S3CR3T", FormatSlack, DefaultTimeout)
	if err == nil || strings.Contains(err.Error(), "S3CR3T") {
		t.Errorf("relative URL: err = %v, want a rejection without the URL", err)
	}
}
