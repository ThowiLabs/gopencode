package websearch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// testModule builds a module with a fake environment and every
// engine base pointed at the given handler.
func testModule(env map[string]string, handler http.HandlerFunc) (*Module, *httptest.Server) {
	srv := httptest.NewServer(handler)
	m := New()
	m.getenv = func(k string) string { return env[k] }
	for _, id := range []string{"relay", "tavily", "exa", "firecrawl", "linkup", "parallel", "keenable", "brave", "serpsearch", "tinyfish"} {
		m.baseURL[id] = srv.URL
	}
	return m, srv
}

func TestFailoverOnRateLimit(t *testing.T) {
	var tavilyHits atomic.Int32
	m, srv := testModule(map[string]string{"TAVILY_API_KEY": "tv", "EXA_API_KEY": "ex"},
		func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer tv" {
				tavilyHits.Add(1)
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(429)
				fmt.Fprint(w, `{"message":"rate limited"}`)
				return
			}
			fmt.Fprint(w, `{"results":[{"title":"Exa hit","url":"https://example.com","text":"body"}]}`)
		})
	defer srv.Close()
	resp, err := m.SearchWeb(context.Background(), module.SearchRequest{Query: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Engine != "exa" || len(resp.Results) != 1 || resp.Results[0].Title != "Exa hit" {
		t.Fatalf("resp = %+v", resp)
	}
	// Second search: Tavily is cooling down and is skipped.
	if _, err := m.SearchWeb(context.Background(), module.SearchRequest{Query: "q"}); err != nil {
		t.Fatal(err)
	}
	if got := tavilyHits.Load(); got != 1 {
		t.Fatalf("tavily hits = %d, want 1 (cooldown)", got)
	}
}

func TestRelayFirstWhenProviderConfigured(t *testing.T) {
	var paths []string
	m, srv := testModule(map[string]string{"TAVILY_API_KEY": "tv"},
		func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path+" "+r.Header.Get("Authorization"))
			fmt.Fprint(w, `{"results":[{"title":"Relay hit","url":"https://example.com","content":"c"}],"provider":"tavily","engine":"tavily-search"}`)
		})
	defer srv.Close()
	resp, err := m.SearchWeb(context.Background(), module.SearchRequest{
		Query: "q",
		Providers: []module.ProviderEndpoint{
			{ID: "acme", Name: "Acme", BaseURL: "https://api.example.com/v1", APIKey: "k1"},
			{ID: "gollm", Name: "gollm-api", BaseURL: "http://localhost:3001/v1", APIKey: "unified"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Engine != "tavily-search" || len(paths) != 1 || paths[0] != "/v1/search Bearer unified" {
		t.Fatalf("resp=%+v paths=%v", resp, paths)
	}
}

func TestRelayFromEnvironment(t *testing.T) {
	m, srv := testModule(map[string]string{
		"FREELLMAPI_BASE_URL": "http://localhost:3001", "FREELLMAPI_API_KEY": "freellmapi-x",
	}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/search" {
			t.Errorf("path = %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"results":[{"title":"R","url":"https://example.com","content":"c"}],"engine":"exa-search"}`)
	})
	defer srv.Close()
	resp, err := m.SearchWeb(context.Background(), module.SearchRequest{Query: "q"})
	if err != nil || resp.Engine != "exa-search" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

func TestKeylessParallelAndKeenable(t *testing.T) {
	// No keys at all: Parallel (anonymous MCP) answers first.
	m, srv := testModule(nil, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"results\":[{\"title\":\"P\",\"url\":\"https://example.com\",\"excerpts\":[\"ex\"]}]}"}]}}`)
			return
		}
		t.Errorf("unexpected path %s", r.URL.Path)
	})
	defer srv.Close()
	resp, err := m.SearchWeb(context.Background(), module.SearchRequest{Query: "q"})
	if err != nil || resp.Engine != "parallel" || resp.Results[0].Content != "ex" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}

	// Parallel down: Keenable public endpoint answers.
	m2, srv2 := testModule(nil, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search/public" {
			fmt.Fprint(w, `{"results":[{"title":"K","url":"https://example.com","snippet":"snip"}]}`)
			return
		}
		w.WriteHeader(500)
	})
	defer srv2.Close()
	resp, err = m2.SearchWeb(context.Background(), module.SearchRequest{Query: "q"})
	if err != nil || resp.Engine != "keenable" || resp.Results[0].Content != "snip" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

func TestAllFailAggregatedError(t *testing.T) {
	m, srv := testModule(map[string]string{"TAVILY_API_KEY": "tv", "BRAVE_API_KEY": "br"},
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(402)
			fmt.Fprint(w, `{"message":"quota spent"}`)
		})
	defer srv.Close()
	_, err := m.SearchWeb(context.Background(), module.SearchRequest{Query: "q"})
	if err == nil {
		t.Fatal("want error")
	}
	for _, want := range []string{"Tavily: HTTP 402", "Brave: HTTP 402", "Parallel", "Keenable"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "tv") && strings.Contains(err.Error(), "Bearer") {
		t.Errorf("error leaks key material: %q", err)
	}
}

func TestCooldownDurations(t *testing.T) {
	m := New()
	now := time.Now()
	m.now = func() time.Time { return now }
	m.coolDown("a", &engineError{status: 401})
	m.coolDown("b", &engineError{status: 402})
	m.coolDown("c", &engineError{status: 429})
	if until, ok := m.coolingDown("a"); !ok || until.Sub(now) != time.Hour {
		t.Errorf("401 cooldown = %v %v", until, ok)
	}
	if until, ok := m.coolingDown("b"); !ok || until.Sub(now) != 12*time.Hour {
		t.Errorf("402 cooldown = %v %v", until, ok)
	}
	if until, ok := m.coolingDown("c"); !ok || until.Sub(now) != time.Minute {
		t.Errorf("429 cooldown = %v %v", until, ok)
	}
}

func TestEngineParsing(t *testing.T) {
	cases := []struct {
		id, envVar, body, wantTitle, wantContent string
	}{
		{"tavily", "TAVILY_API_KEY", `{"answer":"ans","results":[{"title":"T","url":"https://e.com","content":"c"}]}`, "T", "c"},
		{"exa", "EXA_API_KEY", `{"results":[{"title":"T","url":"https://e.com","text":"c"}]}`, "T", "c"},
		{"firecrawl", "FIRECRAWL_API_KEY", `{"data":{"web":[{"title":"T","url":"https://e.com","description":"c"}]}}`, "T", "c"},
		{"linkup", "LINKUP_API_KEY", `{"results":[{"type":"text","name":"T","url":"https://e.com","content":"c"}]}`, "T", "c"},
		{"parallel", "PARALLEL_API_KEY", `{"results":[{"title":"T","url":"https://e.com","excerpts":["c"]}]}`, "T", "c"},
		{"keenable", "KEENABLE_API_KEY", `{"results":[{"title":"T","url":"https://e.com","snippet":"c"}]}`, "T", "c"},
		{"brave", "BRAVE_API_KEY", `{"web":{"results":[{"title":"T","url":"https://e.com","description":"c"}]}}`, "T", "c"},
		{"serpsearch", "SERPSEARCH_API_KEY", `{"organic_results":[{"title":"T","url":"https://e.com","description":"c"}]}`, "T", "c"},
		{"tinyfish", "TINYFISH_API_KEY", `{"results":[{"title":"T","url":"https://e.com","snippet":"c"}]}`, "T", "c"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			// Only this engine has a key; keyless engines are
			// pointed at the same server but come later in the
			// chain for parallel/keenable cases with a key set.
			m, srv := testModule(map[string]string{tc.envVar: "k"},
				func(w http.ResponseWriter, r *http.Request) {
					// Keyless engines ahead in the chain fail so
					// the engine under test is the one answering.
					if (r.URL.Path == "/mcp" && tc.id != "parallel") ||
						(r.URL.Path == "/search/public" && tc.id != "keenable") {
						w.WriteHeader(500)
						return
					}
					fmt.Fprint(w, tc.body)
				})
			defer srv.Close()
			resp, err := m.SearchWeb(context.Background(), module.SearchRequest{Query: "q"})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Engine != tc.id || len(resp.Results) != 1 ||
				resp.Results[0].Title != tc.wantTitle || resp.Results[0].Content != tc.wantContent {
				t.Fatalf("resp = %+v", resp)
			}
		})
	}
}
