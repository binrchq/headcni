package headscale

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"binrc.com/headcni/cmd/daemon/config"
	"binrc.com/headcni/pkg/logging"
	"binrc.com/headcni/pkg/utils"
	"github.com/hashicorp/go-retryablehttp"
	"go.uber.org/zap"
)

// Client 是 Headscale 客户端。
//
// 本文件已对照 headscale v1 API 的 swagger 定义（headscale/v1/headscale.proto）
// 逐项核对字段与路径。相对原始版本的主要修正：
//
//  1. PreAuthKey.User 的类型由 string 改为 User —— swagger 中
//     v1PreAuthKey.user 是完整的 $ref:v1User 对象，原 string 类型会导致
//     JSON 解码失败（无法将 object 解到 string 字段）。
//  2. Node 结构体移除了已废弃字段 ForcedTags/InvalidTags/ValidTags，
//     补齐了新版字段 ApprovedRoutes/AvailableRoutes/SubnetRoutes/Tags。
//  3. DeleteApiKey 补上了 swagger 中要求的 id 查询参数。
//  4. ExpireNode 补上了 expiry / disableExpiry 查询参数。
//  5. 移除了 GetRoutes / DeleteRoute / EnableRoute / DisableRoute /
//     ListAllRoutes 等方法 —— 这些对应的 /api/v1/routes* 路径在当前
//     swagger 中已不存在，新版 headscale 把路由管理收敛到单一接口
//     /api/v1/node/{nodeId}/approve_routes（即 SetApprovedRoutes）。
//  6. 移除了 MoveNode —— /api/v1/node/{nodeId}/user 路径已不存在，
//     新版 API 不再支持把节点迁移到另一个用户。
//  7. GetNodeRoutes 重写为基于 GetNode 读取 Node.ApprovedRoutes /
//     AvailableRoutes / SubnetRoutes 字段，而不是请求一个不存在的
//     /api/v1/node/{nodeId}/routes 路径。
//  8. ApproveRoute 重写为基于 SetApprovedRoutes 实现（读取当前节点的
//     AvailableRoutes/ApprovedRoutes，合并后整体提交），并新增了
//     对称的 RevokeRoute 方法。
type Client struct {
	baseURL         string
	authKey         string
	retryCount      int
	retryableClient *retryablehttp.Client
}

// API 响应结构体
type ListApiKeysResponse struct {
	ApiKeys []ApiKey `json:"apiKeys"`
}

type ApiKey struct {
	ID         string    `json:"id"`
	Prefix     string    `json:"prefix"`
	Expiration time.Time `json:"expiration"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeen   time.Time `json:"lastSeen"`
}

type CreateApiKeyRequest struct {
	Expiration time.Time `json:"expiration,omitempty"`
}

type CreateApiKeyResponse struct {
	ApiKey string `json:"apiKey"`
}

type ExpireApiKeyRequest struct {
	Prefix string `json:"prefix,omitempty"`
	ID     string `json:"id,omitempty"`
}

type ListNodesResponse struct {
	Nodes []Node `json:"nodes"`
}

// Node 对应 swagger 中的 v1Node。
//
// 注意：ForcedTags / InvalidTags / ValidTags 在 swagger 中被显式标注为
// Deprecated（字段编号 18/19/20），已不再返回，因此本结构体不再声明它们；
// 路由与标签信息改为通过 ApprovedRoutes / AvailableRoutes / SubnetRoutes /
// Tags 四个字段获取。
type Node struct {
	ID              string     `json:"id"`
	MachineKey      string     `json:"machineKey"`
	NodeKey         string     `json:"nodeKey"`
	DiscoKey        string     `json:"discoKey"`
	IPAddresses     []string   `json:"ipAddresses"`
	Name            string     `json:"name"`
	User            User       `json:"user"`
	LastSeen        time.Time  `json:"lastSeen"`
	Expiry          time.Time  `json:"expiry"`
	PreAuthKey      PreAuthKey `json:"preAuthKey"`
	CreatedAt       time.Time  `json:"createdAt"`
	RegisterMethod  string     `json:"registerMethod"`
	GivenName       string     `json:"givenName"`
	Online          bool       `json:"online"`
	ApprovedRoutes  []string   `json:"approvedRoutes"`
	AvailableRoutes []string   `json:"availableRoutes"`
	SubnetRoutes    []string   `json:"subnetRoutes"`
	Tags            []string   `json:"tags"`
}

type User struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	CreatedAt     time.Time `json:"createdAt"`
	DisplayName   string    `json:"displayName"`
	Email         string    `json:"email"`
	ProviderID    string    `json:"providerId"`
	Provider      string    `json:"provider"`
	ProfilePicURL string    `json:"profilePicUrl"`
}

// PreAuthKey 对应 swagger 中的 v1PreAuthKey。
//
// 注意：User 字段类型为 User（对象），而不是 string —— swagger 中
// v1PreAuthKey.user 是 $ref:v1User，与 CreatePreAuthKeyRequest.User
// （uint64 形式的字符串 ID）语义不同，不要混用。
type PreAuthKey struct {
	User       User      `json:"user"`
	ID         string    `json:"id"`
	Key        string    `json:"key"`
	Reusable   bool      `json:"reusable"`
	Ephemeral  bool      `json:"ephemeral"`
	Used       bool      `json:"used"`
	Expiration time.Time `json:"expiration"`
	CreatedAt  time.Time `json:"createdAt"`
	AclTags    []string  `json:"aclTags"`
}

type DebugCreateNodeRequest struct {
	User   string   `json:"user"`
	Key    string   `json:"key"`
	Name   string   `json:"name"`
	Routes []string `json:"routes"`
}

type DebugCreateNodeResponse struct {
	Node Node `json:"node"`
}

type RegisterNodeResponse struct {
	Node Node `json:"node"`
}

type GetNodeResponse struct {
	Node Node `json:"node"`
}

// NodeRoutesInfo 是 GetNodeRoutes 的返回类型。
//
// 新版 headscale API 不再提供独立的 /api/v1/node/{nodeId}/routes 路径，
// 路由信息直接附着在 Node 对象上，因此这里通过一次 GetNode 调用聚合出
// 与旧接口语义相近的结构，便于现有调用方迁移。
type NodeRoutesInfo struct {
	ApprovedRoutes  []string `json:"approvedRoutes"`
	AvailableRoutes []string `json:"availableRoutes"`
	SubnetRoutes    []string `json:"subnetRoutes"`
}

type SetTagsRequest struct {
	Tags []string `json:"tags"`
}

type SetTagsResponse struct {
	Node Node `json:"node"`
}

type CreatePreAuthKeyRequest struct {
	User       string    `json:"user"`
	Reusable   bool      `json:"reusable"`
	Ephemeral  bool      `json:"ephemeral"`
	Expiration time.Time `json:"expiration,omitempty"`
	AclTags    []string  `json:"aclTags,omitempty"`
}

type CreatePreAuthKeyResponse struct {
	PreAuthKey PreAuthKey `json:"preAuthKey"`
}

type ExpirePreAuthKeyRequest struct {
	ID string `json:"id"`
}

type ListPreAuthKeysResponse struct {
	PreAuthKeys []PreAuthKey `json:"preAuthKeys"`
}

type ListUsersResponse struct {
	Users []User `json:"users"`
}

type CreateUserRequest struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Email       string `json:"email,omitempty"`
	PictureURL  string `json:"pictureUrl,omitempty"`
}

type CreateUserResponse struct {
	User User `json:"user"`
}

type GetPolicyResponse struct {
	Policy    string    `json:"policy"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type SetPolicyRequest struct {
	Policy string `json:"policy"`
}

type SetPolicyResponse struct {
	Policy    string    `json:"policy"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type AuthApproveRequest struct {
	AuthID string `json:"authId"`
}

type AuthApproveResponse struct{}

type AuthRegisterRequest struct {
	User   string `json:"user"`
	AuthID string `json:"authId"`
}

type AuthRegisterResponse struct {
	Node Node `json:"node"`
}

type AuthRejectRequest struct {
	AuthID string `json:"authId"`
}

type AuthRejectResponse struct{}

type BackfillNodeIPsResponse struct {
	Changes []string `json:"changes"`
}

type SetApprovedRoutesRequest struct {
	Routes []string `json:"routes"`
}

type SetApprovedRoutesResponse struct {
	Node Node `json:"node"`
}

type CheckPolicyRequest struct {
	Policy string `json:"policy"`
}

type CheckPolicyResponse struct{}

type HealthResponse struct {
	DatabaseConnectivity bool `json:"databaseConnectivity"`
}

// 在 NewClient 中配置
func NewClient(cfg *config.HeadscaleConfig) (*Client, error) {
	// 解析超时配置
	timeout := utils.ParseTimeout(cfg.Timeout)

	// 解析重试次数（0 或负数都回退到默认，避免配置缺省时静默禁用重试）
	retries := cfg.Retries
	if retries <= 0 {
		retries = 3 // 默认重试3次
	}

	client := &Client{
		baseURL:         strings.TrimSuffix(cfg.URL, "/"),
		authKey:         cfg.AuthKey,
		retryableClient: newRetryableClient(retries, timeout),
		retryCount:      retries,
	}

	logging.Infof("Headscale client initialized - URL: %s, Timeout: %v, Retries: %d",
		client.baseURL, timeout, retries)

	return client, nil
}

// retryableLogger 适配 zap.SugaredLogger 到 go-retryablehttp 的 Logger 接口
type retryableLogger struct {
	logger *zap.SugaredLogger
}

func (r *retryableLogger) Printf(format string, args ...interface{}) {
	if r.logger != nil {
		r.logger.Infof(format, args...)
	}
}

// 创建默认的重试配置
func newRetryableClient(retries int, timeout time.Duration) *retryablehttp.Client {
	client := retryablehttp.NewClient()

	// 基础重试配置
	client.RetryMax = retries
	client.RetryWaitMin = time.Second
	client.RetryWaitMax = 10 * time.Second

	// 使用指数退避 + 抖动
	client.Backoff = retryablehttp.DefaultBackoff

	// 配置超时
	client.HTTPClient = &http.Client{
		Timeout: timeout,
	}

	// 配置重试条件
	client.CheckRetry = func(ctx context.Context, resp *http.Response, err error) (bool, error) {
		// 如果上下文已取消，不重试
		if ctx.Err() != nil {
			return false, ctx.Err()
		}

		// 超时错误重试
		if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
			return true, nil
		}

		// 网络错误重试
		if err != nil {
			return true, nil
		}

		// 5xx 错误重试，4xx 错误不重试
		if resp.StatusCode >= 500 {
			return true, nil
		}

		return false, nil
	}

	// 配置日志 - 使用适配器包装 zap.SugaredLogger
	zapLogger := logging.GetLogger()
	if zapLogger != nil {
		client.Logger = &retryableLogger{logger: zapLogger}
	}

	return client
}

// 通用请求方法（使用 retryablehttp）
func (c *Client) doRequest(ctx context.Context, method, path string, body interface{}, result interface{}) error {
	var bodyReader io.Reader
	if body != nil {
		jsonBody, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("failed to marshal request body: %v", err)
		}
		bodyReader = bytes.NewReader(jsonBody)
	}

	req, err := retryablehttp.NewRequestWithContext(ctx, method, fmt.Sprintf("%s%s", c.baseURL, path), bodyReader)
	if err != nil {
		return fmt.Errorf("failed to create request: %v", err)
	}

	// 添加认证头
	if c.authKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.authKey)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	// 直接使用已配置的 retryableClient，不需要重复配置
	resp, err := c.retryableClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed after retries: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	if result != nil {
		// 先读出 body，空响应体（部分 2xx 接口如 AuthApprove/AuthReject 返回空）不应视为错误
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return fmt.Errorf("failed to read response body: %v", readErr)
		}
		if len(bytes.TrimSpace(bodyBytes)) > 0 {
			if err := json.Unmarshal(bodyBytes, result); err != nil {
				return fmt.Errorf("failed to decode response: %v", err)
			}
		}
	}

	return nil
}

// ==================== API Key 管理 ====================

// ListApiKeys 列出所有 API Key
func (c *Client) ListApiKeys(ctx context.Context) (*ListApiKeysResponse, error) {
	var result ListApiKeysResponse
	err := c.doRequest(ctx, "GET", "/api/v1/apikey", nil, &result)
	return &result, err
}

// CreateApiKey 创建新的 API Key
func (c *Client) CreateApiKey(ctx context.Context, req *CreateApiKeyRequest) (*CreateApiKeyResponse, error) {
	var result CreateApiKeyResponse
	err := c.doRequest(ctx, "POST", "/api/v1/apikey", req, &result)
	return &result, err
}

// ExpireApiKey 使 API Key 过期
func (c *Client) ExpireApiKey(ctx context.Context, prefix string) error {
	req := &ExpireApiKeyRequest{Prefix: prefix}
	return c.doRequest(ctx, "POST", "/api/v1/apikey/expire", req, nil)
}

// DeleteApiKey 删除 API Key。
//
// swagger 中 DELETE /api/v1/apikey/{prefix} 还带有一个可选的 id 查询参数，
// 原实现遗漏了它；这里补上，id 为空时行为与原来一致。
func (c *Client) DeleteApiKey(ctx context.Context, prefix string, id string) error {
	path := fmt.Sprintf("/api/v1/apikey/%s", prefix)
	if id != "" {
		path += "?id=" + id
	}
	return c.doRequest(ctx, "DELETE", path, nil, nil)
}

// CheckApiKeyHealth 检查 API Key 是否有效
func (c *Client) CheckApiKeyHealth(ctx context.Context) error {
	// 尝试获取 API Key 列表来验证认证
	_, err := c.ListApiKeys(ctx)
	return err
}

// ==================== Node 管理 ====================

// ListNodes 列出所有节点
func (c *Client) ListNodes(ctx context.Context, user string) (*ListNodesResponse, error) {
	path := "/api/v1/node"
	if user != "" {
		path += "?user=" + user
	}

	var result ListNodesResponse
	err := c.doRequest(ctx, "GET", path, nil, &result)
	return &result, err
}

// GetNode 获取特定节点信息
func (c *Client) GetNode(ctx context.Context, nodeID string) (*GetNodeResponse, error) {
	var result GetNodeResponse
	err := c.doRequest(ctx, "GET", fmt.Sprintf("/api/v1/node/%s", nodeID), nil, &result)
	return &result, err
}

// DeleteNode 删除节点
func (c *Client) DeleteNode(ctx context.Context, nodeID string) error {
	return c.doRequest(ctx, "DELETE", fmt.Sprintf("/api/v1/node/%s", nodeID), nil, nil)
}

// ExpireNode 使节点过期。
//
// swagger 中该接口支持两个可选查询参数：
//   - expiry：指定具体过期时间
//   - disableExpiry：为 true 时表示该节点永不过期
//
// 两者均为 nil/false 时行为与原实现一致（仅触发立即过期）。
func (c *Client) ExpireNode(ctx context.Context, nodeID string, expiry *time.Time, disableExpiry bool) (*GetNodeResponse, error) {
	path := fmt.Sprintf("/api/v1/node/%s/expire", nodeID)

	params := make([]string, 0, 2)
	if expiry != nil {
		params = append(params, "expiry="+expiry.UTC().Format(time.RFC3339))
	}
	if disableExpiry {
		params = append(params, "disableExpiry=true")
	}
	if len(params) > 0 {
		path += "?" + strings.Join(params, "&")
	}

	var result GetNodeResponse
	err := c.doRequest(ctx, "POST", path, nil, &result)
	return &result, err
}

// RenameNode 重命名节点
func (c *Client) RenameNode(ctx context.Context, nodeID, newName string) (*GetNodeResponse, error) {
	var result GetNodeResponse
	err := c.doRequest(ctx, "POST", fmt.Sprintf("/api/v1/node/%s/rename/%s", nodeID, newName), nil, &result)
	return &result, err
}

// DebugCreateNode 调试创建节点。
//
// 注意：该接口通常仅在 headscale 服务端开启 debug 模式时可用，
// 生产环境部署可能默认禁用。
func (c *Client) DebugCreateNode(ctx context.Context, req *DebugCreateNodeRequest) (*DebugCreateNodeResponse, error) {
	var result DebugCreateNodeResponse
	err := c.doRequest(ctx, "POST", "/api/v1/debug/node", req, &result)
	return &result, err
}

// RegisterNode 注册节点
func (c *Client) RegisterNode(ctx context.Context, user, key string) (*RegisterNodeResponse, error) {
	path := fmt.Sprintf("/api/v1/node/register?user=%s&key=%s", user, key)
	var result RegisterNodeResponse
	err := c.doRequest(ctx, "POST", path, nil, &result)
	return &result, err
}

// GetNodeRoutes 获取节点的路由信息（已批准 / 可用 / 子网路由）。
//
// 新版 headscale API 没有独立的 /api/v1/node/{nodeId}/routes 路径，
// 路由数据直接附着在节点对象上，因此这里通过 GetNode 取数后聚合返回，
// 对调用方保持与旧接口相近的调用方式。
func (c *Client) GetNodeRoutes(ctx context.Context, nodeID string) (*NodeRoutesInfo, error) {
	resp, err := c.GetNode(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("failed to get node: %v", err)
	}

	return &NodeRoutesInfo{
		ApprovedRoutes:  resp.Node.ApprovedRoutes,
		AvailableRoutes: resp.Node.AvailableRoutes,
		SubnetRoutes:    resp.Node.SubnetRoutes,
	}, nil
}

// SetNodeTags 设置节点标签
func (c *Client) SetNodeTags(ctx context.Context, nodeID string, tags []string) (*SetTagsResponse, error) {
	req := &SetTagsRequest{Tags: tags}
	var result SetTagsResponse
	err := c.doRequest(ctx, "POST", fmt.Sprintf("/api/v1/node/%s/tags", nodeID), req, &result)
	return &result, err
}

// ==================== PreAuthKey 管理 ====================

// ListPreAuthKeys 列出预授权密钥
func (c *Client) ListPreAuthKeys(ctx context.Context, user string) (*ListPreAuthKeysResponse, error) {
	path := "/api/v1/preauthkey"
	if user != "" {
		path += "?user=" + user
	}

	var result ListPreAuthKeysResponse
	err := c.doRequest(ctx, "GET", path, nil, &result)
	return &result, err
}

// CreatePreAuthKey 创建预授权密钥
func (c *Client) CreatePreAuthKey(ctx context.Context, req *CreatePreAuthKeyRequest) (*CreatePreAuthKeyResponse, error) {
	var result CreatePreAuthKeyResponse
	err := c.doRequest(ctx, "POST", "/api/v1/preauthkey", req, &result)
	return &result, err
}

// ExpirePreAuthKey 使预授权密钥过期
func (c *Client) ExpirePreAuthKey(ctx context.Context, id string) error {
	req := &ExpirePreAuthKeyRequest{ID: id}
	return c.doRequest(ctx, "POST", "/api/v1/preauthkey/expire", req, nil)
}

// DeletePreAuthKey 删除预授权密钥
func (c *Client) DeletePreAuthKey(ctx context.Context, id string) error {
	path := "/api/v1/preauthkey"
	if id != "" {
		path += "?id=" + id
	}
	return c.doRequest(ctx, "DELETE", path, nil, nil)
}

// ==================== User 管理 ====================

// ListUsers 列出所有用户
func (c *Client) ListUsers(ctx context.Context, id, name, email string) (*ListUsersResponse, error) {
	path := "/api/v1/user"
	params := make([]string, 0)
	if id != "" {
		params = append(params, "id="+id)
	}
	if name != "" {
		params = append(params, "name="+name)
	}
	if email != "" {
		params = append(params, "email="+email)
	}

	if len(params) > 0 {
		path += "?" + params[0]
		for i := 1; i < len(params); i++ {
			path += "&" + params[i]
		}
	}

	var result ListUsersResponse
	err := c.doRequest(ctx, "GET", path, nil, &result)
	return &result, err
}

// CreateUser 创建用户
func (c *Client) CreateUser(ctx context.Context, req *CreateUserRequest) (*CreateUserResponse, error) {
	var result CreateUserResponse
	err := c.doRequest(ctx, "POST", "/api/v1/user", req, &result)
	return &result, err
}

// DeleteUser 删除用户
func (c *Client) DeleteUser(ctx context.Context, userID string) error {
	return c.doRequest(ctx, "DELETE", fmt.Sprintf("/api/v1/user/%s", userID), nil, nil)
}

// RenameUser 重命名用户
func (c *Client) RenameUser(ctx context.Context, oldID, newName string) (*CreateUserResponse, error) {
	var result CreateUserResponse
	err := c.doRequest(ctx, "POST", fmt.Sprintf("/api/v1/user/%s/rename/%s", oldID, newName), nil, &result)
	return &result, err
}

// ==================== Route 模拟管理 (向后兼容) ====================

type Route struct {
	ID         string    `json:"id"`
	Node       Node      `json:"node"`
	Prefix     string    `json:"prefix"`
	Advertised bool      `json:"advertised"`
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

type GetRoutesResponse struct {
	Routes []Route `json:"routes"`
}

// GetRoutes 模拟旧版 API 获取所有路由。
// 新版 Headscale 不再提供 /api/v1/routes 接口，
// 这里通过 ListNodes 列出所有节点，并将每个节点上的
// AvailableRoutes (作为 Advertised=true) 与 ApprovedRoutes (作为 Enabled=true)
// 扁平化聚合成一个 Route 列表返回，以兼容现有调用方。
func (c *Client) GetRoutes(ctx context.Context) (*GetRoutesResponse, error) {
	nodesResp, err := c.ListNodes(ctx, "")
	if err != nil {
		return nil, err
	}

	var routes []Route
	for _, node := range nodesResp.Nodes {
		// AvailableRoutes 是节点广播的所有路由
		availableMap := make(map[string]bool)
		for _, prefix := range node.AvailableRoutes {
			availableMap[prefix] = true
		}

		// ApprovedRoutes 是已启用的路由
		approvedMap := make(map[string]bool)
		for _, prefix := range node.ApprovedRoutes {
			approvedMap[prefix] = true
		}

		// 合并所有路由前缀
		allPrefixes := make(map[string]bool)
		for prefix := range availableMap {
			allPrefixes[prefix] = true
		}
		for prefix := range approvedMap {
			allPrefixes[prefix] = true
		}

		for prefix := range allPrefixes {
			routes = append(routes, Route{
				ID:         node.ID + "::" + prefix, // 虚拟一个包含 node.ID 和 prefix 的唯一 ID
				Node:       node,
				Prefix:     prefix,
				Advertised: availableMap[prefix],
				Enabled:    approvedMap[prefix],
				CreatedAt:  node.CreatedAt,
				UpdatedAt:  node.CreatedAt,
			})
		}
	}

	return &GetRoutesResponse{Routes: routes}, nil
}

// EnableRoute 模拟旧版启用路由接口。
// 它解析出虚拟 routeID 中的 nodeID 和 routePrefix，
// 并调用 ApproveRoute（基于新版 SetApprovedRoutes）来实现启用。
func (c *Client) EnableRoute(ctx context.Context, routeID string) error {
	parts := strings.Split(routeID, "::")
	if len(parts) < 2 {
		return fmt.Errorf("invalid simulated route ID: %s", routeID)
	}
	nodeID := parts[0]
	prefix := parts[1]
	return c.ApproveRoute(ctx, nodeID, prefix)
}

// DisableRoute 模拟旧版禁用路由接口。
func (c *Client) DisableRoute(ctx context.Context, routeID string) error {
	parts := strings.Split(routeID, "::")
	if len(parts) < 2 {
		return fmt.Errorf("invalid simulated route ID: %s", routeID)
	}
	nodeID := parts[0]
	prefix := parts[1]
	return c.RevokeRoute(ctx, nodeID, prefix)
}

// ==================== Policy 管理 ====================

// GetPolicy 获取策略
func (c *Client) GetPolicy(ctx context.Context) (*GetPolicyResponse, error) {
	var result GetPolicyResponse
	err := c.doRequest(ctx, "GET", "/api/v1/policy", nil, &result)
	return &result, err
}

// SetPolicy 设置策略
func (c *Client) SetPolicy(ctx context.Context, policy string) (*SetPolicyResponse, error) {
	req := &SetPolicyRequest{Policy: policy}
	var result SetPolicyResponse
	err := c.doRequest(ctx, "PUT", "/api/v1/policy", req, &result)
	return &result, err
}

// CheckPolicy 检查策略
func (c *Client) CheckPolicy(ctx context.Context, policy string) (*CheckPolicyResponse, error) {
	req := &CheckPolicyRequest{Policy: policy}
	var result CheckPolicyResponse
	err := c.doRequest(ctx, "POST", "/api/v1/policy/check", req, &result)
	return &result, err
}

// ==================== Auth 管理 ====================

// AuthApprove 批准认证请求
func (c *Client) AuthApprove(ctx context.Context, req *AuthApproveRequest) (*AuthApproveResponse, error) {
	var result AuthApproveResponse
	err := c.doRequest(ctx, "POST", "/api/v1/auth/approve", req, &result)
	return &result, err
}

// AuthRegister 注册认证请求
func (c *Client) AuthRegister(ctx context.Context, req *AuthRegisterRequest) (*AuthRegisterResponse, error) {
	var result AuthRegisterResponse
	err := c.doRequest(ctx, "POST", "/api/v1/auth/register", req, &result)
	return &result, err
}

// AuthReject 拒绝认证请求
func (c *Client) AuthReject(ctx context.Context, req *AuthRejectRequest) (*AuthRejectResponse, error) {
	var result AuthRejectResponse
	err := c.doRequest(ctx, "POST", "/api/v1/auth/reject", req, &result)
	return &result, err
}

// ==================== Health 管理 ====================

// Health 检查系统健康状况
func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	var result HealthResponse
	err := c.doRequest(ctx, "GET", "/api/v1/health", nil, &result)
	return &result, err
}

// ==================== 高级功能 ====================

// RequestRoute 请求 Headscale 允许特定 IP 的路由。
//
// 依赖 DebugCreateNode（调试接口），并假定 "headcni" 用户已存在；
// 如果目标 headscale 实例未开启 debug 模式，或该用户尚未创建，
// 这里会直接返回服务端的错误信息。
func (c *Client) RequestRoute(podIP string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. 创建预授权密钥
	preAuthReq := &CreatePreAuthKeyRequest{
		User:      "headcni",
		Reusable:  true,
		Ephemeral: false,
	}

	preAuthResp, err := c.CreatePreAuthKey(ctx, preAuthReq)
	if err != nil {
		return fmt.Errorf("failed to create pre-auth key: %v", err)
	}

	// 2. 创建节点
	nodeReq := &DebugCreateNodeRequest{
		User:   "headcni",
		Key:    preAuthResp.PreAuthKey.Key,
		Name:   fmt.Sprintf("headcni-pod-%s", podIP),
		Routes: []string{podIP + "/32"},
	}

	_, err = c.DebugCreateNode(ctx, nodeReq)
	if err != nil {
		return fmt.Errorf("failed to create node: %v", err)
	}

	return nil
}

// ValidateNodeKey 验证节点密钥是否有效
func (c *Client) ValidateNodeKey(ctx context.Context, nodeKey string) (bool, error) {
	// 通过尝试获取节点信息来验证密钥
	nodes, err := c.ListNodes(ctx, "")
	if err != nil {
		return false, err
	}

	for _, node := range nodes.Nodes {
		if node.NodeKey == nodeKey {
			return true, nil
		}
	}

	return false, nil
}

// GetNodeByKey 通过节点密钥获取节点信息
func (c *Client) GetNodeByKey(ctx context.Context, nodeKey string) (*Node, error) {
	nodes, err := c.ListNodes(ctx, "")
	if err != nil {
		return nil, err
	}

	for i := range nodes.Nodes {
		if nodes.Nodes[i].NodeKey == nodeKey {
			return &nodes.Nodes[i], nil
		}
	}

	return nil, fmt.Errorf("node with key %s not found", nodeKey)
}

// CleanupExpiredNodes 清理过期的节点
func (c *Client) CleanupExpiredNodes(ctx context.Context) error {
	nodes, err := c.ListNodes(ctx, "")
	if err != nil {
		return err
	}

	for _, node := range nodes.Nodes {
		if !node.Expiry.IsZero() && time.Now().After(node.Expiry) {
			if err := c.DeleteNode(ctx, node.ID); err != nil {
				return fmt.Errorf("failed to delete expired node %s: %v", node.ID, err)
			}
		}
	}

	return nil
}

// SetApprovedRoutes 设置节点的已批准路由（覆盖式：传入的列表即为最终的
// approvedRoutes 全量内容）
func (c *Client) SetApprovedRoutes(ctx context.Context, nodeID string, routes []string) (*SetApprovedRoutesResponse, error) {
	req := &SetApprovedRoutesRequest{Routes: routes}
	var result SetApprovedRoutesResponse
	err := c.doRequest(ctx, "POST", fmt.Sprintf("/api/v1/node/%s/approve_routes", nodeID), req, &result)
	return &result, err
}

// ApproveRoute 批准节点广播的某一条路由。
//
// /api/v1/node/{nodeId}/approve_routes 是当前 API 中唯一的路由管理接口，
// 且语义是覆盖式提交完整的 approvedRoutes 列表。本方法先读取节点当前的
// AvailableRoutes（确认该路由确实被节点广播）与现有 ApprovedRoutes，
// 再把目标路由合并进去后整体提交，从而实现"增量批准单条路由"的效果。
func (c *Client) ApproveRoute(ctx context.Context, nodeID, routePrefix string) error {
	nodeResp, err := c.GetNode(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("failed to get node: %v", err)
	}

	advertised := false
	for _, r := range nodeResp.Node.AvailableRoutes {
		if r == routePrefix {
			advertised = true
			break
		}
	}
	if !advertised {
		return fmt.Errorf("route %s is not advertised by node %s", routePrefix, nodeID)
	}

	alreadyApproved := false
	for _, r := range nodeResp.Node.ApprovedRoutes {
		if r == routePrefix {
			alreadyApproved = true
			break
		}
	}

	approved := nodeResp.Node.ApprovedRoutes
	if !alreadyApproved {
		approved = append(append([]string{}, approved...), routePrefix)
	}

	_, err = c.SetApprovedRoutes(ctx, nodeID, approved)
	return err
}

// RevokeRoute 撤销节点的某一条已批准路由（ApproveRoute 的逆操作）
func (c *Client) RevokeRoute(ctx context.Context, nodeID, routePrefix string) error {
	nodeResp, err := c.GetNode(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("failed to get node: %v", err)
	}

	remaining := make([]string, 0, len(nodeResp.Node.ApprovedRoutes))
	for _, r := range nodeResp.Node.ApprovedRoutes {
		if r != routePrefix {
			remaining = append(remaining, r)
		}
	}

	_, err = c.SetApprovedRoutes(ctx, nodeID, remaining)
	return err
}

// BackfillNodeIPs 后填节点IP
func (c *Client) BackfillNodeIPs(ctx context.Context, confirmed bool) (*BackfillNodeIPsResponse, error) {
	path := fmt.Sprintf("/api/v1/node/backfillips?confirmed=%t", confirmed)
	var result BackfillNodeIPsResponse
	err := c.doRequest(ctx, "POST", path, nil, &result)
	return &result, err
}
