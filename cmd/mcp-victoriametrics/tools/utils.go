package tools

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/VictoriaMetrics/VictoriaMetrics/lib/auth"
	vmcloud "github.com/VictoriaMetrics/victoriametrics-cloud-api-go/v1"

	"github.com/VictoriaMetrics/mcp-victoriametrics/cmd/mcp-victoriametrics/config"
)

func CreateSelectRequest(ctx context.Context, cfg *config.Config, tcr mcp.CallToolRequest, path ...string) (*http.Request, error) {
	ctx = withCloudCacheKey(ctx, cfg, tcr)
	selectURL, err := getSelectURL(ctx, cfg, tcr, path...)
	if err != nil {
		return nil, fmt.Errorf("failed to get select URL: %v", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, selectURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %v", err)
	}
	bearerToken, err := getBearerToken(ctx, cfg, tcr)
	if err != nil {
		return nil, fmt.Errorf("failed to get bearer token: %v", err)
	}
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", bearerToken))

	// Add custom headers from configuration
	for key, value := range cfg.CustomHeaders() {
		req.Header.Set(key, value)
	}

	// Apply passthrough headers from the incoming MCP request
	for _, name := range cfg.PassthroughHeaders() {
		if value := tcr.Header.Get(name); value != "" {
			req.Header.Set(name, value)
		}
	}

	return req, nil
}

func CreateAdminRequest(ctx context.Context, cfg *config.Config, tcr mcp.CallToolRequest, path ...string) (*http.Request, error) {
	ctx = withCloudCacheKey(ctx, cfg, tcr)
	selectURL, err := getRootURL(ctx, cfg, tcr, path...)
	if err != nil {
		return nil, fmt.Errorf("failed to get select URL: %v", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, selectURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %v", err)
	}
	bearerToken, err := getBearerToken(ctx, cfg, tcr)
	if err != nil {
		return nil, fmt.Errorf("failed to get bearer token: %v", err)
	}
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", bearerToken))

	// Add custom headers from configuration
	for key, value := range cfg.CustomHeaders() {
		req.Header.Set(key, value)
	}

	// Apply passthrough headers from the incoming MCP request
	for _, name := range cfg.PassthroughHeaders() {
		if value := tcr.Header.Get(name); value != "" {
			req.Header.Set(name, value)
		}
	}

	return req, nil
}

type cloudDeploymentInfo struct {
	accessEndpoint string
	deploymentType vmcloud.DeploymentType
}

// The caches of the cloud API answers. Their TTL is the maximum time a revoked or expired API key,
// or a rotated access token, keeps working.
var (
	cloudAccessTokenCache    ttlCache[string]
	cloudDeploymentInfoCache ttlCache[cloudDeploymentInfo]
)

// cloudCacheKey returns the key of the cloud caches for the given caller and deployment.
func cloudCacheKey(cfg *config.Config, deploymentID string, tcr mcp.CallToolRequest) string {
	apiKey := ""
	if cfg.IsCloudSharedInstance() {
		apiKey = tcr.Header.Get(vmcloud.AccessTokenHeader)
	}
	return fmt.Sprintf("%s/%s", apiKey, deploymentID)
}

type cloudCacheKeyCtx struct{}

// withCloudCacheKey remembers the cloud cache key of the tool call in the context,
// so the cached access token can be evicted if the deployment rejects it.
func withCloudCacheKey(ctx context.Context, cfg *config.Config, tcr mcp.CallToolRequest) context.Context {
	if !cfg.IsCloud() {
		return ctx
	}
	deploymentID, _ := GetToolReqParam[string](tcr, "deployment_id", false)
	if deploymentID == "" {
		return ctx
	}
	return context.WithValue(ctx, cloudCacheKeyCtx{}, cloudCacheKey(cfg, deploymentID, tcr))
}

// evictRejectedCloudToken removes the cached access token of the tool call, so the next call
// gets a fresh one from the cloud API. The token is removed only if it is the one sent in req:
// a token cached by a concurrent call in the meantime, or a request authorized by custom
// or passthrough headers, leaves the cache untouched. Deployment details are kept,
// since a rejected token says nothing about them.
func evictRejectedCloudToken(req *http.Request) {
	key, ok := req.Context().Value(cloudCacheKeyCtx{}).(string)
	if !ok {
		return
	}
	rejected, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return
	}
	cloudAccessTokenCache.deleteIf(key, func(cached string) bool {
		return cached == rejected
	})
}

func getCloudDeploymentInfo(ctx context.Context, cfg *config.Config, deploymentID string, tcr mcp.CallToolRequest) (cloudDeploymentInfo, error) {
	if cfg.IsCloudSharedInstance() {
		ctx = withCloudAccessKey(ctx, tcr)
	}
	return cloudDeploymentInfoCache.load(ctx, cloudCacheKey(cfg, deploymentID, tcr), cfg.CloudCacheTTL(), func(ctx context.Context) (cloudDeploymentInfo, error) {
		dd, err := cfg.VMC().GetDeploymentDetails(ctx, deploymentID)
		if err != nil {
			return cloudDeploymentInfo{}, fmt.Errorf("failed to get deployment details: %v", err)
		}
		if dd.Type != vmcloud.DeploymentTypeSingleNode && dd.Type != vmcloud.DeploymentTypeCluster {
			return cloudDeploymentInfo{}, fmt.Errorf("unsupported deployment type %s for deployment %s", dd.Type, deploymentID)
		}
		if dd.AccessEndpoint == "" {
			return cloudDeploymentInfo{}, fmt.Errorf("deployment %s has no access endpoint", deploymentID)
		}
		return cloudDeploymentInfo{
			accessEndpoint: dd.AccessEndpoint,
			deploymentType: dd.Type,
		}, nil
	})
}

func getBearerToken(ctx context.Context, cfg *config.Config, tcr mcp.CallToolRequest) (string, error) {
	if !cfg.IsCloud() {
		return cfg.BearerToken(), nil
	}

	deploymentID, err := GetToolReqParam[string](tcr, "deployment_id", true)
	if err != nil {
		return "", fmt.Errorf("failed to get deployment_id parameter: %v", err)
	}
	if deploymentID == "" {
		return "", fmt.Errorf("deployment_id parameter is required for cloud mode")
	}
	if cfg.IsCloudSharedInstance() {
		ctx = withCloudAccessKey(ctx, tcr)
	}
	return cloudAccessTokenCache.load(ctx, cloudCacheKey(cfg, deploymentID, tcr), cfg.CloudCacheTTL(), func(ctx context.Context) (string, error) {
		at, err := cfg.VMC().ListDeploymentAccessTokens(ctx, deploymentID)
		if err != nil {
			return "", fmt.Errorf("failed to list deployment access tokens: %v", err)
		}
		if len(at) == 0 {
			return "", fmt.Errorf("no access tokens found for deployment %s", deploymentID)
		}
		for _, t := range at {
			if t.Type == vmcloud.AccessModeWrite {
				continue // Skip write only tokens
			}
			if t.TenantID != "" {
				continue // Skip tokens with specific tenant ID
			}
			token, err := cfg.VMC().RevealDeploymentAccessToken(ctx, deploymentID, t.ID)
			if err != nil {
				return "", fmt.Errorf("failed to reveal access token for deployment %s: %v", deploymentID, err)
			}
			return token.Secret, nil
		}
		return "", fmt.Errorf("no read access tokens found for deployment %s", deploymentID)
	})
}

func getRootURL(ctx context.Context, cfg *config.Config, tcr mcp.CallToolRequest, path ...string) (string, error) {
	entrypointURL := cfg.EntryPointURL()
	if cfg.IsCloud() {
		deploymentID, err := GetToolReqParam[string](tcr, "deployment_id", cfg.IsCloud())
		if err != nil {
			return "", fmt.Errorf("failed to get deployment_id parameter: %v", err)
		}
		if deploymentID == "" {
			return "", fmt.Errorf("deployment_id parameter is required for cloud mode")
		}
		info, err := getCloudDeploymentInfo(ctx, cfg, deploymentID, tcr)
		if err != nil {
			return "", fmt.Errorf("failed to get cloud deployment info: %v", err)
		}
		entrypointURL, err = url.Parse(info.accessEndpoint)
		if err != nil {
			return "", fmt.Errorf("failed to parse deployment entry point URL: %v", err)
		}
	}
	return entrypointURL.JoinPath(path...).String(), nil
}

func getSelectURL(ctx context.Context, cfg *config.Config, tcr mcp.CallToolRequest, path ...string) (string, error) {
	var err error
	deploymentID := ""
	entrypointURL := cfg.EntryPointURL()
	isSingle := cfg.IsSingle()

	// Cloud mode
	if cfg.IsCloud() {
		deploymentID, err = GetToolReqParam[string](tcr, "deployment_id", cfg.IsCloud())
		if err != nil {
			return "", fmt.Errorf("failed to get deployment_id parameter: %v", err)
		}
		if deploymentID == "" {
			return "", fmt.Errorf("deployment_id parameter is required for cloud mode")
		}
		info, err := getCloudDeploymentInfo(ctx, cfg, deploymentID, tcr)
		if err != nil {
			return "", fmt.Errorf("failed to get cloud deployment info: %v", err)
		}
		entrypointURL, err = url.Parse(info.accessEndpoint)
		if err != nil {
			return "", fmt.Errorf("failed to parse deployment entry point URL: %v", err)
		}
		isSingle = info.deploymentType == vmcloud.DeploymentTypeSingleNode
	}

	// Single node
	if isSingle {
		return entrypointURL.JoinPath(path...).String(), nil
	}

	// Cluster mode
	tenant, err := GetToolReqTenantParam(tcr)
	if err != nil {
		return "", fmt.Errorf("failed to get tenant parameter: %v", err)
	}
	if tenant == "" {
		tenant = cfg.DefaultTenantID()
	}
	args := []string{"select", tenant, "prometheus"}
	return entrypointURL.JoinPath(append(args, path...)...).String(), nil
}

func GetTextBodyForRequest(req *http.Request, cfg *config.Config, f ...func(s string) (string, error)) *mcp.CallToolResult {
	resp, err := cfg.HTTPClient().Do(req)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to do request: %v", err))
	}
	defer func() { _ = resp.Body.Close() }()
	maxSize := cfg.MaxResponseSize()
	var bodyReader io.Reader = resp.Body
	if maxSize > 0 {
		// Read one byte past the limit to tell a body of exactly maxSize bytes from a larger one.
		bodyReader = io.LimitReader(resp.Body, maxSize+1)
	}
	body, err := io.ReadAll(bodyReader)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to read response body: %v", err))
	}
	if resp.StatusCode == http.StatusUnauthorized {
		// The cached access token may be rotated or revoked.
		// 403 doesn't evict it: the token is valid, but isn't allowed to do the request,
		// so getting the same token again from the cloud API wouldn't help.
		evictRejectedCloudToken(req)
	}
	if resp.StatusCode != http.StatusOK {
		return mcp.NewToolResultError(fmt.Sprintf("unexpected response status code %v: %s", resp.StatusCode, string(body)))
	}
	if maxSize > 0 && int64(len(body)) > maxSize {
		return mcp.NewToolResultError(fmt.Sprintf("response is larger than %d bytes (MCP_MAX_RESPONSE_SIZE); narrow the request with a more specific selector, a shorter time range or a `limit` argument where the tool has one", maxSize))
	}
	result := string(body)
	for _, fn := range f {
		if result, err = fn(result); err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("failed to process response body: %v", err))
		}
	}
	return mcp.NewToolResultText(result)
}

// withTenantParam adds the tenant parameter to the tool input schema.
func withTenantParam(description string) mcp.ToolOption {
	return mcp.WithString("tenant",
		mcp.Title("Tenant name"),
		mcp.Description(description),
		mcp.DefaultString("0"),
		mcp.Pattern(`^([0-9]+)(:[0-9]+)?$`),
	)
}

type ToolReqParamType interface {
	string | float64 | bool | []string | []any
}

func GetToolReqParam[T ToolReqParamType](tcr mcp.CallToolRequest, param string, required bool) (T, error) {
	var value T
	matchArg, ok := tcr.GetArguments()[param]
	if ok {
		value, ok = matchArg.(T)
		if !ok {
			return value, fmt.Errorf("%s has wrong type: %T", param, matchArg)
		}
	} else if required {
		return value, fmt.Errorf("%s param is required", param)
	}
	return value, nil
}

// GetToolReqTenantParam returns the tenant parameter in the `accountID[:projectID]` form.
// Some models pass the tenant as a number despite the string schema, so whole non-negative
// numbers are accepted as well. An absent tenant results in an empty string.
func GetToolReqTenantParam(tcr mcp.CallToolRequest) (string, error) {
	var tenant string
	switch v := tcr.GetArguments()["tenant"].(type) {
	case nil:
		return "", nil
	case string:
		tenant = v
	case float64:
		if v < 0 || v > math.MaxUint32 || v != math.Trunc(v) {
			return "", fmt.Errorf("tenant must be a non-negative integer, got %v", v)
		}
		tenant = strconv.FormatUint(uint64(v), 10)
	default:
		return "", fmt.Errorf("tenant has wrong type: %T", v)
	}
	if tenant == "" {
		return "", nil
	}
	token, err := auth.NewToken(tenant)
	if err != nil {
		return "", fmt.Errorf("invalid tenant %q, expected accountID or accountID:projectID: %v", tenant, err)
	}
	return token.String(), nil
}

func withCloudAccessKey(ctx context.Context, tcr mcp.CallToolRequest) context.Context {
	accessKey := tcr.Header.Get(vmcloud.AccessTokenHeader)
	if accessKey != "" {
		ctx = vmcloud.ContextWithDynamicAPIKey(ctx, accessKey)
	}
	return ctx
}

func ptr[T any](v T) *T {
	return &v
}
