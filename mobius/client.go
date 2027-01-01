package mobius

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/deepnoodle-ai/mobius/mobius/api"
)

const defaultHTTPTimeout = 60 * time.Second

// actionInvokeTimeout bounds one action invocation. Mobius holds the request
// for up to its `timeout_seconds` (120 at most) before it answers, so this
// leaves room for the round trip.
const actionInvokeTimeout = 150 * time.Second
const DefaultBaseURL = "https://api.mobiusops.com"

// DefaultMaxRetries is the default number of retry attempts made by the
// client for 429 and 503 responses. See docs/retries.md for the full
// retry policy.
const DefaultMaxRetries = 3

// Client holds connection settings for the Mobius API. Create one with NewClient
// and use it to construct Workers, invoke agents, or manage org resources.
type Client struct {
	baseURL string
	apiKey  string
	// apiKeyFunc, when set, supplies the API key for each request in place
	// of apiKey. See WithAPIKeyFunc.
	apiKeyFunc func(context.Context) (string, error)
	httpClient *http.Client
	// transferClient serves large-body transfers (artifact upload/download).
	// http.Client.Timeout covers the entire exchange including the body, so
	// the 60s default on httpClient would abort any artifact that takes
	// longer than a minute to move; this client bounds the dial/TLS/header
	// phases on its transport instead and leaves body transfer time to the
	// caller's context.
	transferClient *http.Client
	// callClient waits as long as the request's context allows for response
	// headers, and never retries: a script call can run an action for
	// minutes before it answers, and a repeated POST could run it twice.
	callClient *http.Client
	customHTTP bool
	maxRetries int
	ac         *api.ClientWithResponses
	config     *ClientConfig
	// clientHeader is the X-Mobius-Client value sent on every request.
	clientHeader string
	// clientHeaderSet records that WithClientName chose clientHeader, so the
	// worker socket keeps it instead of naming itself "worker/<version>".
	clientHeaderSet bool
}

// ClientHeader names the program that made a request, for the server's usage
// logs. It is reporting only: the server authorizes nothing on it. The value
// is "<name>/<version>", for example "sdk-go/v0.5.0" or "worker/v0.10.0".
const ClientHeader = "X-Mobius-Client"

// WithClientName overrides the X-Mobius-Client value, which defaults to
// "sdk-go/<module version>" on API calls and "worker/<WorkerConfig.Version>"
// on the worker socket. Programs built on the SDK, such as the mobius CLI and
// worker, pass their own name and version, and it then applies everywhere.
// The server keeps a name of up to 32 characters from [a-z0-9._-] and a
// version of up to 64 characters from [A-Za-z0-9._+-]; an empty version sends
// the name alone.
func WithClientName(name, version string) Option {
	return func(c *Client) {
		c.clientHeader = clientHeaderValue(name, version)
		c.clientHeaderSet = true
	}
}

func clientHeaderValue(name, version string) string {
	name, version = strings.TrimSpace(name), strings.TrimSpace(version)
	if version == "" {
		return name
	}
	return name + "/" + version
}

// setRequestHeaders sets the headers every request carries: the API key, when
// one is configured, and X-Mobius-Client. It fails only when the function
// given to WithAPIKeyFunc fails, and then the request must not be sent.
func (c *Client) setRequestHeaders(ctx context.Context, h http.Header) error {
	key := c.apiKey
	if c.apiKeyFunc != nil {
		k, err := c.apiKeyFunc(ctx)
		if err != nil {
			return fmt.Errorf("mobius: api key: %w", err)
		}
		key = k
	}
	if key != "" {
		h.Set("Authorization", "Bearer "+key)
	}
	if c.clientHeader != "" {
		h.Set(ClientHeader, c.clientHeader)
	}
	return nil
}

// ClientConfig holds optional client configuration.
type ClientConfig struct {
	Logger *slog.Logger
}

// Option configures a Client.
type Option func(*Client)

// WithAPIKey sets the API key used to authenticate all requests. The key
// determines the org every request is scoped to; pass the credential
// exactly as it was issued.
func WithAPIKey(key string) Option {
	return func(c *Client) { c.apiKey, c.apiKeyFunc = key, nil }
}

// WithAPIKeyFunc sets a function that returns the API key. The client calls
// it before each request, and before each worker socket dial, so a key that
// is renewed while the client runs (for example a short-lived token in a file
// that another process replaces) is the one sent. When fn returns an
// error, the request is not sent and the call returns that error. The last of
// WithAPIKey and WithAPIKeyFunc wins.
//
// fn must be safe for concurrent use and fast: a worker pool calls it from
// many goroutines, on every request and each worker socket dial. Guard any
// cache it keeps with a lock. Automatic retries of one request reuse the key
// from its first attempt.
func WithAPIKeyFunc(fn func(ctx context.Context) (string, error)) Option {
	return func(c *Client) { c.apiKey, c.apiKeyFunc = "", fn }
}

// WithBaseURL overrides the default Mobius API host.
func WithBaseURL(baseURL string) Option {
	return func(c *Client) { c.baseURL = baseURL }
}

// WithHTTPClient replaces the default HTTP client. Useful for testing
// or for injecting custom transport (retries, tracing, etc.). When set,
// the client will not install its own retrying transport; the caller is
// responsible for retry behavior on the supplied client's Transport.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		c.httpClient = hc
		c.customHTTP = true
	}
}

// WithRetry configures how many times the built-in transport retries 429
// and 503 responses. The default is [DefaultMaxRetries]; pass 0 to disable
// retries entirely (429 responses surface as [RateLimitError] on the first
// attempt). Has no effect when a custom client is installed via
// [WithHTTPClient] — those callers manage their own retry layer.
func WithRetry(n int) Option {
	return func(c *Client) {
		if n < 0 {
			n = 0
		}
		c.maxRetries = n
	}
}

// WithLogger sets the logger used for debug output.
func WithLogger(log *slog.Logger) Option {
	return func(c *Client) { c.config.Logger = log }
}

// NewClient returns a Client targeting the default Mobius API host unless
// overridden with WithBaseURL.
func NewClient(opts ...Option) (*Client, error) {
	c := &Client{
		baseURL:    DefaultBaseURL,
		httpClient: &http.Client{Timeout: defaultHTTPTimeout},
		maxRetries: DefaultMaxRetries,
		config: &ClientConfig{
			Logger: slog.Default(),
		},
		clientHeader: clientHeaderValue("sdk-go", sdkVersion()),
	}
	for _, opt := range opts {
		opt(c)
	}
	if !c.customHTTP {
		c.httpClient.Transport = &RetryingTransport{
			Base:       c.httpClient.Transport,
			MaxRetries: c.maxRetries,
			Logger:     c.config.Logger,
		}
		c.transferClient = &http.Client{
			Transport: &RetryingTransport{
				Base:       transferTransport(),
				MaxRetries: c.maxRetries,
				Logger:     c.config.Logger,
			},
		}
		c.callClient = &http.Client{Transport: longCallTransport()}
	} else {
		// A caller-supplied client owns its own timeout policy; use it for
		// transfers unchanged.
		c.transferClient = c.httpClient
		c.callClient = c.httpClient
	}
	var doer api.HttpRequestDoer = c.httpClient
	if !c.customHTTP {
		invoke := *c.httpClient
		invoke.Timeout = actionInvokeTimeout
		doer = &actionInvokeDoer{standard: c.httpClient, invoke: &invoke}
	}
	ac, err := api.NewClientWithResponses(c.baseURL,
		api.WithHTTPClient(doer),
		api.WithRequestEditorFn(func(ctx context.Context, req *http.Request) error {
			return c.setRequestHeaders(ctx, req.Header)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("mobius: failed to create API client: %w", err)
	}
	c.ac = ac
	return c, nil
}

// actionInvokeDoer gives action invocations their own, longer timeout. Giving
// up first loses the result of an action that still runs, and may be charged.
type actionInvokeDoer struct {
	standard *http.Client
	invoke   *http.Client
}

func (d *actionInvokeDoer) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/v1/actions/") && strings.HasSuffix(req.URL.Path, "/invoke") {
		return d.invoke.Do(req)
	}
	return d.standard.Do(req)
}

// transferTransport clones the default transport and bounds the phases that
// can hang without progress — waiting for response headers — while leaving
// body transfer unbounded (the request context still applies end to end).
func transferTransport() http.RoundTripper {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		clone := t.Clone()
		clone.ResponseHeaderTimeout = defaultHTTPTimeout
		return clone
	}
	return http.DefaultTransport
}

// longCallTransport clones the default transport with no response-header
// timeout, so only the request's context bounds a long call.
func longCallTransport() http.RoundTripper {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		clone := t.Clone()
		clone.ResponseHeaderTimeout = 0
		return clone
	}
	return http.DefaultTransport
}

// RawClient returns the underlying generated ClientWithResponses for direct access
// to all generated API methods.
func (c *Client) RawClient() *api.ClientWithResponses {
	return c.ac
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.do(ctx, method, path, "application/json", bytes.NewReader(raw), out)
}

func (c *Client) do(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	return c.doWithHeaders(ctx, c.httpClient, method, path, contentType, body, nil, out)
}

// doMultipartWithHeaders rides the transfer client: multipart bodies are file
// uploads whose transfer time is unbounded by design (see transferClient).
func (c *Client) doMultipartWithHeaders(ctx context.Context, method, path, contentType string, body io.Reader, headers map[string]string, out any) error {
	return c.doWithHeaders(ctx, c.transferClient, method, path, contentType, body, headers, out)
}

func (c *Client) doWithHeaders(ctx context.Context, hc *http.Client, method, path, contentType string, body io.Reader, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.baseURL, "/")+path, body)
	if err != nil {
		return err
	}
	if err := c.setRequestHeaders(ctx, req.Header); err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return unexpectedAPIStatus(method+" "+path, resp.StatusCode, resp.Status, resp.Header, payload)
	}
	if out == nil || len(payload) == 0 {
		return nil
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return fmt.Errorf("mobius: decode response: %w", err)
	}
	return nil
}

// sleepContext waits for d, returning early when ctx is cancelled. Poll and
// backoff loops use it so a cancelled context stops them promptly.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
