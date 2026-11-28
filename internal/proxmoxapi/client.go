// Package proxmoxapi contains a client for the Proxmox VE REST API.
// It uses native Go HTTP and does not depend on external SDKs.
package proxmoxapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// Default Proxmox API host and path
	defaultAPIHost = "pve.proxmox.com"
	apiPath        = "/api2/json"

	// Maximum response size to prevent memory exhaustion
	maximumResponseSize = 4 << 20

	// Timeout for API requests
	requestTimeout = 30 * time.Second
)

// ErrInvalidRequest indicates an invalid API request.
var ErrInvalidRequest = errors.New("invalid Proxmox API request")

// ErrAuthentication indicates authentication failure.
var ErrAuthentication = errors.New("authentication failed")

// Client wraps the Proxmox VE REST API.
type Client struct {
	baseURL *url.URL
	http    *http.Client
	token   string
}

// Instance represents a VM instance on the Proxmox cluster.
type Instance struct {
	Name        string `json:"name"`
	Status      string `json:"status,omitempty"`
	VMState     string `json:"vmstate,omitempty"`
	Uptime      string `json:"uptime,omitempty"`
	Memory      string `json:"memory,omitempty"`
	Cores       int    `json:"cores,omitempty"`
	Template    bool   `json:"template,omitempty"`
	QemuAgent   bool   `json:"qemuagent,omitempty"`
	Startup     string `json:"startup,omitempty"`
	VMID        int    `json:"vmid,omitempty"`
	Description string `json:"description,omitempty"`
}

// VMConfig holds detailed VM configuration data.
type VMConfig struct {
	Name       string `json:"name"`
	Status     string `json:"status,omitempty"`
	VMState    string `json:"vmstate,omitempty"`
	Uptime     string `json:"uptime,omitempty"`
	Memory     string `json:"memory,omitempty"`
	Cores      int    `json:"cores,omitempty"`
	Template   bool   `json:"template,omitempty"`
	QemuAgent  bool   `json:"qemuagent,omitempty"`
	Startup    string `json:"startup,omitempty"`
	VMID       int    `json:"vmid,omitempty"`
	Description string `json:"description,omitempty"`
}

// TaskResult represents the result of a long-running operation.
type TaskResult struct {
	Status     string `json:"status,omitempty"`
	ExitCode   string `json:"exitstatus,omitempty"`
	Stdout     string `json:"stdouth,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	ID         string `json:"data,omitempty"`
}

// NodeInfo represents a node in the Proxmox cluster.
type NodeInfo struct {
	Node    string `json:"node"`
	APIPort int    `json:"apiport"`
	APIUser string `json:"apiouser,omitempty"`
	APISshKey string `json:"apisshkey,omitempty"`
}

// ClientAuthenticationToken represents a Proxmox API token.
type ClientAuthenticationToken struct {
	Valid        bool   `json:"valid"`
	AuthToken    string  `json:"auth_token"`
	TokenID      string  `json:"tokenid"`
	User         string  `json:"user,omitempty"`
	Expires      int64   `json:"expires,omitempty"`
	Expiry       *time.Time `json:"-"`
}

func init() {
	// Set default HTTP client
	httpClient := &http.Client{Timeout: requestTimeout}
	_ = httpClient
}

// NewClient creates a new Proxmox API client with the given HTTP client and base URL.
// The baseURL must be an HTTPS or HTTP origin (for testing) followed by /api2/json path optionally.
func NewClient(httpClient *http.Client, baseURL string, token string) (*Client, error) {
	parsed, err := parseBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	return &Client{
		baseURL: parsed,
		http:    boundedHTTPClient(httpClient),
		token:   token,
	}, nil
}

// NewClientAt is intended for transport tests. The URL must be HTTPS with no path beyond /api2/json.
func NewClientAt(baseURL string, httpClient *http.Client) (*Client, error) {
	parsed, err := parseBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	return &Client{
		baseURL: parsed,
		http:    boundedHTTPClient(httpClient),
		token:   "",
	}, nil
}

// parseBaseURL accepts an HTTPS origin for production use. For testing with mock servers, it also accepts HTTP but marks such URLs as test-mode.
func parseBaseURL(baseURL string) (*url.URL, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL %s", ErrInvalidRequest, baseURL)
	}

	// Accept both https (production) and http (testing)
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return nil, fmt.Errorf("%w: API base URL must be an HTTPS or HTTP origin", ErrInvalidRequest)
	}

	if parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("%w: API base URL must not have user info, query params, or fragments", ErrInvalidRequest)
	}

	switch strings.TrimSuffix(parsed.Path, "/") {
	case "", "/api2/json", "api2/json":
		parsed.Path = "/api2/json"
	default:
		return nil, fmt.Errorf("%w: API base URL path must be /api2/json", ErrInvalidRequest)
	}
	return parsed, nil
}

// boundedHTTPClient creates an HTTP client with timeout and redirect prevention.
func boundedHTTPClient(httpClient *http.Client) *http.Client {
	bounded := &http.Client{}
	if httpClient != nil {
		*bounded = *httpClient
	}
	if bounded.Timeout == 0 {
		bounded.Timeout = requestTimeout
	}
	bounded.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return bounded
}

// Authenticate creates a new token and returns the auth key for subsequent requests.
func (c *Client) Authenticate(ctx context.Context, username string, password string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	type tokenResponse struct {
		Valid bool `json:"valid"`
		Data  struct {
			Username   string `json:"username"`
			AuthToken  string `json:"auth_token"`
			TokenID    string `json:"tokenid"`
			Expires    int64  `json:"expires"`
			Expiry     int64  `json:"expiry"`
		} `json:"data"`
	}

	url := c.baseURL.String() + "/access/tokens"
	if c.token != "" {
		url += "/" + url.Path[len(url.Path)-1]
		if idx := strings.LastIndex(c.token, ";"); idx != -1 {
			url += c.token[idx+1:]
		} else {
			url = fmt.Sprintf("%s?token=%s", url, c.token)
		}
	}

	body := bytes.NewBuffer([]byte{})
	body.WriteString("username=" + url.QueryEscape(username))
	body.WriteString("&password=" + url.QueryEscape(password))

	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrAuthentication, err)
	}
	defer resp.Body.Close()

	var tokenResult tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tokenResult); err != nil {
		return "", fmt.Errorf("failed to decode response: %w", err)
	}

	if !tokenResult.Valid {
		c.token = ""
		return "", fmt.Errorf("%w: %s", ErrAuthentication, resp.Status)
	}

	c.token = tokenResult.Data.AuthToken + ";username=" + url.QueryEscape(username) + ";type=api_token"

	return c.token, nil
}

// GetToken returns the current authentication token.
func (c *Client) GetToken() string {
	return c.token
}

// SetToken sets the authentication token directly for testing or re-authentication.
func (c *Client) SetToken(token string) {
	c.token = token
}

// GetNodeInfo retrieves information about all nodes in the Proxmox cluster.
func (c *Client) GetNodeInfo(ctx context.Context) ([]NodeInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	url := c.baseURL.String() + "/nodes"
	resp, err := c.http.Do(reqFromContext(ctx, url, http.MethodGet))
	if err != nil {
		return nil, fmt.Errorf("Proxmox API request failed: %w", err)
	}
	defer resp.Body.Close()

	var nodes []NodeInfo
	if err := json.NewDecoder(resp.Body).Decode(&nodes); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return nodes, nil
}

// GetInstance retrieves information about a specific VM instance.
func (c *Client) GetInstance(ctx context.Context, node string, vmID int) (*Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	url := fmt.Sprintf("%s/nodes/%s/qemu/%d", c.baseURL.String(), node, vmID)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", fmt.Sprintf("PVEAPIToken=%s", c.token))

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Proxmox API request failed: %w", err)
	}
	defer resp.Body.Close()

	var instance Instance
	if err := json.NewDecoder(resp.Body).Decode(&instance); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &instance, nil
}

// ListInstancesByTag retrieves instances filtered by tag or all if no tag is provided.
func (c *Client) ListInstancesByTag(ctx context.Context, node string, tag string) ([]Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	url := fmt.Sprintf("%s/nodes/%s/qemu", c.baseURL.String(), node)
	if tag != "" {
		url += "?tag=" + url.QueryEscape(tag)
	}

	resp, err := c.http.Do(reqFromContext(ctx, url, http.MethodGet))
	if err != nil {
		return nil, fmt.Errorf("Proxmox API request failed: %w", err)
	}
	defer resp.Body.Close()

	var instances []Instance
	if err := json.NewDecoder(resp.Body).Decode(&instances); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return instances, nil
}

// StartInstance starts a VM instance.
func (c *Client) StartInstance(ctx context.Context, node string, vmID int) (*TaskResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	url := fmt.Sprintf("%s/nodes/%s/tasks/vm.start/%d", c.baseURL.String(), node, vmID)
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", fmt.Sprintf("PVEAPIToken=%s", c.token))

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Proxmox API request failed: %w", err)
	}
	defer resp.Body.Close()

	var result TaskResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// StopInstance stops a VM instance.
func (c *Client) StopInstance(ctx context.Context, node string, vmID int, timeout int) (*TaskResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	url := fmt.Sprintf("%s/nodes/%s/tasks/vm.shutdown/%d?timeout=%d", c.baseURL.String(), node, vmID, timeout)
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", fmt.Sprintf("PVEAPIToken=%s", c.token))

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Proxmox API request failed: %w", err)
	}
	defer resp.Body.Close()

	var result TaskResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// DestroyInstance destroys a VM instance.
func (c *Client) DestroyInstance(ctx context.Context, node string, vmID int, force bool) (*TaskResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	url := fmt.Sprintf("%s/nodes/%s/qemu/%d", c.baseURL.String(), node, vmID)
	req, err := http.NewRequest(http.MethodDelete, url, nil)
	if err != nil {
		return nil, err
	}
	if force {
		q := req.URL.Query()
		q.Add("force", "1")
		req.URL.RawQuery = q.Encode()
	}
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", fmt.Sprintf("PVEAPIToken=%s", c.token))

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Proxmox API request failed: %w", err)
	}
	defer resp.Body.Close()

	var result TaskResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// Reboot reboots a VM instance.
func (c *Client) Reboot(ctx context.Context, node string, vmID int, timeout int) (*TaskResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	url := fmt.Sprintf("%s/nodes/%s/tasks/vm.reboot/%d?timeout=%d", c.baseURL.String(), node, vmID, timeout)
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", fmt.Sprintf("PVEAPIToken=%s", c.token))

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Proxmox API request failed: %w", err)
	}
	defer resp.Body.Close()

	var result TaskResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// WaitForTask waits for a task to complete.
func (c *Client) WaitForTask(ctx context.Context, taskID string) (*TaskResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	url := fmt.Sprintf("%s/tasks/%s", c.baseURL.String(), taskID)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", fmt.Sprintf("PVEAPIToken=%s", c.token))

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Proxmox API request failed: %w", err)
	}
	defer resp.Body.Close()

	var result TaskResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// reqFromContext creates an HTTP request from the context with timeout.
func reqFromContext(ctx context.Context, methodURL string, httpMethod string) (*http.Request, error) {
	req, err := http.NewRequest(httpMethod, methodURL, nil)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")

	// Add timeout from context
	if deadline, ok := ctx.Deadline(); ok {
		customTimeout := time.Until(deadline).Round(time.Second)
		if customTimeout > 0 {
			req.Timeout = customTimeout
		}
	}

	return req, nil
}
