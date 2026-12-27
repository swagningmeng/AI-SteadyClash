package mihomo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const maxResponse = 4 << 20

// Client talks directly to one loopback controller. It is safe for concurrent use.
type Client struct {
	address string
	auth    string
	http    *http.Client
	life    context.Context
	cancel  context.CancelFunc
}

func NewClient(address, secret string) (*Client, error) {
	addr, err := netip.ParseAddrPort(address)
	if err != nil || addr.Addr().String() != "127.0.0.1" || addr.Port() == 0 {
		return nil, errors.New("mihomo: controller must be 127.0.0.1:port")
	}
	if secret == "" || strings.IndexFunc(secret, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return nil, errors.New("mihomo: expected a nonempty printable ASCII token without spaces")
	}
	life, cancel := context.WithCancel(context.Background())
	return &Client{
		address: addr.String(), auth: "Bearer " + secret, life: life, cancel: cancel,
		http: &http.Client{
			// Ignore environment proxies and never follow a redirect with our token.
			Transport: &http.Transport{
				DisableCompression: true, IdleConnTimeout: 30 * time.Second,
				MaxIdleConns: 5, MaxIdleConnsPerHost: 5, MaxResponseHeaderBytes: 32 << 10,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       10 * time.Second,
		},
	}, nil
}

// Close cancels outstanding requests and watches and prevents future use.
func (c *Client) Close() {
	c.cancel()
	c.http.CloseIdleConnections()
}

func (c *Client) requestContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(c.life, cancel)
	if c.life.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}

// APIError deliberately omits the response body: parse errors may echo credentials.
type APIError struct {
	StatusCode int
}

func (e *APIError) Error() string {
	return fmt.Sprintf("mihomo: HTTP %d %s", e.StatusCode, http.StatusText(e.StatusCode))
}

func (c *Client) request(ctx context.Context, method, path string, body, result any) error {
	ctx, cancel := c.requestContext(ctx)
	defer cancel()
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.address+path, input)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.auth)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// A 200 HTML dashboard or an unrelated process must never count as a
	// successful change to a selector, a connection, or the running config.
	expected := http.StatusOK
	if result == nil {
		expected = http.StatusNoContent
	}
	if resp.StatusCode != expected {
		return &APIError{StatusCode: resp.StatusCode}
	}
	if result == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return err
	}
	if len(data) > maxResponse {
		return errors.New("mihomo: response exceeds 4 MiB")
	}
	return json.Unmarshal(data, result)
}

func (c *Client) Version(ctx context.Context) (string, error) {
	var result struct {
		Version string `json:"version"`
	}
	if err := c.request(ctx, http.MethodGet, "/version", nil, &result); err != nil {
		return "", err
	}
	if result.Version == "" {
		return "", errors.New("mihomo: missing controller version")
	}
	return result.Version, nil
}

func proxyPath(group string) (string, error) {
	if strings.TrimSpace(group) == "" || group == "." || group == ".." || !utf8.ValidString(group) {
		return "", errors.New("mihomo: invalid group name")
	}
	return "/proxies/" + url.PathEscape(group), nil
}

func (c *Client) Current(ctx context.Context, group string) (string, error) {
	path, err := proxyPath(group)
	if err != nil {
		return "", err
	}
	var result struct {
		Now string `json:"now"`
	}
	if err := c.request(ctx, http.MethodGet, path, nil, &result); err != nil {
		return "", err
	}
	if result.Now == "" {
		return "", errors.New("mihomo: missing selection")
	}
	return result.Now, nil
}

// Select changes routing for new connections. Existing connections stay open.
func (c *Client) Select(ctx context.Context, group, node string) error {
	path, err := proxyPath(group)
	if err != nil {
		return err
	}
	if strings.TrimSpace(node) == "" || !utf8.ValidString(node) {
		return errors.New("mihomo: invalid node name")
	}
	return c.request(ctx, http.MethodPut, path, map[string]string{"name": node}, nil)
}

// Reload applies listeners as well as routes. The path must be inside the
// controller's configured home directory, as enforced by the sidecar.
func (c *Client) Reload(ctx context.Context, absolutePath string) error {
	if !filepath.IsAbs(absolutePath) || !utf8.ValidString(absolutePath) || strings.ContainsRune(absolutePath, 0) {
		return errors.New("mihomo: expected an absolute config path")
	}
	return c.request(ctx, http.MethodPut, "/configs?force=true", map[string]string{"path": absolutePath}, nil)
}

// DisableTUN asks the running core to release its TUN interface and routes
// before process shutdown. It does not change the generated config on disk.
func (c *Client) DisableTUN(ctx context.Context) error {
	return c.request(ctx, http.MethodPatch, "/configs", map[string]map[string]bool{
		"tun": {"enable": false},
	}, nil)
}

// Connection intentionally excludes URLs, process paths and source addresses.
type Connection struct {
	ID       string             `json:"id"`
	Chains   []string           `json:"chains"`
	Upload   int64              `json:"upload"`
	Download int64              `json:"download"`
	Metadata ConnectionMetadata `json:"metadata"`
}

// Mihomo normally encodes destinationPort as a quoted decimal. Number also
// accepts unquoted JSON numbers without losing precision.
type ConnectionMetadata struct {
	Host    string      `json:"host"`
	Port    json.Number `json:"destinationPort"`
	Process string      `json:"process"`
}

// OnRoute matches the exact leaf and selector of the generated route. Mihomo
// appends the selector after the outbound. Silence alone does not imply failure.
func (conn Connection) OnRoute(group, node string) bool {
	n := len(conn.Chains)
	return group != "" && node != "" && group != node && n >= 2 &&
		conn.Chains[n-2] == node && conn.Chains[n-1] == group
}

type snapshot struct {
	Connections []Connection `json:"connections"`
}

func (c *Client) Connections(ctx context.Context) ([]Connection, error) {
	var result snapshot
	if err := c.request(ctx, http.MethodGet, "/connections", nil, &result); err != nil {
		return nil, err
	}
	return result.Connections, nil
}

var connectionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// CloseConnection accepts only a single tracker UUID. An empty path would
// invoke Mihomo's global close operation, so never construct a URL from it.
func (c *Client) CloseConnection(ctx context.Context, id string) error {
	if !connectionID.MatchString(id) {
		return errors.New("mihomo: invalid connection UUID")
	}
	return c.request(ctx, http.MethodDelete, "/connections/"+id, nil, nil)
}
