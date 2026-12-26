// Package proxmoxapi is a small client for the Proxmox VE REST API
// (https://pve.proxmox.com/pve-docs/api-viewer/). It covers the calls an
// optional Proxmox hosting adapter needs: listing nodes and QEMU guests,
// reading a guest's current status, starting, gracefully shutting down or
// rebooting a guest, and reading, listing or waiting for the asynchronous task
// (UPID) that each of those mutations returns.
//
// Status: library only. The staging attachment check and the unregistered
// internal/proxmoxhosting adapter use it. No configuration or runtime
// registration selects it; Proxmox remains an optional, planned hosting target
// (see docs/ROADMAP.md). The client authenticates with a Proxmox API token,
// does not store credentials, never retries a mutation and never follows
// redirects. It deliberately offers no hard stop or destroy call: those need
// an exact-target approval gate in the controller core first.
package proxmoxapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	apiPath             = "/api2/json"
	maximumResponseSize = 4 << 20
	defaultTimeout      = 30 * time.Second
)

var (
	ErrInvalidRequest  = errors.New("invalid Proxmox VE API request")
	ErrProviderReject  = errors.New("Proxmox VE rejected the request")
	ErrRequestFailed   = errors.New("Proxmox VE API request failed")
	ErrOutcomeUnknown  = errors.New("Proxmox VE mutation outcome is unknown")
	ErrInvalidResponse = errors.New("invalid Proxmox VE API response")

	// tokenPattern matches USER@REALM!TOKENID=SECRET, the value Proxmox
	// expects after "PVEAPIToken=" in the Authorization header.
	tokenPattern = regexp.MustCompile(`^[^\s:/@!=]{1,64}@[A-Za-z][A-Za-z0-9._-]{1,31}![A-Za-z][A-Za-z0-9._-]{1,63}=[A-Za-z0-9-]{1,128}$`)
)

// StatusError is the HTTP status of a response the client did not accept.
type StatusError int

func (s StatusError) Error() string {
	return "HTTP status " + strconv.Itoa(int(s))
}

// Client makes token-authenticated HTTPS calls to one Proxmox VE API
// endpoint. Its HTTP client does not follow redirects, so the token is never
// forwarded to a redirect target and a mutation is never replayed.
type Client struct {
	baseURL *url.URL
	http    *http.Client
}

// NewClient creates a client for the Proxmox VE API at baseURL, for example
// https://pve.example.internal:8006. The URL must be an HTTPS origin whose
// path is empty, "/" or "/api2/json". Proxmox hosts often use a private CA;
// supply an httpClient whose TLS configuration trusts it rather than
// disabling certificate verification. The caller's client is not modified.
func NewClient(baseURL string, httpClient *http.Client) (*Client, error) {
	parsed, err := parseBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	return &Client{baseURL: parsed, http: boundedHTTPClient(httpClient)}, nil
}

// Endpoint returns the host and port this client calls, without credentials.
func (c *Client) Endpoint() string {
	return strings.ToLower(c.baseURL.Host)
}

// TokenUser returns the non-secret USER@REALM!TOKENID part of an API token,
// which Proxmox records as the user of every task the token starts.
func TokenUser(token []byte) (string, error) {
	if !tokenPattern.Match(token) {
		return "", fmt.Errorf("%w: malformed API token", ErrInvalidRequest)
	}
	user, _, _ := strings.Cut(string(token), "=")
	return user, nil
}

// parseBaseURL accepts only an HTTPS origin without credentials, query or
// fragment, and returns it with the /api2/json path.
func parseBaseURL(baseURL string) (*url.URL, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil || !httpsOrigin(parsed) {
		return nil, fmt.Errorf("%w: API base URL must be an HTTPS origin", ErrInvalidRequest)
	}
	switch parsed.Path {
	case "", "/", apiPath:
		parsed.Path = apiPath
		return parsed, nil
	default:
		return nil, fmt.Errorf("%w: API base URL path must be %s", ErrInvalidRequest, apiPath)
	}
}

func httpsOrigin(parsed *url.URL) bool {
	if parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return false
	}
	return parsed.RawQuery == "" && parsed.Fragment == "" && !parsed.ForceQuery
}

// boundedHTTPClient copies the caller's client, or makes one, so that it has
// a timeout (30 seconds unless the caller set one) and never follows
// redirects.
func boundedHTTPClient(httpClient *http.Client) *http.Client {
	bounded := &http.Client{}
	if httpClient != nil {
		*bounded = *httpClient
	}
	if bounded.Timeout == 0 {
		bounded.Timeout = defaultTimeout
	}
	bounded.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return bounded
}

// call describes one API request. A mutation reports an unclear provider
// answer as ErrOutcomeUnknown so the caller reconciles before retrying.
type call struct {
	method   string
	path     string
	query    url.Values
	form     url.Values
	mutation bool
}

// do sends one request and returns the bounded response body of a 2xx
// response.
func (c *Client) do(ctx context.Context, token []byte, in call) ([]byte, error) {
	if err := c.checkReady(ctx, token); err != nil {
		return nil, err
	}
	request, err := c.newRequest(ctx, token, in)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, failure(in.mutation, ErrRequestFailed)
	}
	// The body is read below or abandoned with the error; a close failure
	// cannot change the outcome already decided from the response.
	defer response.Body.Close()
	if err := statusError(response.StatusCode, in.mutation); err != nil {
		return nil, err
	}
	value, err := io.ReadAll(io.LimitReader(response.Body, maximumResponseSize+1))
	if err != nil || len(value) > maximumResponseSize {
		return nil, failure(in.mutation, ErrInvalidResponse)
	}
	return value, nil
}

// checkReady rejects a request before dispatch when the client, context or
// token is unusable. A cancelled context is reported with its cause.
func (c *Client) checkReady(ctx context.Context, token []byte) error {
	if c == nil || c.baseURL == nil || c.http == nil || ctx == nil {
		return fmt.Errorf("%w: context, client and API token are required", ErrInvalidRequest)
	}
	if !tokenPattern.Match(token) {
		return fmt.Errorf("%w: context, client and API token are required", ErrInvalidRequest)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrRequestFailed, err)
	}
	return nil
}

func (c *Client) newRequest(ctx context.Context, token []byte, in call) (*http.Request, error) {
	endpoint := *c.baseURL
	endpoint.Path = apiPath + "/" + in.path
	endpoint.RawQuery = in.query.Encode()
	var body io.Reader
	if in.form != nil {
		body = strings.NewReader(in.form.Encode())
	}
	request, err := http.NewRequestWithContext(ctx, in.method, endpoint.String(), body)
	if err != nil {
		return nil, fmt.Errorf("%w: could not construct request", ErrInvalidRequest)
	}
	request.Header.Set("Authorization", "PVEAPIToken="+string(token))
	request.Header.Set("Accept", "application/json")
	if in.form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return request, nil
}

// statusError classifies a non-2xx status. A 4xx is a provider rejection,
// except that a 408 on a mutation leaves the outcome unknown. Any other
// status fails a read and leaves a mutation's outcome unknown. Proxmox
// reports many guest-state conflicts (for example "already running") as 500,
// so a mutation caller must inspect the guest before retrying.
func statusError(status int, mutation bool) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusRequestTimeout && mutation:
		return fmt.Errorf("%w: %w", ErrOutcomeUnknown, StatusError(status))
	case status >= 400 && status < 500:
		return fmt.Errorf("%w: %w", ErrProviderReject, StatusError(status))
	case mutation:
		return fmt.Errorf("%w: %w", ErrOutcomeUnknown, StatusError(status))
	default:
		return fmt.Errorf("%w: %w", ErrRequestFailed, StatusError(status))
	}
}

// failure turns a post-dispatch failure of a mutation into an unknown
// outcome; a read keeps the given error.
func failure(mutation bool, read error) error {
	if mutation {
		return ErrOutcomeUnknown
	}
	return read
}

// decodeData unwraps the {"data": ...} envelope that every Proxmox VE API
// response uses. A missing or null data member is an invalid response.
func decodeData[T any](body []byte) (T, error) {
	var envelope struct {
		Data *T `json:"data"`
	}
	var zero T
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Data == nil {
		return zero, ErrInvalidResponse
	}
	return *envelope.Data, nil
}

// getData performs a read and decodes its data member.
func getData[T any](ctx context.Context, c *Client, token []byte, path string) (T, error) {
	return queryData[T](ctx, c, token, path, nil)
}

// queryData is getData with query parameters.
func queryData[T any](ctx context.Context, c *Client, token []byte, path string, query url.Values) (T, error) {
	var zero T
	body, err := c.do(ctx, token, call{method: http.MethodGet, path: path, query: query})
	if err != nil {
		return zero, err
	}
	return decodeData[T](body)
}
