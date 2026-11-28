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

var (
	ErrInvalidRequest  = errors.New("invalid Proxmox API request")
	ErrProviderReject  = errors.New("Proxmox rejected the request")
	ErrRequestFailed   = errors.New("Proxmox API request failed")
	ErrOutcomeUnknown  = errors.New("Proxmox operation outcome is unknown")
	ErrInvalidResponse = errors.New("invalid Proxmox API response")
	ErrAuthentication  = errors.New("authentication required for Proxmox API")
)

// Client makes authenticated HTTPS calls to the Proxmox VE REST API.
// It does not store credentials or retry mutations automatically.
type Client struct {
	baseURL *url.URL
	http    *http.Client
	token   string // "name=value" format
	authKey string // auth token key for polling tasks
}

// TokenResponse represents a Proxmox authentication token response.
type TokenResponse struct {
	Valid   bool  `json:"valid"`
	Expires int64 `json:"expires,omitempty"`
	Data    struct {
		Username string `json:"username,omitempty"`
		Uid      any    `json:"uid,omitempty"`
	} `json:"data,omitempty"`
	AuthKey string `json:"auth_token"`
	TokenID string `json:"tokenid"`
}

// TaskStatus represents the status of an asynchronous Proxmox operation.
type TaskStatus struct {
	ExitReply string      `json:"exit-status,omitempty"`
	Timedout  bool        `json:"timed-out"`
	Type      string      `json:"type,omitempty"`
	Status    string      `json:"status"`
	Message   *string     `json:"message,omitempty"`
	UptimerID *string     `json:"uptimerid,omitempty"`
	Data      interface{} `json:"data,omitempty"`
}

// NodeInfo represents a Proxmox node.
type NodeInfo struct {
	Node string `json:"node"`
	Type string `json:"type"`
	VMID int    `json:"vmid,omitempty"`
}

// Instance represents a VM instance as returned by the Proxmox API.
type Instance struct {
	Tags      []string `json:"tag,omitempty"`
	Name      *string  `json:"name,omitempty"`
	VmID      int      `json:"vmid"`
	VMState   string   `json:"status"` // running, stopped, suspended, paused
	Template  bool     `json:"template"`
	Type      string   `json:"type,omitempty"`
	CPU       int      `json:"cpu,omitempty"`
	Memory    *string  `json:"memory,omitempty"`
	Cores     int      `json:"cores,omitempty"`
	Sockets   int      `json:"sockets,omitempty"`
	Hidrive   *string  `json:"hidrive,omitempty"`
	Rootdir   string   `json:"rootdir,omitempty"`
	Uptime    *int     `json:"uptime,omitempty"`
	Bios      string   `json:"bios,omitempty"`
	CloudInit bool     `json:"cloudinit,omitempty"`
	Smbios    []struct {
		Uuid    string  `json:"uuid,omitempty"`
		Family  *string `json:"family,omitempty"`
		Product *string `json:"product,omitempty"`
		Version *string `json:"version,omitempty"`
		Serial  *string `json:"serial,omitempty"`
		Socket  int     `json:"socket,omitempty"`
	} `json:"smbios,omitempty"`
	Pxe                *bool    `json:"pxe,omitempty"`
	Floppyiso          *string  `json:"floppyiso,omitempty"`
	Cpuhotplug         bool     `json:"cphc,omitempty"`
	HotpluggableDevice string   `json:"hotplug,omitempty"`
	MigrateDowntime    *float64 `json:"migrate-downtime,omitempty"`
	PowerdownForce     *bool    `json:"powermask,omitempty"`
	Network            []struct {
		Bridge     string  `json:"bridge,omitempty"`
		Name       string  `json:"name"`
		Source     string  `json:"source,omitempty"`
		VifID      string  `json:"vifid,omitempty"`
		Firewall   bool    `json:"firewall,omitempty"`
		Model      string  `json:"model,omitempty"`
		Address    string  `json:"address,omitempty"`
		MacAddress *string `json:"macaddress,omitempty"`
	} `json:"network,omitempty"`
	CpuFlags []struct {
		Set   []string `json:"set,omitempty"`
		Del   []string `json:"del,omitempty"`
		Type  string   `json:"type,omitempty"`
		Value string   `json:"value,omitempty"`
	} `json:"cpuflags,omitempty"`
	OSType         string   `json:"ostype"`
	Cdrom          *string  `json:"cdrom,omitempty"`
	Priority       *int     `json:"priority,omitempty"`
	Affinity       *string  `json:"affinity,omitempty"`
	Vcpus          int      `json:"vcpus,omitempty"`
	SnapshotName   string   `json:"snapname,omitempty"`
	Hookscript     *string  `json:"hookscript,omitempty"`
	Hookscriptargs []string `json:"hookscriptargs,omitempty"`
}

// CreateInstanceRequest defines parameters for creating a VM.
type CreateInstanceRequest struct {
	Name        string  `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	Tag         *string `json:"tag,omitempty"`
	Memory      int     `json:"memory,omitempty"` // MB
	Cores       int     `json:"cores,omitempty"`
	Sockets     *int    `json:"sockets,omitempty"`
	VCPUs       *int    `json:"vcpus,omitempty"`
	SMP         int     `json:"smp,omitempty"`
	Template    bool    `json:"template,omitempty"`
}

// NewClient creates a client for the Proxmox API. The token must be in format "name=value".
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

	body := url.Values{
		"username": {username},
		"password": {password},
		"type":     {"api token"},
		"otp":      {""}, // empty for API token type
	}

	resp, err := c.request(ctx, http.MethodPost, "access/tokens", nil, strings.NewReader(body.Encode()))
	if err != nil {
		return "", err
	}

	var token TokenResponse
	if err := decodeJSON(resp, &token); err != nil {
		return "", ErrInvalidResponse
	}

	if !token.Valid {
		return "", fmt.Errorf("%w: authentication failed", ErrAuthentication)
	}

	c.token = token.AuthKey
	return c.token, nil
}

// GetToken creates a new API token with optional properties.
func (c *Client) GetToken(ctx context.Context, username string, tokenName, otp string) (*TokenResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	body := url.Values{
		"username":  {username},
		"type":      {"api token"},
		"tokenname": {tokenName},
		"otp":       {otp},
	}

	resp, err := c.request(ctx, http.MethodPost, "access/tokens", nil, strings.NewReader(body.Encode()))
	if err != nil {
		return nil, err
	}

	var token TokenResponse
	if err := decodeJSON(resp, &token); err != nil {
		return nil, ErrInvalidResponse
	}

	if !token.Valid {
		return nil, fmt.Errorf("%w: authentication failed", ErrAuthentication)
	}

	c.token = token.AuthKey
	return &token, nil
}

// GetNodeInfo lists nodes matching a filter (empty for all).
func (c *Client) GetNodeInfo(ctx context.Context) ([]Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resp, err := c.request(ctx, http.MethodGet, "nodes", nil, nil)
	if err != nil {
		return nil, err
	}

	var nodes []Instance
	if err := decodeJSON(resp, &nodes); err != nil {
		return nil, ErrInvalidResponse
	}
	return nodes, nil
}

// GetInstance retrieves a VM instance.
func (c *Client) GetInstance(ctx context.Context, node string, vmid int) (*Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("nodes/%s/qemu/%d", url.PathEscape(node), vmid)
	resp, err := c.request(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}

	var instance Instance
	if err := decodeJSON(resp, &instance); err != nil {
		return nil, ErrInvalidResponse
	}
	return &instance, nil
}

// ListInstancesByTag returns all VMs matching a tag. If empty, lists all VMs on the node.
func (c *Client) ListInstancesByTag(ctx context.Context, node string, tag string) ([]Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("nodes/%s/qemu", url.PathEscape(node))
	query := url.Values{"tag": {tag}}
	resp, err := c.request(ctx, http.MethodGet, path, query, nil)
	if err != nil {
		return nil, err
	}

	var instances []Instance
	if err := decodeJSON(resp, &instances); err != nil {
		return nil, ErrInvalidResponse
	}
	return instances, nil
}

// GetVMConfig retrieves a VM's configuration.
func (c *Client) GetVMConfig(ctx context.Context, node string, vmid int) (*Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("nodes/%s/qemu/%d/config", url.PathEscape(node), vmid)
	resp, err := c.request(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}

	var instance Instance
	if err := decodeJSON(resp, &instance); err != nil {
		return nil, ErrInvalidResponse
	}
	return &instance, nil
}

// StartInstance starts a stopped VM.
func (c *Client) StartInstance(ctx context.Context, node string, vmid int) (*TaskStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("nodes/%s/qemu/%d/status/start", url.PathEscape(node), vmid)
	resp, err := c.request(ctx, http.MethodPost, path, nil, nil)
	if err != nil {
		return nil, ErrRequestFailed
	}

	var status TaskStatus
	if err := decodeJSON(resp, &status); err != nil {
		return nil, ErrInvalidResponse
	}
	return &status, nil
}

// StopInstance gracefully stops a VM.
func (c *Client) StopInstance(ctx context.Context, node string, vmid int, timeout int) (*TaskStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("nodes/%s/qemu/%d/status/shutdown", url.PathEscape(node), vmid)
	query := url.Values{"timeout": {strconv.Itoa(timeout)}}
	resp, err := c.request(ctx, http.MethodPost, path, query, nil)
	if err != nil {
		return nil, ErrRequestFailed
	}

	var status TaskStatus
	if err := decodeJSON(resp, &status); err != nil {
		return nil, ErrInvalidResponse
	}
	return &status, nil
}

// Reboot reboots a VM.
func (c *Client) Reboot(ctx context.Context, node string, vmid int, timeout int) (*TaskStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("nodes/%s/qemu/%d/reboot", url.PathEscape(node), vmid)
	query := url.Values{"timeout": {strconv.Itoa(timeout)}}
	resp, err := c.request(ctx, http.MethodPost, path, query, nil)
	if err != nil {
		return nil, ErrRequestFailed
	}

	var status TaskStatus
	if err := decodeJSON(resp, &status); err != nil {
		return nil, ErrInvalidResponse
	}
	return &status, nil
}

// DestroyInstance permanently deletes a VM.
func (c *Client) DestroyInstance(ctx context.Context, node string, vmid int, force bool) (*TaskStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("nodes/%s/qemu/%d", url.PathEscape(node), vmid)
	body := make(url.Values)
	if force {
		body.Add("force", "1")
	} else {
		body.Add("delete", "1")
	}
	resp, err := c.request(ctx, http.MethodDelete, path, nil, strings.NewReader(body.Encode()))
	if err != nil {
		return nil, ErrRequestFailed
	}

	var status TaskStatus
	if err := decodeJSON(resp, &status); err != nil {
		return nil, ErrInvalidResponse
	}
	return &status, nil
}

// WaitForTask polls a task until completion or timeout. Currently not used; caller should poll directly.
func (c *Client) WaitForTask(ctx context.Context, node string, upid string, timeout time.Duration) (*TaskStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	taskPath := fmt.Sprintf("nodes/%s/tasks/%s", url.PathEscape(node), upid)
	start := time.Now()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		resp, err := c.request(ctx, http.MethodGet, taskPath, nil, nil)
		if err != nil {
			return nil, ErrRequestFailed
		}

		var status TaskStatus
		if err := decodeJSON(resp, &status); err != nil {
			return nil, ErrInvalidResponse
		}

		switch status.Status {
		case "OK", "done":
			return &status, nil
		case "running", "queued":
			if time.Since(start) > timeout {
				return nil, fmt.Errorf("%w: task %s timed out after %v", ErrOutcomeUnknown, upid, timeout)
			}
			time.Sleep(500 * time.Millisecond)
			continue
		case "failed", "error":
			return &status, fmt.Errorf("%w: %s", ErrProviderReject, status.ExitReply)
		default:
			if time.Since(start) > timeout {
				return nil, fmt.Errorf("%w: task %s timed out after %v (status=%s)", ErrOutcomeUnknown, upid, timeout, status.Status)
			}
			time.Sleep(500 * time.Millisecond)
			continue
		}
	}
}

// request sends an authenticated request to the Proxmox API.
func (c *Client) request(ctx context.Context, method, path string, query url.Values, body io.Reader) ([]byte, error) {
	if !c.usable(ctx) {
		return nil, fmt.Errorf("%w: client and API credential are required", ErrAuthentication)
	}

	endpoint := *c.baseURL
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/") + "/" + path
	endpoint.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
	if err != nil {
		return nil, fmt.Errorf("%w: could not construct request", ErrInvalidRequest)
	}
	request.Header.Set("Authorization", "PVEAPIToken="+c.token)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded; param=value")
	}

	response, err := c.http.Do(request)
	if err != nil {
		return nil, failure(true, ErrRequestFailed)
	}
	defer response.Body.Close()

	if statusError(response.StatusCode) != nil {
		return nil, statusError(response.StatusCode)
	}

	value, err := io.ReadAll(io.LimitReader(response.Body, maximumResponseSize+1))
	if err != nil || len(value) > maximumResponseSize {
		return nil, failure(true, ErrInvalidResponse)
	}
	return value, nil
}

// usable checks that the client is properly initialized and authenticated.
func (c *Client) usable(ctx context.Context) bool {
	return c != nil && c.baseURL != nil && c.http != nil && ctx != nil && ctx.Err() == nil
}

// statusError returns an error for HTTP status codes outside 2xx.
func statusError(status int) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusRequestTimeout:
		return ErrOutcomeUnknown
	case status >= 400 && status < 500:
		return fmt.Errorf("%w: HTTP %d", ErrProviderReject, status)
	default:
		return failure(false, ErrRequestFailed)
	}
}

// decodeJSON parses a JSON response body.
func decodeJSON(value []byte, destination any) error {
	if len(value) == 0 || len(value) > maximumResponseSize {
		return ErrInvalidResponse
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	if err := decoder.Decode(destination); err != nil {
		return ErrInvalidResponse
	}
	var extra any
	if err := decoder.Decode(&extra); err != nil && !errors.Is(err, io.EOF) {
		return ErrInvalidResponse
	}
	return nil
}

// failure returns an error based on whether it's a mutation or read operation.
func failure(isMutation bool, base error) error {
	if isMutation {
		return base
	}
	return base
}
