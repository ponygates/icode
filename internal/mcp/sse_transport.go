package mcp

// sse_transport.go — the legacy HTTP+SSE transport (protocol 2024-11-05).
//
// The handshake is two-legged, and the order matters: the client opens a
// long-lived GET stream, the server's first event names the POST endpoint, and
// only then can initialize be sent — its response arrives back on that same
// stream.
//
// The previous implementation POSTed initialize to the configured URL and
// looked for the endpoint event in the POST response. Real servers (every
// official SDK) emit the endpoint on the GET stream and treat the POST as a
// JSON-RPC message, so the handshake could not complete. On top of that,
// sseCall gated on c.stdin — which only stdio ever sets — so even a handshake
// that did succeed left every subsequent call failing with "not connected".

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/netsec"
	"github.com/ponygates/icode/internal/xgo"
)

// sseEndpointTimeout bounds how long we wait for the endpoint announcement.
// Without it a server that accepts the GET but never announces an endpoint
// hangs the whole boot path (MCP connect runs with a 20s shared deadline, and
// one stuck server used to consume all of it).
const sseEndpointTimeout = 15 * time.Second

// connectSSE establishes a legacy HTTP+SSE session.
func (c *Client) connectSSE(ctx context.Context) error {
	initURL := strings.TrimSpace(c.config.URL)
	if initURL == "" {
		return fmt.Errorf("sse transport for %q requires a url", c.config.Name)
	}
	if err := netsec.ValidateConfiguredURL(initURL); err != nil {
		return fmt.Errorf("unusable MCP url for %q: %w", c.config.Name, err)
	}

	runCtx, cancel := context.WithCancel(c.lifeCtx)
	// No client-wide timeout: the GET stream is long-lived by design.
	client := netsec.GuardedClient(0, false)

	c.setupOAuth(initURL)
	if c.oauth != nil {
		_ = c.oauth.EnsureValid(runCtx)
	}

	endpoint, stream, err := c.openSSEStream(runCtx, client, initURL)
	if err != nil {
		cancel()
		client.CloseIdleConnections()
		return err
	}

	// Install the transport BEFORE initialize: initialize itself goes out as an
	// sseCall, which needs the pending map, the endpoint and the dead signal.
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		cancel()
		stream.Close()
		client.CloseIdleConnections()
		return errors.New("mcp: client closed during connect")
	}
	c.dead = make(chan struct{})
	c.baseCtx = c.lifeCtx
	c.cancel, c.httpClient, c.sseEndpoint = cancel, client, endpoint
	c.mu.Unlock()

	// Keep draining the stream we just opened — the initialize result is
	// delivered on it, not on the POST response.
	xgo.GoSafe("mcp.sseStream", func() { c.sseStreamLoop(runCtx, initURL, stream) })

	initResp, err := c.sseCall(runCtx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "iCode", "version": "0.1.0"},
	})
	if err != nil {
		c.mu.Lock()
		c.shutdownLocked()
		c.mu.Unlock()
		return fmt.Errorf("initialize: %w", err)
	}

	var initInfo struct {
		ProtocolVersion string         `json:"protocolVersion"`
		Capabilities    map[string]any `json:"capabilities"`
		ServerInfo      map[string]any `json:"serverInfo"`
		Instructions    string         `json:"instructions"`
	}
	if len(initResp.Result) > 0 {
		if err := json.Unmarshal(initResp.Result, &initInfo); err != nil {
			log.Printf("[mcp] %q: unparsable initialize result: %v", c.config.Name, err)
		}
	}
	c.mu.Lock()
	if initInfo.Capabilities != nil {
		c.capabilities = initInfo.Capabilities
	}
	if initInfo.ServerInfo != nil {
		c.serverInfo = initInfo.ServerInfo
	}
	c.instructions = initInfo.Instructions
	c.mu.Unlock()

	c.sendNotification(runCtx, "notifications/initialized", nil)
	return nil
}

// openSSEStream opens the event stream and returns the POST endpoint announced
// by its first `endpoint` event, together with a reader positioned right after
// that event (so the caller keeps consuming the same stream).
func (c *Client) openSSEStream(ctx context.Context, client *http.Client, rawURL string) (string, io.ReadCloser, error) {
	resp, err := c.doWithAuth(ctx, client, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Cache-Control", "no-cache")
		c.setAuthHeaders(req)
		return req, nil
	})
	if err != nil {
		return "", nil, fmt.Errorf("open event stream: %w", err)
	}

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		resp.Body.Close()
		return "", nil, fmt.Errorf("SSE 端点返回 403：服务器拒绝了凭据，请配置 Authorization 头或完成 OAuth 授权")
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotAcceptable, http.StatusUnsupportedMediaType:
		// No event stream here. A Streamable HTTP server answers exactly like
		// this to a GET, so let Connect switch transports.
		resp.Body.Close()
		return "", nil, errNotLegacySSE
	default:
		resp.Body.Close()
		return "", nil, fmt.Errorf("event stream returned status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "application/json") {
		resp.Body.Close()
		return "", nil, errNotLegacySSE
	}

	br := bufio.NewReaderSize(resp.Body, 64*1024)
	// A blocking read has no deadline of its own: closing the body from a timer
	// is what unblocks it.
	timer := time.AfterFunc(sseEndpointTimeout, func() { resp.Body.Close() })
	defer timer.Stop()

	var eventType, data string
	for {
		line, rerr := br.ReadString('\n')
		if rerr != nil {
			resp.Body.Close()
			if rerr == io.EOF {
				return "", nil, errors.New("server closed the event stream before announcing an endpoint")
			}
			return "", nil, fmt.Errorf("no endpoint event received from SSE server: %w", rerr)
		}
		line = strings.TrimRight(line, "\r\n")

		switch {
		case strings.HasPrefix(line, "event:"):
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		case line == "":
			if eventType == "endpoint" && data != "" {
				endpoint, err := c.resolveEndpoint(rawURL, data)
				if err != nil {
					resp.Body.Close()
					return "", nil, err
				}
				return endpoint, &sseStream{reader: br, closer: resp.Body}, nil
			}
			eventType, data = "", ""
		}
	}
}

// resolveEndpoint turns the announced endpoint into an absolute URL and checks
// it against the SSRF guard: the server decides where every later request of
// ours is POSTed, so it must not be able to aim them at the metadata plane.
func (c *Client) resolveEndpoint(base, endpoint string) (string, error) {
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		parsedBase, err := url.Parse(base)
		if err != nil {
			return "", fmt.Errorf("parse base URL: %w", err)
		}
		rel, err := url.Parse(endpoint)
		if err != nil {
			return "", fmt.Errorf("parse endpoint URL: %w", err)
		}
		endpoint = parsedBase.ResolveReference(rel).String()
	}
	if err := netsec.ValidateConfiguredURL(endpoint); err != nil {
		return "", fmt.Errorf("SSE server supplied an unusable endpoint: %w", err)
	}
	return endpoint, nil
}

// sseStreamLoop keeps the event stream draining and re-opens it when it drops.
// The first stream is handed in already opened by the handshake.
func (c *Client) sseStreamLoop(ctx context.Context, initURL string, first io.ReadCloser) {
	backoff := time.Second
	current := first

	for {
		if ctx.Err() != nil {
			if current != nil {
				current.Close()
			}
			return
		}

		if current == nil {
			c.mu.RLock()
			client := c.httpClient
			c.mu.RUnlock()
			if client == nil {
				return
			}
			endpoint, stream, err := c.openSSEStream(ctx, client, initURL)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if errors.Is(err, errNotLegacySSE) {
					log.Printf("[mcp] %q stopped serving an event stream; giving up on SSE", c.config.Name)
					return
				}
				backoff = sleepBackoff(ctx, backoff)
				continue
			}
			c.mu.Lock()
			c.sseEndpoint = endpoint
			c.mu.Unlock()
			current = stream
			backoff = time.Second
		}

		c.readSSEResponse(current)
		current.Close()
		current = nil

		// Re-open with backoff. Without the pause this spins against a server
		// that is already down, hammering it with reconnects.
		backoff = sleepBackoff(ctx, backoff)
	}
}

// sseStream adapts the buffered reader we hand-scanned during the handshake
// back into a plain ReadCloser.
type sseStream struct {
	reader io.Reader
	closer io.Closer
}

func (s *sseStream) Read(p []byte) (int, error) { return s.reader.Read(p) }
func (s *sseStream) Close() error               { return s.closer.Close() }
