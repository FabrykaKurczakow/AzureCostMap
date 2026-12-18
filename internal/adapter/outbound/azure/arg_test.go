package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/rs/zerolog"
)

// fakeToken satisfies TokenProvider without an Entra round-trip.
type fakeToken struct{}

func (fakeToken) GetToken(_ context.Context, _ policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "fake", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// argServer is a fake ARG endpoint that pages a fixed corpus by $skipToken. The
// skip token is simply the next offset encoded as a string.
type argServer struct {
	corpus   []map[string]any
	pageSize int
	// truncateWithoutToken, when true, makes the server set resultTruncated=true
	// on the final page while omitting $skipToken — the silent-truncation trap.
	truncateWithoutToken bool
}

func (a *argServer) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("reading request body: %v", err)
		}
		var req queryRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatalf("decoding request: %v", err)
		}

		offset := 0
		if req.Options.SkipToken != "" {
			if _, err := fmt.Sscanf(req.Options.SkipToken, "offset-%d", &offset); err != nil {
				t.Fatalf("bad skip token %q: %v", req.Options.SkipToken, err)
			}
		}

		end := offset + a.pageSize
		if end > len(a.corpus) {
			end = len(a.corpus)
		}
		page := a.corpus[offset:end]

		resp := queryResponse{
			TotalRecords: int64(len(a.corpus)),
			Count:        int64(len(page)),
			Data:         page,
		}
		switch {
		case end < len(a.corpus):
			resp.SkipToken = fmt.Sprintf("offset-%d", end)
			resp.ResultTruncated = "true"
		case a.truncateWithoutToken:
			// Final page: claim truncation but hand back no token — the bug we
			// must detect.
			resp.ResultTruncated = "true"
		default:
			resp.ResultTruncated = "false"
		}

		w.Header().Set("Content-Type", "application/json")
		encode(t, w, resp)
	}
}

// encode writes v as JSON to w, failing the test on error.
func encode(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Fatalf("encoding response: %v", err)
	}
}

func makeCorpus(n int) []map[string]any {
	corpus := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		corpus = append(corpus, map[string]any{
			"id":                     fmt.Sprintf("/subscriptions/sub/resourceGroups/rg/providers/p/r/res-%05d", i),
			"name":                   fmt.Sprintf("res-%05d", i),
			"type":                   "microsoft.compute/virtualmachines",
			"subscriptionId":         "sub",
			"resourceGroup":          "rg",
			"nodeResourceGroup":      fmt.Sprintf("noderg-%05d", i),
			"managedResourceGroupId": fmt.Sprintf("/subscriptions/sub/resourceGroups/mrg-%05d", i),
		})
	}
	return corpus
}

func newTestClient(t *testing.T, srv *httptest.Server, pageSize int) *ARGClient {
	t.Helper()
	c := NewARGClient(ARGConfig{
		TokenProvider: fakeToken{},
		Timeout:       10 * time.Second,
		PageSize:      pageSize,
		Logger:        zerolog.Nop(),
	})
	c.endpoint = srv.URL
	return c
}

func TestQueryAllPages_PagesPastThousand(t *testing.T) {
	t.Parallel()

	// 2345 rows > 1000 cap: proves the skipToken loop, not a single capped call.
	const total = 2345
	const pageSize = 1000
	as := &argServer{corpus: makeCorpus(total), pageSize: pageSize}
	srv := httptest.NewServer(as.handler(t))
	defer srv.Close()

	client := newTestClient(t, srv, pageSize)

	rows, err := client.QueryAllPages(context.Background(), "mg", "resources | order by id asc")
	if err != nil {
		t.Fatalf("QueryAllPages: %v", err)
	}
	if len(rows) != total {
		t.Fatalf("got %d rows, want %d (skipToken loop dropped pages)", len(rows), total)
	}

	// Every id must be present exactly once and in order — proves no overlap or
	// gap across page boundaries.
	for i, row := range rows {
		want := fmt.Sprintf("res-%05d", i)
		if got := row["name"]; got != want {
			t.Fatalf("row %d: got name %v, want %s", i, got, want)
		}
	}
}

func TestQueryAllPages_SinglePageNoToken(t *testing.T) {
	t.Parallel()

	const total = 42
	as := &argServer{corpus: makeCorpus(total), pageSize: 1000}
	srv := httptest.NewServer(as.handler(t))
	defer srv.Close()

	client := newTestClient(t, srv, 1000)
	rows, err := client.QueryAllPages(context.Background(), "mg", "q")
	if err != nil {
		t.Fatalf("QueryAllPages: %v", err)
	}
	if len(rows) != total {
		t.Fatalf("got %d rows, want %d", len(rows), total)
	}
}

func TestQueryAllPages_FailsLoudOnTruncationWithoutToken(t *testing.T) {
	t.Parallel()

	// A corpus that fits in one page, but the server flags truncation and
	// withholds the token — the silent-incompleteness trap. Must error.
	as := &argServer{corpus: makeCorpus(10), pageSize: 1000, truncateWithoutToken: true}
	srv := httptest.NewServer(as.handler(t))
	defer srv.Close()

	client := newTestClient(t, srv, 1000)
	_, err := client.QueryAllPages(context.Background(), "mg", "q")
	if err == nil {
		t.Fatal("expected an error on resultTruncated=true with no skipToken, got nil")
	}
}

func TestQueryAllPages_RetriesOn429(t *testing.T) {
	t.Parallel()

	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			if _, werr := io.WriteString(w, `{"error":"throttled"}`); werr != nil {
				t.Fatalf("writing throttle body: %v", werr)
			}
			return
		}
		encode(t, w, queryResponse{TotalRecords: 1, Count: 1, ResultTruncated: "false", Data: makeCorpus(1)})
	}))
	defer srv.Close()

	client := newTestClient(t, srv, 1000)
	rows, err := client.QueryAllPages(context.Background(), "mg", "q")
	if err != nil {
		t.Fatalf("QueryAllPages: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	if calls < 2 {
		t.Fatalf("expected a retry after 429, got %d calls", calls)
	}
}

func TestFetchResourcesAndContainers(t *testing.T) {
	t.Parallel()

	// One mux that serves the resources corpus and a containers corpus based on
	// the query string in the request body.
	resources := makeCorpus(3)
	containers := []map[string]any{
		{"id": "/subscriptions/sub", "name": "Sub", "type": containerTypeSubscription, "subscriptionId": "sub"},
		{"id": "/subscriptions/sub/resourcegroups/rg", "name": "rg", "type": containerTypeResourceGroup, "subscriptionId": "sub", "location": "westeurope"},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("reading body: %v", err)
		}
		var req queryRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatalf("decoding request: %v", err)
		}

		data := resources
		if strings.Contains(req.Query, "resourcecontainers") {
			data = containers
		}
		encode(t, w, queryResponse{
			TotalRecords:    int64(len(data)),
			Count:           int64(len(data)),
			ResultTruncated: "false",
			Data:            data,
		})
	}))
	defer srv.Close()

	client := newTestClient(t, srv, 1000)

	res, err := client.FetchResources(context.Background(), "mg")
	if err != nil {
		t.Fatalf("FetchResources: %v", err)
	}
	if len(res) != 3 {
		t.Fatalf("got %d resources, want 3", len(res))
	}
	// The managed-RG declaration columns round-trip verbatim (asStr does not lowercase).
	if res[0].NodeResourceGroup != "noderg-00000" {
		t.Fatalf("NodeResourceGroup = %q, want noderg-00000", res[0].NodeResourceGroup)
	}
	if res[0].ManagedResourceGroupID != "/subscriptions/sub/resourceGroups/mrg-00000" {
		t.Fatalf("ManagedResourceGroupID = %q, want /subscriptions/sub/resourceGroups/mrg-00000", res[0].ManagedResourceGroupID)
	}

	cs, err := client.FetchContainers(context.Background(), "mg")
	if err != nil {
		t.Fatalf("FetchContainers: %v", err)
	}
	if len(cs.Subscriptions) != 1 {
		t.Fatalf("got %d subscriptions, want 1", len(cs.Subscriptions))
	}
	if len(cs.ResourceGroups) != 1 {
		t.Fatalf("got %d resource groups, want 1", len(cs.ResourceGroups))
	}
	if cs.ResourceGroups[0].Location != "westeurope" {
		t.Fatalf("rg location = %q, want westeurope", cs.ResourceGroups[0].Location)
	}
}
