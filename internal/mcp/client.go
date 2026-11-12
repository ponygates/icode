// Package mcp implements the Model Context Protocol (MCP) client for iCode.
//
// MCP is an open protocol that standardizes how applications provide context to LLMs.
// It enables dynamic tool discovery and execution from external servers.
//
// Supported transports:
//   - stdio: spawns a child process and communicates via stdin/stdout (JSON-RPC)
//   - sse: the legacy HTTP+SSE transport (protocol 2024-11-05)
//   - http: Streamable HTTP (protocol 2025-03-26 and later), one endpoint for
//     requests plus an optional event stream for server-initiated messages
//
// Reference: https://modelcontextprotocol.io
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ponygates/icode/internal/executil"
	"github.com/ponygates/icode/internal/types"
	"github.com/ponygates/icode/internal/xgo"
)

// Transport defines how the client communicates with an MCP server.
type Transport string

const (
	TransportStdio Transport = "stdio"
	TransportSSE   Transport = "sse"
)

// ServerConfig defines the configuration for connecting to an MCP server.
type ServerConfig struct {
	Name    string            `json:"name" yaml:"name"`
	Type    Transport         `json:"type" yaml:"type"`
	Command string            `json:"command,omitempty" yaml:"command,omitempty"`
	Args    []string          `json:"args,omitempty" yaml:"args,omitempty"`
	Env     []string          `json:"env,omitempty" yaml:"env,omitempty"`
	URL     string            `json:"url,omitempty" yaml:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	Enabled bool              `json:"enabled" yaml:"enabled"`
	// EnvPassthrough restores the legacy "inherit the full parent environment"
	// behavior for stdio servers. Default false: children only get the
	// passthroughEnvKeys whitelist plus the explicit Env entries above, so a
	// third-party server can no longer read the host's API keys for free.
	EnvPassthrough bool `json:"env_passthrough,omitempty" yaml:"env_passthrough,omitempty"`
}

// Client manages a connection to a single MCP server.
type Client struct {
	config    ServerConfig
	tools     []types.ToolDef
	resources []MCPResource

	mu     sync.RWMutex
	connMu sync.Mutex // lifecycle: Connect/Close/supervisor, never held over I/O
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	cancel context.CancelFunc

	reqID   atomic.Int64
	pending map[int64]chan *jsonrpcResponse
	notify  chan *jsonrpcNotification

	// slug namespaces this server's tool names. It equals config.Name unless
	// the Pool had to disambiguate a collision (see Pool.Add), in which case
	// it differs — which is why every name mangling path uses slug and every
	// reverse lookup goes through toolByName rather than string trimming.
	slug string

	// toolByName maps the mangled name handed to the model back to the exact
	// name the server expects. Populated by DiscoverTools.
	toolByName map[string]string

	// dead is closed when the transport drops on its own (child exited, stream
	// EOF). closed is set only by an explicit Close, which must not restart.
	dead   chan struct{}
	closed bool

	// supervising marks a restart loop as running, so a double drop cannot
	// spawn two of them. baseCtx is the lifetime context Connect was given;
	// restarts are bounded by it, not by any single request's deadline.
	supervising bool
	baseCtx     context.Context

	// lifeCtx is detached from any caller's context and lives as long as the
	// client does. The child process and the supervisor are bound to it, never
	// to the context handed to Connect: boot code connects with a 20s deadline,
	// and os/exec kills a CommandContext child the moment that deadline expires
	// — which used to take every stdio server down seconds after startup.
	lifeCtx    context.Context
	lifeCancel context.CancelFunc

	// onReconnect fires after a successful automatic restart so the Pool can
	// refresh the engine's tool registry.
	onReconnect func()

	// onNotification, when set, receives server-push notifications (method +
	// params) such as notifications/tools/list_changed. Called from the notify
	// pump goroutine; must be concurrency-safe.
	onNotification func(method string, params any)

	// SSE transport fields
	httpClient   *http.Client
	sseEndpoint  string // session-scoped endpoint URL for POST/GET
	sseSessionID string

	// Streamable HTTP transport fields (protocol 2025-03-26+): one endpoint
	// that accepts JSON-RPC over POST, plus an optional GET stream for
	// server-initiated messages.
	httpURL     string
	httpSession string
	httpProto   string

	// instructions is the initialize `instructions` block — the protocol's
	// documented way for a server to say "here is how to use me". The app
	// layer injects it into the system prompt.
	instructions string

	// roots is what this client answers a `roots/list` request with. Empty
	// unless the app layer called SetRoots.
	roots []Root

	// oauth drives the HTTP authorization layer (401 challenge → PKCE code
	// flow → bearer injection → refresh). It is nil for stdio and for SSE
	// servers that were given a static Authorization header.
	oauth     *OAuthManager
	oauthOpts *oauthOptions

	// serverInfo / capabilities are what the server returned from initialize.
	// resources and prompts are optional parts of the protocol, so every call
	// for them checks capabilities first instead of timing out.
	serverInfo   map[string]any
	capabilities map[string]any
}

// MCPResource represents a resource exposed by the server.
type MCPResource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// NewClient creates an MCP client for the given server config.
func NewClient(cfg ServerConfig) *Client {
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	return &Client{
		config:     cfg,
		slug:       cfg.Name,
		pending:    make(map[int64]chan *jsonrpcResponse),
		notify:     make(chan *jsonrpcNotification, 64),
		dead:       make(chan struct{}),
		toolByName: make(map[string]string),
		lifeCtx:    lifeCtx,
		lifeCancel: lifeCancel,
	}
}

// SetSlug namespaces this server's tool names. The Pool calls it when two
// configured servers would otherwise mangle to the same prefix. Safe to call
// only before Connect/DiscoverTools, which is how Pool.Add uses it.
func (c *Client) SetSlug(slug string) {
	c.mu.Lock()
	c.slug = slug
	c.mu.Unlock()
}

// SetOnReconnect wires a handler fired after an automatic restart succeeds and
// the catalog has been re-read, so the Pool can refresh the engine's registry.
func (c *Client) SetOnReconnect(fn func()) {
	c.mu.Lock()
	c.onReconnect = fn
	c.mu.Unlock()
}

// SetOnNotification wires a server-push notification handler (method + params).
// The notify pump goroutine is started lazily on first Connect.
func (c *Client) SetOnNotification(fn func(method string, params any)) {
	c.mu.Lock()
	c.onNotification = fn
	c.mu.Unlock()
}

// SetOAuthBrowser wires the function used to open the OAuth authorization URL
// in the platform browser. The desktop/server layers already own such a helper
// (rundll32 on Windows, open on macOS, xdg-open elsewhere); passing it here keeps
// this package free of its own platform switch. Without it the interactive flow
// prints the URL for a TTY user to open manually.
func (c *Client) SetOAuthBrowser(fn func(string) error) {
	if c.oauthOpts == nil {
		c.oauthOpts = &oauthOptions{}
	}
	c.oauthOpts.openBrowser = fn
}

// SetOAuthOptions injects the full OAuth configuration (store dir, clock,
// transport, validator). Production callers use SetOAuthBrowser; tests use this
// to point the whole layer at local httptest servers and a scratch directory.
func (c *Client) SetOAuthOptions(opt oauthOptions) {
	c.oauthOpts = &opt
}

// startNotifyPump drains the notify channel and dispatches to onNotification.
// It exits when the channel is closed (on Close).
func (c *Client) startNotifyPump() {
	go func() {
		for n := range c.notify {
			c.mu.RLock()
			fn := c.onNotification
			c.mu.RUnlock()
			if fn != nil {
				fn(n.Method, n.Params)
			}
		}
	}()
}

// Connect establishes the connection based on the transport type.
func (c *Client) Connect(ctx context.Context) error {
	// connMu serialises lifecycle transitions only and is never held across an
	// RPC round-trip. connectStdio used to call initialize while holding c.mu,
	// and stdioCall then took c.mu to register the pending id — so every stdio
	// server deadlocked on its very first request and no stdio MCP server could
	// finish connecting at all.
	c.connMu.Lock()
	defer c.connMu.Unlock()

	// Canonicalise the transport spelling before dispatch: other tools write
	// "streamable-http" / "streamableHttp", and a config copied from them must
	// not fail with "unsupported transport".
	c.config.Type = normalizeTransport(c.config.Type)

	var err error
	switch c.config.Type {
	case TransportStdio:
		err = c.connectStdio(ctx)
	case TransportSSE:
		err = c.connectSSE(ctx)
		if errors.Is(err, errNotLegacySSE) {
			// The URL answered initialize with a JSON body instead of opening
			// the legacy SSE stream: it is a Streamable HTTP server. Operators
			// paste `https://host/mcp` under type=sse all the time, so fall
			// back rather than making them re-tag the entry.
			log.Printf("[mcp] %q speaks Streamable HTTP, not legacy SSE — switching transport", c.config.Name)
			err = c.connectHTTP(ctx)
		}
	case TransportHTTP:
		err = c.connectHTTP(ctx)
	default:
		return fmt.Errorf("unsupported transport: %s", c.config.Type)
	}
	if err == nil {
		c.startNotifyPump()
	}
	return err
}

func (c *Client) connectStdio(ctx context.Context) error {
	if err := c.spawnStdio(); err != nil {
		return err
	}

	// Initialize the MCP session
	resp, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities": map[string]any{
			"tools":     map[string]any{},
			"resources": map[string]any{},
			"prompts":   map[string]any{},
		},
		"clientInfo": map[string]any{
			"name":    "iCode",
			"version": "0.1.0",
		},
	})
	if err != nil {
		c.teardownStdio()
		return fmt.Errorf("initialize: %w", err)
	}

	var initResult struct {
		ProtocolVersion string         `json:"protocolVersion"`
		Capabilities    map[string]any `json:"capabilities"`
		ServerInfo      map[string]any `json:"serverInfo"`
		// instructions is the server's own usage guidance; the app layer adds
		// it to the system prompt so the model knows how to drive this server.
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(resp.Result, &initResult); err != nil {
		c.teardownStdio()
		return fmt.Errorf("parse init result: %w", err)
	}
	c.setServerInfo(initResult.ServerInfo, initResult.Capabilities)
	c.mu.Lock()
	c.instructions = initResult.Instructions
	c.mu.Unlock()

	// Send initialized notification
	c.sendNotification(ctx, "notifications/initialized", nil)

	return nil
}

// spawnStdio starts the server process and its reader. The process handle is
// swapped under c.mu; syscalls (Start, pipe setup) run outside the lock so no
// file-descriptor operation is ever issued while it is held.
func (c *Client) spawnStdio() error {
	// The process is bound to the client's lifetime context, not the caller's:
	// cancelling a connect deadline must not kill a healthy server.
	runCtx, cancel := context.WithCancel(c.lifeCtx)
	proc := executil.CommandContext(runCtx, c.config.Command, c.config.Args...)

	// Merge env vars: default is the minimal whitelist (see envForSpawn) —
	// blindly inheriting os.Environ() used to hand every third-party server
	// the host's API keys. EnvPassthrough opts a server back into the legacy
	// full-inherit behavior; configured vars always overlay last.
	proc.Env = envForSpawn(c.config.Env, c.config.EnvPassthrough)

	stdin, err := proc.StdinPipe()
	if err != nil {
		cancel()
		return fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := proc.StdoutPipe()
	if err != nil {
		cancel()
		return fmt.Errorf("stdout pipe: %w", err)
	}
	if err := proc.Start(); err != nil {
		cancel()
		return fmt.Errorf("start server: %w", err)
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		cancel()
		if proc.Process != nil {
			_ = proc.Process.Kill()
		}
		return errors.New("mcp: client closed during connect")
	}
	// Fresh drop signal per connection: handleDrop closes it, and a restarted
	// connection must not look already-dead to its next reader.
	c.dead = make(chan struct{})
	c.baseCtx = c.lifeCtx
	c.cmd, c.stdin, c.stdout, c.cancel = proc, stdin, stdout, cancel
	c.mu.Unlock()

	// Start the JSON-RPC reader — it exits when ctx is cancelled or the pipe closes
	xgo.GoSafe("mcp.readLoop", c.readLoop)
	return nil
}

// teardownStdio stops a half-established connection (failed handshake) without
// tripping the restart supervisor.
func (c *Client) teardownStdio() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.shutdownLocked()
}

// setupOAuth builds the authorization layer for an SSE server. It is skipped
// when the operator pinned an Authorization header (static credentials win, and
// silently launching a browser behind their back would be wrong) and for stdio,
// which has no HTTP to authenticate.
func (c *Client) setupOAuth(resourceURL string) {
	// stdio has no HTTP to authenticate; both HTTP transports do.
	if c.config.Type != TransportSSE && c.config.Type != TransportHTTP {
		return
	}
	c.mu.RLock()
	static := c.config.Headers
	c.mu.RUnlock()
	if _, ok := headerInsensitive(static, "Authorization"); ok {
		return
	}
	opt := oauthOptions{}
	if c.oauthOpts != nil {
		opt = *c.oauthOpts
	}
	opt.server = c.config.Name
	if opt.resourceURL == "" {
		opt.resourceURL = resourceURL
	}
	c.oauth = newOAuthManager(opt)
}

// doWithAuth issues an HTTP request, and on a 401 runs the OAuth flow exactly
// once before a single retry. A second 401 after a fresh token is reported as a
// configuration error rather than looping — the requirement that authorization
// be triggered, never retried forever.
func (c *Client) doWithAuth(ctx context.Context, client *http.Client, newReq func() (*http.Request, error)) (*http.Response, error) {
	do := func() (*http.Response, error) {
		req, err := newReq()
		if err != nil {
			return nil, err
		}
		return client.Do(req)
	}
	resp, err := do()
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	if c.oauth == nil {
		return resp, nil
	}
	ch := parseChallengeFromResponse(resp)
	resp.Body.Close()
	if _, err := c.oauth.Authorize(ctx, ch); err != nil {
		return nil, fmt.Errorf("MCP 服务器 %q 需要 OAuth 授权，但未完成：%v", c.config.Name, err)
	}
	resp, err = do()
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		return nil, fmt.Errorf("MCP 服务器 %q 在授权后仍返回 401，请检查其 OAuth 配置或改用静态 Authorization 头", c.config.Name)
	}
	return resp, nil
}

// headerInsensitive looks up a header key ignoring case, since operators write
// "authorization" and "Authorization" interchangeably in config.
func headerInsensitive(h map[string]string, key string) (string, bool) {
	for k, v := range h {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return "", false
}

// readSSEResponse parses an SSE stream and dispatches JSON-RPC messages.
// It returns a non-nil error when the stream violates the SSE event size cap
// (a server that never sends the blank event separator would otherwise be
// accumulated without bound); callers must close the body and log.
func (c *Client) readSSEResponse(body io.Reader) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var eventType, data string
	for scanner.Scan() {
		line := scanner.Text()

		if strings.HasPrefix(line, "event: ") {
			eventType = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") {
			var err error
			if data, err = appendSSEData(data, strings.TrimPrefix(line, "data: ")); err != nil {
				return err
			}
		} else if line == "" {
			// End of event — dispatch
			if eventType == "message" && data != "" {
				c.dispatchSSEMessage(data)
			}
			eventType = ""
			data = ""
		}
	}
	return nil
}

// dispatchSSEMessage routes one JSON-RPC message read from an SSE stream.
//
// All three transports share handleInbound, so a server-initiated request
// (ping / roots/list) is answered identically over stdio, legacy SSE and
// Streamable HTTP — before this, only responses were recognised and every
// server request was silently dropped.
func (c *Client) dispatchSSEMessage(raw string) {
	c.handleInbound([]byte(raw))
}

// sseCall sends a JSON-RPC request via HTTP POST to the SSE endpoint.
func (c *Client) sseCall(ctx context.Context, method string, params any) (*jsonrpcResponse, error) {
	id := c.reqID.Add(1)
	req := jsonrpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}

	data, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	ch := make(chan *jsonrpcResponse, 1)
	c.mu.Lock()
	// The connected check must not look at c.stdin: only the stdio transport
	// ever sets it, so gating on it here made every SSE call fail with
	// "server not connected" even though the session was perfectly healthy.
	if c.closed || c.sseEndpoint == "" {
		c.mu.Unlock()
		return nil, fmt.Errorf("%w (%s)", errNotConnected, c.config.Name)
	}
	select {
	case <-c.dead:
		c.mu.Unlock()
		return nil, fmt.Errorf("%w (%s)", errNotConnected, c.config.Name)
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	resp, err := c.doWithAuth(ctx, c.httpClient, func() (*http.Request, error) {
		httpReq, err := http.NewRequestWithContext(ctx, "POST", c.sseEndpoint, strings.NewReader(string(data)))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		// Legacy SSE servers are entitled to reject a POST that does not
		// advertise both media types.
		httpReq.Header.Set("Accept", "application/json, text/event-stream")
		c.setAuthHeaders(httpReq)
		return httpReq, nil
	})
	if err != nil {
		return nil, fmt.Errorf("post request: %w", err)
	}
	defer resp.Body.Close()

	// If the server responds directly (non-SSE), parse the JSON-RPC response
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "application/json") {
		var directResp jsonrpcResponse
		if err := json.NewDecoder(resp.Body).Decode(&directResp); err != nil {
			return nil, fmt.Errorf("decode response: %w", err)
		}
		if directResp.Error != nil {
			return nil, fmt.Errorf("MCP error %d: %s", directResp.Error.Code, directResp.Error.Message)
		}
		return &directResp, nil
	}

	// Otherwise, wait for the response to arrive via the SSE stream
	select {
	case r := <-ch:
		if r.Error != nil {
			return nil, fmt.Errorf("MCP error %d: %s", r.Error.Code, r.Error.Message)
		}
		return r, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(callTimeout):
		return nil, fmt.Errorf("MCP call timeout for %s", method)
	}
}

// DiscoverTools fetches the tool list from the server, following pagination
// cursors. A server with more than one page used to publish only its first
// page — the rest of its tools simply did not exist as far as the model could
// tell, with no error anywhere.
func (c *Client) DiscoverTools(ctx context.Context) ([]types.ToolDef, error) {
	defs := make([]types.ToolDef, 0, 8)
	byName := make(map[string]string, 8)
	cursor := ""
	seen := make(map[string]bool)
	slug := c.Slug()

	for page := 0; page < maxListPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}

		resp, err := c.call(ctx, "tools/list", params)
		if err != nil {
			return nil, fmt.Errorf("list tools: %w", err)
		}

		var result struct {
			Tools []struct {
				Name        string         `json:"name"`
				Description string         `json:"description"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			return nil, fmt.Errorf("parse tools: %w", err)
		}

		for _, t := range result.Tools {
			mangled := mcpToolName(slug, t.Name)
			// Two servers can legitimately mangle to the same name (server "a"
			// with tool "b_c", server "a_b" with tool "c"), and the registry
			// would let the later one silently replace the earlier. The Pool
			// owns that collision; here we only keep the exact server-side name
			// so the call can be routed back without reverse-parsing.
			defs = append(defs, types.ToolDef{
				Name:        mangled,
				Description: fmt.Sprintf("[MCP:%s] %s", slug, t.Description),
				Parameters:  t.InputSchema,
				ServerName:  slug,
			})
			byName[mangled] = t.Name
		}

		if result.NextCursor == "" || seen[result.NextCursor] {
			break
		}
		seen[result.NextCursor] = true
		cursor = result.NextCursor
	}

	c.mu.Lock()
	c.tools = defs
	c.toolByName = byName
	c.mu.Unlock()

	return defs, nil
}

// DiscoverResources fetches the resource catalog, following pagination
// cursors (servers page resources exactly like tools).
func (c *Client) DiscoverResources(ctx context.Context) ([]MCPResource, error) {
	var all []MCPResource
	cursor := ""
	seen := make(map[string]bool)

	for page := 0; page < maxListPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		resp, err := c.call(ctx, "resources/list", params)
		if err != nil {
			return nil, fmt.Errorf("list resources: %w", err)
		}

		var result struct {
			Resources  []MCPResource `json:"resources"`
			NextCursor string        `json:"nextCursor"`
		}
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			return nil, fmt.Errorf("parse resources: %w", err)
		}
		all = append(all, result.Resources...)

		if result.NextCursor == "" || seen[result.NextCursor] {
			break
		}
		seen[result.NextCursor] = true
		cursor = result.NextCursor
	}

	c.mu.Lock()
	c.resources = all
	c.mu.Unlock()

	return all, nil
}

// CallTool invokes a named tool on the MCP server.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	// Route by the exact server-side name recorded at discovery. Reverse-parsing
	// the mangled name cannot work: the server slug and the tool name are both
	// free-form and may contain underscores.
	actualName := c.serverToolName(name)

	resp, err := c.call(ctx, "tools/call", map[string]any{
		"name":      actualName,
		"arguments": args,
	})
	if err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("MCP tool error: %v", err),
		}, nil
	}

	var result struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
			Resource *struct {
				URI      string `json:"uri"`
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
				Blob     string `json:"blob"`
			} `json:"resource"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("parse tool result: %v", err),
		}, nil
	}

	var content strings.Builder
	var attachments []types.Attachment
	appendText := func(s string) {
		if s == "" {
			return
		}
		if content.Len() > 0 {
			content.WriteString("\n")
		}
		content.WriteString(s)
	}

	// Every content part is meaningful. The old code concatenated only
	// `text`, so a screenshot came back as an empty string and a file resource
	// vanished entirely — the model saw "the tool succeeded, here is nothing".
	for _, part := range result.Content {
		switch part.Type {
		case "text":
			appendText(part.Text)

		case "image", "audio":
			label := "[image"
			if part.Type == "audio" {
				label = "[audio"
			}
			if part.MimeType != "" {
				label += " " + part.MimeType
			}
			label += "]"
			// Only images are consumed by providers today; an audio part still
			// gets a visible marker rather than disappearing.
			if part.Type == "image" && part.Data != "" {
				attachments = append(attachments, types.Attachment{
					Type:     "image",
					MIMEType: part.MimeType,
					Data:     part.Data,
					Name:     actualName,
				})
			}
			appendText(label)

		case "resource":
			if part.Resource == nil {
				continue
			}
			switch {
			case part.Resource.Text != "":
				appendText(part.Resource.Text)
			case part.Resource.Blob != "" && strings.HasPrefix(part.Resource.MimeType, "image/"):
				attachments = append(attachments, types.Attachment{
					Type:     "image",
					MIMEType: part.Resource.MimeType,
					Data:     part.Resource.Blob,
					Name:     part.Resource.URI,
				})
				appendText(fmt.Sprintf("[image %s]", part.Resource.MimeType))
			case part.Resource.Blob != "":
				appendText(fmt.Sprintf("[resource %s %s, %d base64 bytes]",
					part.Resource.URI, part.Resource.MimeType, len(part.Resource.Blob)))
			default:
				appendText(fmt.Sprintf("[resource %s]", part.Resource.URI))
			}

		default:
			if part.Text != "" {
				appendText(part.Text)
			}
		}
	}

	// structuredContent is machine-readable output. Keep it only when there is
	// no prose: otherwise it just repeats what the model already reads.
	if content.Len() == 0 && len(result.StructuredContent) > 0 {
		appendText(string(result.StructuredContent))
	}

	return &types.ToolResult{
		Success:     !result.IsError,
		Content:     content.String(),
		Attachments: attachments,
	}, nil
}

// Tools returns the cached tool list.
func (c *Client) Tools() []types.ToolDef {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.tools
}

// RefreshTools re-discovers the server's tool list and replaces the cached
// catalog (Reasonix parity: called on notifications/tools/list_changed).
func (c *Client) RefreshTools(ctx context.Context) error {
	defs, err := c.DiscoverTools(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.tools = defs
	c.mu.Unlock()
	return nil
}

// ============================================================================
// JSON-RPC protocol
// ============================================================================

type jsonrpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type jsonrpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonrpcError   `json:"error,omitempty"`
}

type jsonrpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonrpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

func (c *Client) call(ctx context.Context, method string, params any) (*jsonrpcResponse, error) {
	// Dispatch by transport type.
	switch normalizeTransport(c.config.Type) {
	case TransportSSE:
		return c.sseCall(ctx, method, params)
	case TransportHTTP:
		return c.httpCall(ctx, method, params)
	}
	return c.stdioCall(ctx, method, params)
}

func (c *Client) stdioCall(ctx context.Context, method string, params any) (*jsonrpcResponse, error) {
	id := c.reqID.Add(1)
	req := jsonrpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}

	data, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	ch := make(chan *jsonrpcResponse, 1)
	c.mu.Lock()
	if c.closed || c.stdin == nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("%w (%s)", errNotConnected, c.config.Name)
	}
	select {
	case <-c.dead:
		c.mu.Unlock()
		return nil, fmt.Errorf("%w (%s)", errNotConnected, c.config.Name)
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	if _, err := c.stdin.Write(append(data, '\n')); err != nil {
		return nil, fmt.Errorf("write request: %w", err)
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("MCP error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(callTimeout):
		return nil, fmt.Errorf("MCP call timeout for %s", method)
	}
}

func (c *Client) sendNotification(ctx context.Context, method string, params any) {
	notif := jsonrpcNotification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	data, _ := json.Marshal(notif)
	// Notifications have no ID per JSON-RPC 2.0 spec, so no pending cleanup
	// needed. writeRaw picks the transport, including Streamable HTTP, which
	// the old hand-rolled branches here did not cover.
	if err := c.writeRaw(ctx, data); err != nil {
		log.Printf("[mcp] %q: %s failed: %v", c.config.Name, method, err)
	}
}

func (c *Client) readLoop() {
	c.mu.RLock()
	stdout := c.stdout
	c.mu.RUnlock()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		c.handleInbound(line)
	}

	// The pipe reached EOF: the child exited or crashed. Without this the
	// client kept handing out 30-second timeouts forever.
	cause := scanner.Err()
	if cause == nil {
		cause = errors.New("stdout closed")
	}
	// Snapshot the handle: a restart may already have swapped c.cmd, and Wait
	// on the wrong process would report nothing (or panic on a nil cmd).
	c.mu.RLock()
	proc := c.cmd
	c.mu.RUnlock()
	if proc != nil && proc.Process != nil {
		if err := proc.Wait(); err != nil && cause != nil {
			// The child's exit status is the actual cause; keep it ahead of the
			// generic "stdout closed".
			cause = fmt.Errorf("%v; %w", err, cause)
		}
	}
	c.handleDrop(cause)
}
