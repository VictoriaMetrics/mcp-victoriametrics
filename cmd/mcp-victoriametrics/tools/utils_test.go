package tools

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/VictoriaMetrics/mcp-victoriametrics/cmd/mcp-victoriametrics/config"
)

// TestGetTextBodyForRequest tests the GetTextBodyForRequest function
func TestGetTextBodyForRequest(t *testing.T) {
	// Save the original HTTP client
	originalClient := http.DefaultClient

	// Create a mock HTTP client
	http.DefaultClient = &http.Client{
		Transport: &mockTransport{
			response: &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString("test response")),
			},
		},
	}
	defer func() { http.DefaultClient = originalClient }()

	// InitConfig picks up the mocked http.DefaultClient unless a custom CA or cloud mode is inherited
	t.Setenv("VM_INSTANCE_ENTRYPOINT", "http://example.com")
	t.Setenv("VM_INSTANCE_TYPE", "single")
	t.Setenv("VM_INSTANCE_CA_CERT", "")
	t.Setenv("VM_INSTANCE_CA_CERT_FILE", "")
	t.Setenv("VMC_API_KEY", "")
	cfg, err := config.InitConfig()
	if err != nil {
		t.Fatalf("Failed to init config: %v", err)
	}

	// Create a test request
	req, err := http.NewRequest(http.MethodGet, "http://example.com", nil)
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}

	// Call the function
	result := GetTextBodyForRequest(req, cfg)

	// Check the result
	if result.IsError {
		t.Error("Expected no error, got an error result")
	}

	// Extract the text content from the result
	if len(result.Content) == 0 {
		t.Fatal("Expected content in result, got empty content")
	}

	textContent, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatal("Expected TextContent, got different content type")
	}

	if textContent.Text != "test response" {
		t.Errorf("Expected 'test response', got: %s", textContent.Text)
	}
}

// mockTransport is a mock implementation of http.RoundTripper
type mockTransport struct {
	response *http.Response
	err      error
}

func (m *mockTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return m.response, m.err
}

// TestGetTextBodyForRequestError tests the error handling in GetTextBodyForRequest
func TestGetTextBodyForRequestError(t *testing.T) {
	// Save the original HTTP client
	originalClient := http.DefaultClient

	// Create a mock HTTP client that returns an error
	http.DefaultClient = &http.Client{
		Transport: &mockTransport{
			response: &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       io.NopCloser(bytes.NewBufferString("error message")),
			},
		},
	}
	defer func() { http.DefaultClient = originalClient }()

	// InitConfig picks up the mocked http.DefaultClient unless a custom CA or cloud mode is inherited
	t.Setenv("VM_INSTANCE_ENTRYPOINT", "http://example.com")
	t.Setenv("VM_INSTANCE_TYPE", "single")
	t.Setenv("VM_INSTANCE_CA_CERT", "")
	t.Setenv("VM_INSTANCE_CA_CERT_FILE", "")
	t.Setenv("VMC_API_KEY", "")
	cfg, err := config.InitConfig()
	if err != nil {
		t.Fatalf("Failed to init config: %v", err)
	}

	// Create a test request
	req, err := http.NewRequest(http.MethodGet, "http://example.com", nil)
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}

	// Call the function
	result := GetTextBodyForRequest(req, cfg)

	// Check the result
	if !result.IsError {
		t.Fatal("Expected an error result, got success")
	}
	if len(result.Content) == 0 {
		t.Fatal("Expected content in result, got empty content")
	}
	textContent, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatal("Expected TextContent, got different content type")
	}
	if want := "unexpected response status code 500: error message"; textContent.Text != want {
		t.Errorf("Expected %q, got: %q", want, textContent.Text)
	}
}

// TestGetTextBodyForRequestMaxResponseSize tests that GetTextBodyForRequest enforces MCP_MAX_RESPONSE_SIZE
func TestGetTextBodyForRequestMaxResponseSize(t *testing.T) {
	testCases := []struct {
		name            string
		maxResponseSize string
		status          int
		bodySize        int
		expectError     bool
		expectErrorText []string
		exactErrorText  string
	}{
		{
			name:            "body below the limit",
			maxResponseSize: "16",
			status:          http.StatusOK,
			bodySize:        15,
		},
		{
			name:            "body of exactly the limit",
			maxResponseSize: "16",
			status:          http.StatusOK,
			bodySize:        16,
		},
		{
			name:            "body above the limit",
			maxResponseSize: "16",
			status:          http.StatusOK,
			bodySize:        17,
			expectError:     true,
			expectErrorText: []string{"16 bytes", "MCP_MAX_RESPONSE_SIZE", "selector", "time range", "`limit`"},
		},
		{
			name:            "limit disabled",
			maxResponseSize: "0",
			status:          http.StatusOK,
			bodySize:        1 << 20,
		},
		{
			name:            "error status above the limit",
			maxResponseSize: "16",
			status:          http.StatusBadRequest,
			bodySize:        64,
			expectError:     true,
			exactErrorText:  "unexpected response status code 400: " + strings.Repeat("x", 17),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VM_INSTANCE_ENTRYPOINT", "http://example.com")
			t.Setenv("VM_INSTANCE_TYPE", "single")
			t.Setenv("MCP_MAX_RESPONSE_SIZE", tc.maxResponseSize)
			cfg, err := config.InitConfig()
			if err != nil {
				t.Fatalf("Failed to init config: %v", err)
			}

			body := strings.Repeat("x", tc.bodySize)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()

			req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
			if err != nil {
				t.Fatalf("Failed to create request: %v", err)
			}

			result := GetTextBodyForRequest(req, cfg)
			if result.IsError != tc.expectError {
				t.Fatalf("Expected IsError=%v, got %v: %+v", tc.expectError, result.IsError, result.Content)
			}
			if len(result.Content) == 0 {
				t.Fatal("Expected content in result, got empty content")
			}
			textContent, ok := result.Content[0].(mcp.TextContent)
			if !ok {
				t.Fatal("Expected TextContent, got different content type")
			}
			if !tc.expectError {
				if textContent.Text != body {
					t.Errorf("Expected the full %d-byte body, got %d bytes", len(body), len(textContent.Text))
				}
				return
			}
			for _, want := range tc.expectErrorText {
				if !strings.Contains(textContent.Text, want) {
					t.Errorf("Expected error text to contain %q, got: %s", want, textContent.Text)
				}
			}
			if tc.exactErrorText != "" && textContent.Text != tc.exactErrorText {
				t.Errorf("Expected error text %q, got: %q", tc.exactErrorText, textContent.Text)
			}
		})
	}
}

// TestGetToolReqParam tests the GetToolReqParam function
func TestGetToolReqParam(t *testing.T) {
	// Test cases
	testCases := []struct {
		name          string
		args          map[string]any
		param         string
		required      bool
		expectedValue string
		expectError   bool
	}{
		{
			name:          "Valid string parameter",
			args:          map[string]any{"test": "value"},
			param:         "test",
			required:      true,
			expectedValue: "value",
			expectError:   false,
		},
		{
			name:          "Missing required parameter",
			args:          map[string]any{},
			param:         "test",
			required:      true,
			expectedValue: "",
			expectError:   true,
		},
		{
			name:          "Missing optional parameter",
			args:          map[string]any{},
			param:         "test",
			required:      false,
			expectedValue: "",
			expectError:   false,
		},
		{
			name:          "Wrong type parameter",
			args:          map[string]any{"test": 123},
			param:         "test",
			required:      true,
			expectedValue: "",
			expectError:   true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Create a mock tool request
			tcr := mcp.CallToolRequest{}
			tcr.Params.Arguments = tc.args

			// Call the function
			value, err := GetToolReqParam[string](tcr, tc.param, tc.required)

			// Check the result
			if tc.expectError && err == nil {
				t.Error("Expected an error, got nil")
			}
			if !tc.expectError && err != nil {
				t.Errorf("Expected no error, got: %v", err)
			}
			if value != tc.expectedValue {
				t.Errorf("Expected '%s', got: '%s'", tc.expectedValue, value)
			}
		})
	}
}

// TestGetToolReqParamFloat tests the GetToolReqParam function with float64 type
func TestGetToolReqParamFloat(t *testing.T) {
	// Create a mock tool request
	tcr := mcp.CallToolRequest{}
	tcr.Params.Arguments = map[string]any{
		"float": 123.45,
	}

	// Call the function
	value, err := GetToolReqParam[float64](tcr, "float", true)

	// Check the result
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}
	if value != 123.45 {
		t.Errorf("Expected 123.45, got: %f", value)
	}
}

// TestGetToolReqParamBool tests the GetToolReqParam function with bool type
func TestGetToolReqParamBool(t *testing.T) {
	// Create a mock tool request
	tcr := mcp.CallToolRequest{}
	tcr.Params.Arguments = map[string]any{
		"bool": true,
	}

	// Call the function
	value, err := GetToolReqParam[bool](tcr, "bool", true)

	// Check the result
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}
	if !value {
		t.Error("Expected true, got false")
	}
}

// TestGetToolReqParamStringSlice tests the GetToolReqParam function with []string type
func TestGetToolReqParamStringSlice(t *testing.T) {
	// Create a mock tool request
	tcr := mcp.CallToolRequest{}
	tcr.Params.Arguments = map[string]any{
		"slice": []string{"a", "b", "c"},
	}

	// Call the function
	value, err := GetToolReqParam[[]string](tcr, "slice", true)

	// Check the result
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}
	if len(value) != 3 || value[0] != "a" || value[1] != "b" || value[2] != "c" {
		t.Errorf("Expected [a b c], got: %v", value)
	}
}

// TestGetSelectURLWithDefaultTenant tests that getSelectURL uses default tenant from config
func TestGetSelectURLWithDefaultTenant(t *testing.T) {
	originalEntrypoint := os.Getenv("VM_INSTANCE_ENTRYPOINT")
	originalInstanceType := os.Getenv("VM_INSTANCE_TYPE")
	originalDefaultTenantID := os.Getenv("VM_DEFAULT_TENANT_ID")

	defer func() {
		os.Setenv("VM_INSTANCE_ENTRYPOINT", originalEntrypoint)
		os.Setenv("VM_INSTANCE_TYPE", originalInstanceType)
		os.Setenv("VM_DEFAULT_TENANT_ID", originalDefaultTenantID)
	}()

	testCases := []struct {
		name            string
		instanceType    string
		defaultTenantID string
		requestTenant   any
		expectedURL     string
	}{
		{
			name:            "Cluster mode with default tenant from config",
			instanceType:    "cluster",
			defaultTenantID: "123",
			requestTenant:   "",
			expectedURL:     "http://example.com/select/123/prometheus/api/v1/query",
		},
		{
			name:            "Cluster mode with default tenant 0",
			instanceType:    "cluster",
			defaultTenantID: "0",
			requestTenant:   "",
			expectedURL:     "http://example.com/select/0/prometheus/api/v1/query",
		},
		{
			name:            "Cluster mode with accountID:projectID format",
			instanceType:    "cluster",
			defaultTenantID: "100:200",
			requestTenant:   "",
			expectedURL:     "http://example.com/select/100:200/prometheus/api/v1/query",
		},
		{
			name:            "Cluster mode with request tenant overrides config default",
			instanceType:    "cluster",
			defaultTenantID: "123",
			requestTenant:   "456",
			expectedURL:     "http://example.com/select/456/prometheus/api/v1/query",
		},
		{
			name:            "Cluster mode with empty config default uses 0",
			instanceType:    "cluster",
			defaultTenantID: "",
			requestTenant:   "",
			expectedURL:     "http://example.com/select/0/prometheus/api/v1/query",
		},
		{
			name:            "Cluster mode with numeric request tenant",
			instanceType:    "cluster",
			defaultTenantID: "123",
			requestTenant:   float64(456),
			expectedURL:     "http://example.com/select/456/prometheus/api/v1/query",
		},
		{
			name:            "Single mode ignores tenant",
			instanceType:    "single",
			defaultTenantID: "123",
			requestTenant:   "",
			expectedURL:     "http://example.com/api/v1/query",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Set environment variables for this test case
			os.Setenv("VM_INSTANCE_ENTRYPOINT", "http://example.com")
			os.Setenv("VM_INSTANCE_TYPE", tc.instanceType)
			os.Setenv("VM_DEFAULT_TENANT_ID", tc.defaultTenantID)

			cfg, err := config.InitConfig()
			if err != nil {
				t.Fatalf("Failed to create config: %v", err)
			}

			tcr := mcp.CallToolRequest{}
			if tc.requestTenant != nil && tc.requestTenant != "" {
				tcr.Params.Arguments = map[string]any{"tenant": tc.requestTenant}
			}

			url, err := getSelectURL(context.Background(), cfg, tcr, "api", "v1", "query")
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			if url != tc.expectedURL {
				t.Errorf("Expected URL %q, got %q", tc.expectedURL, url)
			}
		})
	}
}

func TestGetToolReqTenantParam(t *testing.T) {
	tests := []struct {
		name          string
		args          map[string]any
		expectedValue string
		expectError   bool
	}{
		{name: "string account", args: map[string]any{"tenant": "100"}, expectedValue: "100"},
		{name: "string account and project", args: map[string]any{"tenant": "100:200"}, expectedValue: "100:200"},
		{name: "numeric tenant", args: map[string]any{"tenant": float64(123)}, expectedValue: "123"},
		{name: "numeric zero tenant", args: map[string]any{"tenant": float64(0)}, expectedValue: "0"},
		{name: "large numeric tenant", args: map[string]any{"tenant": float64(421598)}, expectedValue: "421598"},
		{name: "missing tenant", expectedValue: ""},
		{name: "empty string tenant", args: map[string]any{"tenant": ""}, expectedValue: ""},
		{name: "fractional numeric tenant", args: map[string]any{"tenant": 1.5}, expectError: true},
		{name: "negative numeric tenant", args: map[string]any{"tenant": float64(-1)}, expectError: true},
		{name: "numeric tenant out of range", args: map[string]any{"tenant": float64(1 << 33)}, expectError: true},
		{name: "malformed string tenant", args: map[string]any{"tenant": "abc"}, expectError: true},
		{name: "string tenant with too many parts", args: map[string]any{"tenant": "1:2:3"}, expectError: true},
		{name: "invalid tenant type", args: map[string]any{"tenant": true}, expectError: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			tcr := mcp.CallToolRequest{}
			tcr.Params.Arguments = test.args

			value, err := GetToolReqTenantParam(tcr)
			if test.expectError {
				if err == nil {
					t.Fatalf("Expected an error, got value %q", value)
				}
				return
			}
			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			if value != test.expectedValue {
				t.Errorf("Expected %q, got %q", test.expectedValue, value)
			}
		})
	}
}

func TestTTLCache(t *testing.T) {
	var c ttlCache[string]

	if _, ok := c.get("a"); ok {
		t.Fatalf("unexpected hit in an empty cache")
	}

	c.set("a", "1", 0)
	if _, ok := c.get("a"); ok {
		t.Fatalf("zero ttl must not store the entry")
	}

	c.set("a", "1", time.Minute)
	if v, ok := c.get("a"); !ok || v != "1" {
		t.Fatalf("unexpected result for a fresh entry: %q, %v", v, ok)
	}

	// Expire the entry: it must not be returned, and the next set must remove it.
	c.mu.Lock()
	e := c.items["a"]
	e.expiresAt = time.Now().Add(-time.Second)
	c.items["a"] = e
	c.mu.Unlock()

	if _, ok := c.get("a"); ok {
		t.Fatalf("expired entry must not be returned")
	}
	c.set("b", "2", time.Minute)
	if _, ok := c.items["a"]; ok {
		t.Fatalf("expired entry must be removed on set")
	}
	if v, ok := c.get("b"); !ok || v != "2" {
		t.Fatalf("unexpected result for a fresh entry: %q, %v", v, ok)
	}
}

func TestTTLCacheLoad(t *testing.T) {
	var c ttlCache[string]
	ctx := context.Background()

	// Errors are not cached.
	if _, err := c.load(ctx, "a", time.Minute, func(context.Context) (string, error) { return "", errors.New("boom") }); err == nil {
		t.Fatalf("expected an error")
	}
	if _, ok := c.get("a"); ok {
		t.Fatalf("failed fetch must not be cached")
	}

	// Concurrent misses share a single fetch call.
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	fetch := func(context.Context) (string, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return "1", nil
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := c.load(ctx, "a", time.Minute, fetch)
			if err != nil || v != "1" {
				t.Errorf("unexpected result: %q, %v", v, err)
			}
		}()
	}
	<-started
	// Give the other goroutines time to join the fetch in flight.
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("expected a single fetch call, got %d", n)
	}

	// A hit doesn't call fetch.
	v, err := c.load(ctx, "a", time.Minute, func(context.Context) (string, error) { return "2", nil })
	if err != nil || v != "1" {
		t.Fatalf("unexpected result for a cached entry: %q, %v", v, err)
	}

	// An entry is deleted only if its value matches, and is fetched again after that.
	c.deleteIf("a", func(v string) bool { return v == "other" })
	if _, ok := c.get("a"); !ok {
		t.Fatalf("entry with another value must be kept")
	}
	c.deleteIf("a", func(v string) bool { return v == "1" })
	v, err = c.load(ctx, "a", time.Minute, func(context.Context) (string, error) { return "2", nil })
	if err != nil || v != "2" {
		t.Fatalf("unexpected result after delete: %q, %v", v, err)
	}

	// A caller that goes away mid-fetch gets its own error and doesn't fail the fetch for the others.
	started = make(chan struct{})
	release = make(chan struct{})
	slowFetch := func(fetchCtx context.Context) (string, error) {
		close(started)
		<-release
		return "3", fetchCtx.Err()
	}
	firstCtx, cancelFirst := context.WithCancel(ctx)
	firstErr := make(chan error, 1)
	go func() {
		_, err := c.load(firstCtx, "b", time.Minute, slowFetch)
		firstErr <- err
	}()
	<-started
	secondRes := make(chan string, 1)
	go func() {
		v, err := c.load(ctx, "b", time.Minute, slowFetch)
		if err != nil {
			t.Errorf("unexpected error for the caller that stays: %v", err)
		}
		secondRes <- v
	}()
	// Give the second caller time to join the fetch in flight.
	time.Sleep(50 * time.Millisecond)
	cancelFirst()
	if err := <-firstErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for the canceled caller, got: %v", err)
	}
	close(release)
	if v := <-secondRes; v != "3" {
		t.Fatalf("unexpected result for the caller that stays: %q", v)
	}
}

// TestGetTextBodyForRequestEvictsCloudToken tests that the cached access token is dropped
// only when the deployment rejects a request sent with exactly that token.
func TestGetTextBodyForRequestEvictsCloudToken(t *testing.T) {
	t.Setenv("VM_INSTANCE_ENTRYPOINT", "http://example.com")
	t.Setenv("VM_INSTANCE_TYPE", "single")
	cfg, err := config.InitConfig()
	if err != nil {
		t.Fatalf("Failed to init config: %v", err)
	}

	testCases := []struct {
		name        string
		status      int
		sentToken   string
		expectEvict bool
	}{
		{name: "ok", status: http.StatusOK, sentToken: "secret", expectEvict: false},
		{name: "server error", status: http.StatusInternalServerError, sentToken: "secret", expectEvict: false},
		{name: "unauthorized", status: http.StatusUnauthorized, sentToken: "secret", expectEvict: true},
		// The token is valid, but isn't allowed to do the request: a fresh copy wouldn't help.
		{name: "forbidden", status: http.StatusForbidden, sentToken: "secret", expectEvict: false},
		// The cache already holds a newer token than the rejected one.
		{name: "unauthorized with a stale token", status: http.StatusUnauthorized, sentToken: "old-secret", expectEvict: false},
		// The request was not authorized with a bearer token.
		{name: "unauthorized without a token", status: http.StatusUnauthorized, sentToken: "", expectEvict: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()

			const key = "test-api-key/test-deployment"
			const otherKey = "other-api-key/test-deployment"
			for _, k := range []string{key, otherKey} {
				cloudAccessTokenCache.set(k, "secret", time.Minute)
				cloudDeploymentInfoCache.set(k, cloudDeploymentInfo{accessEndpoint: srv.URL}, time.Minute)
			}
			defer func() {
				cloudAccessTokenCache.mu.Lock()
				clear(cloudAccessTokenCache.items)
				cloudAccessTokenCache.mu.Unlock()
				cloudDeploymentInfoCache.mu.Lock()
				clear(cloudDeploymentInfoCache.items)
				cloudDeploymentInfoCache.mu.Unlock()
			}()

			ctx := context.WithValue(context.Background(), cloudCacheKeyCtx{}, key)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
			if err != nil {
				t.Fatalf("Failed to create request: %v", err)
			}
			if tc.sentToken != "" {
				req.Header.Set("Authorization", "Bearer "+tc.sentToken)
			}
			GetTextBodyForRequest(req, cfg)

			if _, ok := cloudAccessTokenCache.get(key); ok == tc.expectEvict {
				t.Fatalf("expectEvict=%v, got tokenCached=%v", tc.expectEvict, ok)
			}
			if _, ok := cloudDeploymentInfoCache.get(key); !ok {
				t.Fatalf("deployment details must be kept")
			}
			if _, ok := cloudAccessTokenCache.get(otherKey); !ok {
				t.Fatalf("token of another caller must be kept")
			}
		})
	}
}
