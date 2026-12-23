package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/VictoriaMetrics/mcp-victoriametrics/cmd/mcp-victoriametrics/config"
)

func TestStatsToolsQueryArgs(t *testing.T) {
	type handler func(context.Context, *config.Config, mcp.CallToolRequest) (*mcp.CallToolResult, error)
	f := func(name string, h handler, args map[string]any, expected string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			var got url.Values
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.URL.Query()
				_, _ = w.Write([]byte(`{"status":"success"}`))
			}))
			defer server.Close()
			t.Setenv("VM_INSTANCE_ENTRYPOINT", server.URL)
			t.Setenv("VM_INSTANCE_TYPE", "single")
			cfg, err := config.InitConfig()
			if err != nil {
				t.Fatalf("failed to initialize config: %v", err)
			}

			var tcr mcp.CallToolRequest
			tcr.Params.Arguments = args
			result, err := h(context.Background(), cfg, tcr)
			if err != nil || result.IsError {
				t.Fatalf("unexpected error: %v, result: %v", err, result)
			}
			if got.Encode() != expected {
				t.Fatalf("unexpected query args; got %q; want %q", got.Encode(), expected)
			}
		})
	}

	f("metric_statistics without le", toolMetricStatsHandler, map[string]any{}, "")
	f("metric_statistics never queried", toolMetricStatsHandler, map[string]any{"le": float64(0)}, "le=0")
	f("metric_statistics rarely queried", toolMetricStatsHandler, map[string]any{"le": float64(5)}, "le=5")
	f("top_queries without maxLifetime", toolTopQueriesHandler, map[string]any{"topN": float64(3)}, "topN=3")
	f("top_queries with maxLifetime", toolTopQueriesHandler, map[string]any{"topN": float64(3), "maxLifetime": "30s"}, "maxLifetime=30s&topN=3")
}
