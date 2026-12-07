// Package server provides the HTTP API server that bridges the Electron
// desktop frontend with the iCode Go backend.
//
// The server exposes a JSON-RPC-style API over HTTP endpoints, with
// server-sent events (SSE) for streaming chat responses.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/ponygates/icode/internal/config"
	"github.com/ponygates/icode/internal/core/conversation"
	"github.com/ponygates/icode/internal/core/permission"
	"github.com/ponygates/icode/internal/core/sessionum"
	"github.com/ponygates/icode/internal/db"
	"github.com/ponygates/icode/internal/mcp"
	"github.com/ponygates/icode/internal/scheduler"
	"github.com/ponygates/icode/internal/types"
	"github.com/ponygates/icode/internal/update"
	"github.com/ponygates/icode/pkg/modelupdate"
)

// Server is the iCode backend HTTP API server.
type Server struct {
	cfg     *config.Config
	reg     types.ProviderRegistry
	store   types.SessionStore
	db      *db.Store
	engine  *conversation.Engine
	gate    *permission.Gate
	updater *modelupdate.Service
	sch     *scheduler.Scheduler
	version string

	mcpPool      *mcp.Pool
	mcpToolNames map[string]bool // tool names currently registered into the engine
	mcpMu        sync.Mutex
	// mcpRefresh delegates the engine/tool-registry refresh to the app layer
	// (App.RefreshMCPTools) when the server runs on the shared pool. Nil when
	// the server owns its own pool (legacy path) — then refreshMCPTools runs
	// the local registry logic below.
	mcpRefresh func()

	httpSrv  *http.Server
	listener net.Listener
	port     int
	mu       sync.Mutex
	apiToken string
	// registryCWD is the working directory this instance published under in
	// the multi-instance registry (empty when publishing was skipped), so
	// Shutdown removes exactly its own entry.
	registryCWD string

	// events is the session event bus backing GET /api/events (session
	// roaming MVP): /api/chat turns publish here while streaming so any
	// other surface can watch the same turn live.
	events *eventBus

	// updateInfo / updateCheckedAt cache the background release check so the
	// desktop's startup poll is instant (see startUpdateAutoCheck).
	updateInfo      *update.Info
	updateCheckedAt time.Time
}

// Store exposes the session store, used by handlers and external consumers
// (e.g. tests) that need to seed or inspect sessions directly.
func (s *Server) Store() types.SessionStore { return s.store }

// Config configures the API server.
type ServerConfig struct {
	Config   *config.Config
	Registry types.ProviderRegistry
	Store    types.SessionStore
	DB       *db.Store
	Engine   *conversation.Engine
	Gate     *permission.Gate
	Updater  *modelupdate.Service
	// Scheduler runs WorkBuddy-style scheduled automations (nil = disabled).
	Scheduler *scheduler.Scheduler
	// MCPPool shares the app-level MCP pool so server-mode sessions use the
	// same connections and tools as every other surface (TUI/exec/print).
	// Nil = the server builds and owns its own pool (legacy path).
	MCPPool *mcp.Pool
	// MCPRefresh refreshes the engine's MCP tool registry from the shared
	// pool (App.RefreshMCPTools). Nil = the server refreshes locally.
	MCPRefresh func()
	Version    string // app version
	Port       int    // 0 = auto-assign
}

// New creates a new API server.
func New(cfg ServerConfig) *Server {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		// crypto/rand virtually never fails; fall back to a SHA-256 of high-entropy
		// process material rather than a guessable timestamp+pid.
		h := sha256.Sum256([]byte(fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())))
		tokenBytes = h[:]
	}
	s := &Server{
		cfg:        cfg.Config,
		reg:        cfg.Registry,
		store:      cfg.Store,
		db:         cfg.DB,
		engine:     cfg.Engine,
		gate:       cfg.Gate,
		updater:    cfg.Updater,
		sch:        cfg.Scheduler,
		version:    cfg.Version,
		port:       cfg.Port,
		apiToken:   hex.EncodeToString(tokenBytes),
		events:     newEventBus(),
		mcpPool:    cfg.MCPPool,
		mcpRefresh: cfg.MCPRefresh,
	}
	// Per-model generation overrides (temperature / top_p / max output). Bound
	// as a method value so it reads the live config: a settings change picked
	// up by the config pointer applies to the next turn with no re-wiring.
	if s.engine != nil && s.cfg != nil {
		s.engine.SetModelParamsResolver(s.cfg.ModelGeneration)
	}
	return s
}

// Start begins listening and serving API requests.
// Returns the actual port the server is listening on (useful for port=0).
func (s *Server) Start(ctx context.Context) (int, error) {
	// Apply the configured proxy to the process environment before any
	// provider request can fire (harmless no-op when unset).
	s.cfg.WithRLock(func() { applyProxyEnv(s.cfg.Proxy) })
	// Purge soft-deleted sessions past their restore window so the trash
	// never grows unbounded across restarts.
	if removed, err := sessionum.PurgeExpiredTrash(s.store, 0); err == nil && removed > 0 {
		log.Printf("[iCode] purged %d expired trash session(s)", removed)
	}
	// Silent release check (startup + daily) so the desktop shows the
	// "update available" badge immediately instead of after a network round
	// trip (D6 auto-update loop).
	s.startUpdateAutoCheck()
	mux := http.NewServeMux()

	// Health & status
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/status", s.handleStatus)
	// OS-level confinement of model-issued shell commands: what is in force
	// right now, and the settings that decide it at the next launch.
	mux.HandleFunc("/api/sandbox", s.requireAPITokenForMutating(s.handleSandbox))
	// Directories whose DACL currently carries an entry for the sandbox
	// identity. Listed so the change is visible; deletable so it is undoable.
	mux.HandleFunc("/api/sandbox/grants", s.requireAPITokenForMutating(s.handleSandboxGrants))

	// App update check
	mux.HandleFunc("/api/update/check", s.handleUpdateCheck)
	mux.HandleFunc("/api/update/restart", s.requireAPITokenForMutating(s.handleUpdateRestart))
	mux.HandleFunc("/api/update/apply", s.requireAPITokenForMutating(s.handleUpdateApply))

	// Provider & models
	mux.HandleFunc("/api/providers", s.handleListProviders)
	mux.HandleFunc("/api/models", s.handleListModels)
	mux.HandleFunc("/api/models/refresh", s.requireAPITokenForMutating(s.handleRefreshModels))
	// Live per-vendor discovery + the user's curated model subset.
	mux.HandleFunc("/api/models/fetch", s.requireAPITokenForMutating(s.handleFetchModels))
	mux.HandleFunc("/api/models/selection", s.requireAPITokenForMutating(s.handleSaveModelSelection))

	// Sessions
	mux.HandleFunc("/api/sessions", s.handleSessions)
	mux.HandleFunc("/api/sessions/import", s.requireAPITokenForMutating(s.handleSessionImport))
	mux.HandleFunc("/api/sessions/restore", s.requireAPITokenForMutating(s.handleSessionRestore))
	mux.HandleFunc("/api/sessions/trash", s.requireAPITokenForMutating(s.handleSessionTrash))
	mux.HandleFunc("/api/sessions/trash/purge", s.requireAPITokenForMutating(s.handleTrashPurge))
	mux.HandleFunc("/api/sessions/", s.requireAPITokenForMutating(s.handleSessionByID))
	mux.HandleFunc("/api/sessions/{id}/messages", s.requireAPITokenForMutating(s.handleSessionMessages))
	mux.HandleFunc("/api/sessions/{id}/messages/{msgID}", s.requireAPITokenForMutating(s.handleSessionMessages))
	mux.HandleFunc("/api/sessions/{id}/fork", s.requireAPITokenForMutating(s.handleSessionFork))
	mux.HandleFunc("/api/sessions/{id}/clear", s.requireAPITokenForMutating(s.handleSessionClear))
	mux.HandleFunc("/api/search", s.handleSearch)

	// Chat
	mux.HandleFunc("/api/chat", s.requireAPITokenForMutating(s.handleChat))
	mux.HandleFunc("/api/chat/stop", s.handleChatStop)
	// Session roaming MVP: the global event feed (any surface watches any
	// live turn) and the attach probe (is this session mid-stream?).
	mux.HandleFunc("/api/events", s.handleEvents)
	mux.HandleFunc("/api/sessions/{id}/attach", s.requireAPITokenForMutating(s.handleSessionAttach))
	mux.HandleFunc("/api/slash", s.requireAPITokenForMutating(s.handleSlash))
	mux.HandleFunc("/api/shell", s.requireAPITokenForMutating(s.handleShell))
	mux.HandleFunc("/api/codeblock/open", s.requireAPITokenForMutating(s.handleCodeBlockOpen))

	// Config
	mux.HandleFunc("/api/config", s.requireAPITokenForMutating(s.handleConfig))
	mux.HandleFunc("/api/config/reset", s.requireAPITokenForMutating(s.handleConfigReset))
	mux.HandleFunc("/api/config/lang", s.requireAPITokenForMutating(s.handleSetLanguage))
	mux.HandleFunc("/api/config/keys", s.handleListKeys)
	mux.HandleFunc("/api/config/key", s.requireAPITokenForMutating(s.handleSetKey))
	mux.HandleFunc("/api/config/models", s.handleListCustomModels)
	mux.HandleFunc("/api/config/model", s.requireAPITokenForMutating(s.handleConfigModel))
	mux.HandleFunc("/api/config/provider", s.requireAPITokenForMutating(s.handleConfigProvider))

	// Permission
	mux.HandleFunc("/api/permission/mode", s.requireAPITokenForMutating(s.handleSetPermissionMode))
	mux.HandleFunc("/api/permission/rules", s.requireAPITokenForMutating(s.handleToolRules))
	mux.HandleFunc("/api/permission/allow-tool", s.requireAPITokenForMutating(s.handleSessionToolAllow))
	mux.HandleFunc("/api/permission/respond", s.requireAPITokenForMutating(s.handlePermissionRespond))
	mux.HandleFunc("/api/permission/session-allow", s.requireAPITokenForMutating(s.handleSessionAllow))

	// Mesh — cross-machine message intake (peer iCode instances POST here;
	// auth via the shared ~/.icode/mesh.token in X-Mesh-Token).
	mux.HandleFunc("/api/mesh/messages", s.handleMeshMessages)
	mux.HandleFunc("/api/mesh/ping", s.handleMeshPing)

	// Checkpoints — Reasonix-style rewind history
	mux.HandleFunc("/api/checkpoints/", s.requireAPITokenForMutating(s.handleCheckpoints))
	mux.HandleFunc("/api/checkpoints/rewind", s.requireAPITokenForMutating(s.handleRewind))

	// Memory
	mux.HandleFunc("/api/memory/icode", s.requireAPITokenForMutating(s.handleMemory))
	mux.HandleFunc("/api/memory", s.requireAPITokenForMutating(s.handleMemory)) // alias used by the desktop `#` command

	// Knowledge base (local RAG) — status + single-document import
	mux.HandleFunc("/api/knowledge", s.handleKnowledge)
	mux.HandleFunc("/api/knowledge/import", s.requireAPITokenForMutating(s.handleKnowledgeImport))

	// Skills & Teams (Claude-Code-parity surfaces). Every mutation — install,
	// enable, source registration — can run or fetch third-party code, so it
	// carries the token; GET reads keep loopback trust.
	mux.HandleFunc("/api/skills", s.handleSkills)
	mux.HandleFunc("/api/skills/", s.requireAPITokenForMutating(s.handleSkillEnable))                      // POST/DELETE /api/skills/{name}/enable
	mux.HandleFunc("/api/skills/market", s.handleSkillMarket)                                              // GET built-in market/catalog
	mux.HandleFunc("/api/skills/market/", s.requireAPITokenForMutating(s.handleSkillMarketItem))           // POST install / DELETE {name}
	mux.HandleFunc("/api/skills/import", s.requireAPITokenForMutating(s.handleSkillImport))                // POST import local path
	mux.HandleFunc("/api/skills/source/list", s.requireAPITokenForMutating(s.handleSkillSourceList))       // POST probe remote skill source
	mux.HandleFunc("/api/skills/source/install", s.requireAPITokenForMutating(s.handleSkillSourceInstall)) // POST install from remote source
	mux.HandleFunc("/api/skills/sources", s.requireAPITokenForMutating(s.handleSkillSources))              // GET list / POST add saved sources
	mux.HandleFunc("/api/skills/sources/", s.requireAPITokenForMutating(s.handleSkillSources))             // DELETE /api/skills/sources/{src}
	mux.HandleFunc("/api/teams", s.handleTeams)
	mux.HandleFunc("/api/bgtasks", s.handleBgTasks)                                     // GET structured task list (Agents view)
	mux.HandleFunc("/api/bgtasks/", s.requireAPITokenForMutating(s.handleBgTaskCancel)) // POST /api/bgtasks/{id}/cancel
	mux.HandleFunc("/api/bots", s.handleBots)                                           // GET resident iBot squad status (Bot panel)
	mux.HandleFunc("/api/bots/", s.requireAPITokenForMutating(s.handleBotAction))       // POST message/wake/stop/start/approve

	// MCP (Model Context Protocol) server management — Reasonix-style tool
	// integration. Adding or trusting a server can execute arbitrary commands,
	// so every mutation is token-gated.
	mux.HandleFunc("/api/mcp", s.requireAPITokenForMutating(s.handleMCP))
	mux.HandleFunc("/api/mcp/test", s.requireAPITokenForMutating(s.handleMCPTest))
	mux.HandleFunc("/api/mcp/tools", s.handleMCPTools)
	mux.HandleFunc("/api/mcp/trust", s.requireAPITokenForMutating(s.handleMCPTrust))                // PUT {name, trust_mode}
	mux.HandleFunc("/api/mcp/resources", s.handleMCPResources)                                      // GET ?name=<server>
	mux.HandleFunc("/api/mcp/resource/read", s.requireAPITokenForMutating(s.handleMCPResourceRead)) // POST {server, uri}

	// Todo list (session-scoped scratchpad backing the TodoWrite tool)
	mux.HandleFunc("/api/todos/", s.requireAPITokenForMutating(s.handleTodos))

	// Analytics: token/cache/cost stats for a session
	mux.HandleFunc("/api/analytics/", s.handleAnalytics)

	// Workspaces — desktop project containers that group sessions
	mux.HandleFunc("/api/workspaces", s.requireAPITokenForMutating(s.handleWorkspaces))
	mux.HandleFunc("/api/workspaces/", s.requireAPITokenForMutating(s.handleWorkspaceByID))

	// Automations — WorkBuddy-style scheduled tasks. Creating one schedules
	// commands on this machine, so the write path carries the token.
	mux.HandleFunc("/api/automations", s.requireAPITokenForMutating(s.handleAutomations))
	mux.HandleFunc("/api/automations/", s.requireAPITokenForMutating(s.handleAutomationByID))

	// Git workbench — desktop "review diffs → stage → commit" panel
	mux.HandleFunc("/api/git/status", s.handleGitStatus)
	mux.HandleFunc("/api/git/diff", s.handleGitDiff)
	mux.HandleFunc("/api/git/stage", s.requireAPITokenForMutating(s.handleGitStage))
	mux.HandleFunc("/api/git/unstage", s.requireAPITokenForMutating(s.handleGitUnstage))
	mux.HandleFunc("/api/git/commit", s.requireAPITokenForMutating(s.handleGitCommit))
	mux.HandleFunc("/api/git/discard", s.requireAPITokenForMutating(s.handleGitDiscard))
	mux.HandleFunc("/api/git/branches", s.handleGitBranches)
	mux.HandleFunc("/api/git/checkout", s.requireAPITokenForMutating(s.handleGitCheckout))
	mux.HandleFunc("/api/git/commit-message", s.requireAPITokenForMutating(s.handleGitCommitMessage))

	// File tree
	mux.HandleFunc("/api/files", s.requireAPITokenForMutating(s.handleFiles))

	// Voice transcription (desktop voice buttons)
	mux.HandleFunc("/api/voice", s.requireAPITokenForMutating(s.handleVoice))

	// Static frontend — serve the desktop UI at /
	mux.HandleFunc("/", s.handleFrontend)

	// Recover middleware first: a handler panic becomes a clean 500 + stack
	// trace in desktop.log instead of crashing the whole desktop process.
	handler := s.corsMiddleware(s.authMiddleware(sameOriginGuard(s.serverOrigin, hostGuard(recoverMiddleware(mux)))))

	addr := fmt.Sprintf("127.0.0.1:%d", s.port)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return 0, fmt.Errorf("listen: %w", err)
	}
	s.listener = listener
	s.port = listener.Addr().(*net.TCPAddr).Port

	s.httpSrv = &http.Server{
		Handler:           handler,
		ReadTimeout:       30 * time.Second,
		ReadHeaderTimeout: 10 * time.Second,
		// WriteTimeout is deliberately 0 (unbounded): the /api/chat handler
		// streams SSE for agentic turns that legitimately run many minutes
		// (up to maxToolRounds × model latency + build/test time). An absolute
		// write deadline would tear the connection down mid-turn — the client
		// sees "⏹ 已中断生成" at the deadline regardless of activity. Liveness
		// is instead bounded by r.Context() (cancelled on client disconnect)
		// plus the engine's per-turn tool-round cap.
		WriteTimeout:   0,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20, // 1 MiB — bound the request header size
	}

	// Write port to a temp file so the Electron app can discover it
	s.writePortFile(s.port)

	// Publish the multi-instance registry entry (keyed by cwd) and reap
	// entries left behind by crashed peers. Legacy single `port` file above
	// stays the "most recent instance" pointer for older clients; the
	// registry lets cwd-aware clients (VS Code) pick THE instance serving
	// their project when several run side by side.
	s.publishRegistry()

	// Optional dedicated mesh listener: cross-machine peer message intake.
	// Off by default; when server.mesh_listen is set (e.g. "0.0.0.0:8788") a
	// minimal mux serves ONLY /api/mesh/messages, gated by X-Mesh-Token —
	// the main browser-facing API stays loopback-only.
	if ml := strings.TrimSpace(s.cfg.Server.MeshListen); ml != "" {
		meshMux := http.NewServeMux()
		meshMux.HandleFunc("/api/mesh/messages", s.handleMeshMessages)
		meshMux.HandleFunc("/api/mesh/ping", s.handleMeshPing)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[mesh] listener panic: %v", r)
				}
			}()
			log.Printf("[mesh] inbound listener on %s (token-gated)", ml)
			if err := http.ListenAndServe(ml, meshMux); err != nil {
				log.Printf("[mesh] listener stopped: %v", err)
			}
		}()
	}

	// Optional remote-control listener (手机远程查看/发指令 — Claw parity).
	// Off by default; when server.remote_listen is set (e.g. "0.0.0.0:8789")
	// a minimal mux serves the phone-friendly /remote page and /api/remote/*
	// endpoints, gated by the same Bearer apiToken as the main API.
	if rl := strings.TrimSpace(s.cfg.Server.RemoteListen); rl != "" {
		remoteMux := http.NewServeMux()
		remoteMux.HandleFunc("/remote", s.handleRemotePage)
		remoteMux.HandleFunc("/remote/", s.handleRemotePage)
		remoteMux.HandleFunc("/api/remote/status", s.requireAPIToken(s.handleRemoteStatus))
		remoteMux.HandleFunc("/api/remote/prompt", s.requireAPIToken(s.handleRemotePrompt))
		remoteMux.HandleFunc("/api/remote/tasks", s.requireAPIToken(s.handleRemoteTasks))
		go func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[remote] listener panic: %v", r)
				}
			}()
			log.Printf("[remote] control listener on %s (token-gated) — 手机浏览器访问 http://<ip>:%s/remote?token=%s",
				rl, remotePort(rl), s.apiToken)
			if err := http.ListenAndServe(rl, remoteMux); err != nil {
				log.Printf("[remote] listener stopped: %v", err)
			}
		}()
	}

	// Register any user-defined (custom) models that were persisted in the
	// config file so the engine can resolve them at chat time.
	for _, m := range s.cfg.Models {
		if m.Custom {
			s.registerCustomModel(m)
		}
	}

	// Initialise the MCP pool: connect every enabled MCP server configured in
	// the user config and surface its tools to the conversation engine.
	//
	// SHARED POOL PATH: when the app layer injects its pool (MCPPool), the
	// connections, tools/list_changed auto-refresh, and trust-mode policy all
	// live in app.initMCPPool / App.RefreshMCPTools — this block must NOT run,
	// or it would overwrite the pool's OnToolsChanged callback with a local
	// one. The self-built path below only serves direct server.New callers
	// (tests/legacy) that do not pass a pool.
	//
	// IMPORTANT: an enabled-but-unreachable MCP server (or a stdio subprocess
	// that never responds) can block its connect for up to the client's own
	// 30s call timeout. Doing this synchronously on the boot path used to block
	// bootDesktopBackend *before the WebView2 window even opened* — the classic
	// "桌面启动卡死". Connect in the background with a bounded context so the
	// server (and the desktop window) come up immediately; MCP tools simply
	// populate when the connections succeed.
	if s.mcpPool == nil {
		s.mcpPool = mcp.NewPool()
		s.mcpToolNames = make(map[string]bool)
		// Auto-refresh the engine's MCP tool registry when a connected server
		// signals notifications/tools/list_changed (Reasonix parity).
		s.mcpPool.SetOnToolsChanged(func(name string) {
			log.Printf("[iCode MCP] tool list changed on %s — refreshing registry", name)
			s.refreshMCPTools()
		})
		go func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[iCode MCP] init panic: %v", r)
				}
			}()
			mcpCtx, mcpCancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer mcpCancel()

			mcpList := s.cfg.MCP
			// WorkBuddy bridge: auto-import connectors from ~/.workbuddy/mcp.json so
			// servers configured in WorkBuddy are usable here without re-configuring.
			if s.cfg.ImportWorkBuddyEnabled() {
				if imported, err := config.LoadWorkBuddyMCP(config.WorkBuddyMCPPath(), mcpList); err != nil {
					log.Printf("[iCode MCP] workbuddy import skipped: %v", err)
				} else if len(imported) > 0 {
					log.Printf("[iCode MCP] imported %d server(s) from WorkBuddy mcp.json", len(imported))
					mcpList = append(mcpList, imported...)
				}
			}
			// Connect every enabled server CONCURRENTLY (each bounded by mcpCtx) so
			// a slow/unreachable server can never serialise the others or the boot
			// path. The shared 20s deadline caps total wall time even with many
			// connectors imported from WorkBuddy.
			var wg sync.WaitGroup
			for _, mc := range mcpList {
				if !mc.Enabled {
					continue
				}
				wg.Add(1)
				go func(mc config.MCPServerCfg) {
					defer wg.Done()
					// A panic connecting one server must not hang wg.Wait.
					defer func() {
						if r := recover(); r != nil {
							log.Printf("[iCode MCP] connect %q panic recovered: %v", mc.Name, r)
						}
					}()
					if err := s.mcpPool.Add(mcpCtx, mcp.ServerConfigFrom(mc)); err != nil {
						log.Printf("[iCode MCP] failed to connect %q: %v", mc.Name, err)
					}
				}(mc)
			}
			wg.Wait()
			log.Printf("[iCode MCP] background connect finished")
			s.refreshMCPTools()
		}()
	}

	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[iCode Server] Serve panic recovered: %v", r)
			}
		}()
		log.Printf("[iCode Server] Listening on http://%s", listener.Addr().String())
		if err := s.httpSrv.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Printf("[iCode Server] Error: %v", err)
		}
	}()

	return s.port, nil
}

// Port returns the actual port.
func (s *Server) Port() int { return s.port }

// Shutdown gracefully stops the server.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.httpSrv != nil {
		if err := s.httpSrv.Shutdown(ctx); err != nil {
			return err
		}
	}
	s.cleanupPortFile()
	// Remove the multi-instance registry entry as well (own cwd only — a
	// peer serving a different project keeps its record).
	if s.registryCWD != "" {
		removeRegistryEntry(s.registryCWD)
	}
	return nil
}

// ============================================================================
// Handlers
// ============================================================================

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	// "app" lets clients distinguish this server from any unrelated dev
	// server that happens to answer a probed port with a 200: the desktop
	// and VS Code discovery only adopt a backend whose health payload
	// identifies as iCode.
	writeJSON(w, http.StatusOK, map[string]any{
		"app":     "icode",
		"status":  "ok",
		"version": s.version,
		"uptime":  time.Now().Format(time.RFC3339),
	})
}

// handleUpdateCheck reports whether a newer release is available on GitHub.
// Failures (offline, rate limit) return 200 with available=false so the UI
// never shows a scary error for a background check.
//
// The result is served from the background auto-check cache when it is fresh
// (D6 auto-update loop): the desktop polls this on startup and once a day, so
// a cached answer keeps the UI instant instead of blocking on GitHub.
func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if cached, ok := s.updateCache(); ok {
		writeJSON(w, http.StatusOK, cached)
		return
	}
	info, err := update.Check(s.version)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"available": false, "current": strings.TrimPrefix(s.version, "v"), "error": err.Error(),
		})
		return
	}
	s.setUpdateCache(info)
	writeJSON(w, http.StatusOK, info)
}

// handleUpdateApply performs an in-place self-update: downloads the matching
// release asset, swaps the running binary and reports whether a restart is
// needed (Rolled). This closes the desktop auto-update loop — the UI used to
// only link to the GitHub release page.
func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	res, err := update.Upgrade(r.Context(), s.version)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// Drop the cache so a follow-up check re-queries GitHub instead of
	// reporting the (now installed) version as available.
	s.setUpdateCache(nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      res.Skipped == "",
		"from":    res.From,
		"to":      res.To,
		"path":    res.Path,
		"rolled":  res.Rolled,
		"skipped": res.Skipped,
	})
}

// handleUpdateRestart closes the auto-update loop's final step: relaunches
// the (already swapped) binary and exits, so "restart to take effect" becomes
// a single click. The relaunch is detached with a 2s delay so this process can
// release the single-instance mutex first; the HTTP response is flushed before
// the delayed shutdown.
func (s *Server) handleUpdateRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	exe, err := os.Executable()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	dir, base := filepath.Dir(exe), filepath.Base(exe)
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		// cd is set to the exe dir so the bare filename needs no quoting
		// (a quoted path inside "cmd /C ... & start ..." breaks cmd's quote rules).
		cmd = exec.Command("cmd", "/C", "timeout /t 2 /nobreak >nul & start \"\" "+base)
	} else {
		cmd = exec.Command("sh", "-c", "sleep 2; exec ./"+base)
	}
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	// Detach: let the spawned child outlive this process.
	go func() { _ = cmd.Wait() }()

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	// Flush the response, then exit so the mutex is released before the
	// delayed relaunch fires. SQLite writes are transactional (WAL); the
	// 600ms grace covers the response flush.
	go func() {
		time.Sleep(600 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if shErr := s.Shutdown(ctx); shErr != nil {
			log.Printf("[iCode Server] shutdown before relaunch failed: %v", shErr)
		}
		os.Exit(0)
	}()
}

// updateCache returns the cached update info when it is fresh (< 1 day).
func (s *Server) updateCache() (*update.Info, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updateCheckedAt.IsZero() || time.Since(s.updateCheckedAt) > 24*time.Hour {
		return nil, false
	}
	return s.updateInfo, s.updateInfo != nil
}

func (s *Server) setUpdateCache(info *update.Info) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updateInfo = info
	s.updateCheckedAt = time.Now()
}

// startUpdateAutoCheck does a silent startup check (and refreshes it daily)
// so the desktop can show an "update available" badge the moment it opens —
// the second half of the D6 auto-update loop.
func (s *Server) startUpdateAutoCheck() {
	if !s.cfg.Update.AutoUpdate {
		return // user disabled auto-check
	}
	go func() {
		s.runUpdateCheck()
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		for range t.C {
			if !s.cfg.Update.AutoUpdate {
				return
			}
			s.runUpdateCheck()
		}
	}()
}

func (s *Server) runUpdateCheck() {
	info, err := update.Check(s.version)
	if err != nil {
		return // offline / rate-limited — silently skip, cache stays empty
	}
	s.setUpdateCache(info)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	providers := s.reg.List()
	totalModels := len(s.reg.ListAllModels())
	sessions, _ := s.store.List(100, 0)
	cwd, _ := os.Getwd()

	writeJSON(w, http.StatusOK, map[string]any{
		"providers":    providers,
		"total_models": totalModels,
		"sessions":     len(sessions),
		"port":         s.port,
		"db_active":    s.db != nil,
		"cwd":          cwd,
	})
}

// writePortFile publishes the discovery payload for local clients (VS Code
// extension, desktop browser mode). It carries BOTH the port and the
// per-launch Bearer token that guards privileged mutating endpoints, as JSON
// so clients can extend fields without another format break. 0600: the file
// now carries a secret, so it is restricted to the owning user; removing the
// file first ensures a leftover 0644 file from an older build cannot keep the
// looser mode.
func (s *Server) writePortFile(port int) {
	dir := filepath.Join(os.TempDir(), "icode")
	os.MkdirAll(dir, 0700)
	payload, err := json.Marshal(struct {
		Port  int    `json:"port"`
		Token string `json:"token"`
	}{port, s.apiToken})
	if err != nil {
		return
	}
	portPath := filepath.Join(dir, "port")
	os.Remove(portPath)
	os.WriteFile(portPath, payload, 0600)
}

func (s *Server) cleanupPortFile() {
	dir := filepath.Join(os.TempDir(), "icode")
	portPath := filepath.Join(dir, "port")
	// Only remove OUR file: a second server instance may have overwritten it
	// already, and blindly deleting would blind the still-running peer.
	data, err := os.ReadFile(portPath)
	if err != nil {
		return
	}
	var cur struct {
		Port  int    `json:"port"`
		Token string `json:"token"`
	}
	if json.Unmarshal(data, &cur) != nil || cur.Token != s.apiToken {
		return
	}
	os.Remove(portPath)
}

// publishRegistry writes this instance's multi-instance registry entry and
// kicks off a sweep of entries whose backend died without cleanup. Failures
// are non-fatal: the legacy port file above already covers discovery, the
// registry only makes it multi-instance-correct.
func (s *Server) publishRegistry() {
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	s.registryCWD = cwd
	if werr := writeRegistryEntry(registryEntry{
		Port:    s.port,
		Token:   s.apiToken,
		PID:     os.Getpid(),
		CWD:     cwd,
		Started: time.Now(),
	}); werr != nil {
		return
	}
	go sweepRegistry(cwd, 30*time.Second)
}

// ============================================================================
// Helpers
// ============================================================================

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// ============================================================================
// MCP (Model Context Protocol) — server management & tool integration
// ============================================================================

// refreshMCPTools re-registers every discovered MCP tool into the conversation
// engine, replacing any previously-registered MCP tools. Tools from disabled
// or disconnected servers are dropped.
//
// SHARED POOL PATH: when the server runs on the app-level pool, the refresh
// (registry diff + trust-mode policy) is delegated to App.RefreshMCPTools via
// the MCPRefresh callback so there is exactly one registry owner.
func (s *Server) refreshMCPTools() {
	if s.engine == nil {
		return
	}
	if s.mcpRefresh != nil {
		s.mcpRefresh()
		return
	}
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()

	// Remove stale MCP tools registered in a previous refresh.
	for name := range s.mcpToolNames {
		s.engine.UnregisterTool(name)
	}
	s.mcpToolNames = make(map[string]bool)

	for _, def := range s.mcpPool.AllTools() {
		s.engine.RegisterTool(&mcp.ToolAdapter{ToolDef: def, Pool: s.mcpPool})
		s.mcpToolNames[def.Name] = true
	}

	// Enforce per-server trust modes in the permission gate (P1 hardening):
	// without this, trust_mode was stored and displayed but never applied, so
	// an untrusted MCP server's write tools executed unprompted in yolo/auto.
	trustByServer := make(map[string]string)
	for _, m := range s.cfg.MCP {
		if m.TrustMode != "" {
			trustByServer[m.Name] = m.TrustMode
		}
	}
	if s.gate != nil && len(trustByServer) > 0 {
		policy := make(map[string]string)
		for serverName, defs := range s.mcpPool.AllToolsByServer() {
			mode := trustByServer[serverName]
			if mode == "" || mode == "all" {
				continue
			}
			for _, def := range defs {
				policy[def.Name] = mode
			}
		}
		s.gate.SetMCPPolicy(policy)
	}
}

// isProviderDisabled reports whether a provider has been turned off in the
// config. Disabled providers are hidden from the model/key lists and
// deregistered from the live registry so they cannot be used for chat.
func (s *Server) isProviderDisabled(name string) bool {
	if pc, ok := s.cfg.Providers[name]; ok {
		return pc.Disabled
	}
	return false
}

// isCustomModelID reports whether a model id is a registered user-defined
// custom model (used to avoid double-listing them in /api/models).
func (s *Server) isCustomModelID(id string) bool {
	if id == "" {
		return false
	}
	for _, m := range s.cfg.Models {
		if m.Custom && (m.ID == id || m.ModelID == id) {
			return true
		}
	}
	return false
}

// firstLine returns the first non-empty line of s, truncated to max runes.
func firstLine(s string, max int) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			r := []rune(line)
			if len(r) > max {
				return string(r[:max]) + "…"
			}
			return line
		}
	}
	return ""
}

// registerCustomModel registers a user-defined model in the live registry so
// the engine can resolve it at chat time. It is registered under its canonical
// id (provider/model_id) and also under its raw provider model id, because the
// desktop UI sometimes sends one and sometimes the other.
func (s *Server) registerCustomModel(m config.ModelCfg) {
	if m.ID == "" {
		m.ID = config.ModelKey(m.Provider, m.ModelID)
	}
	info := types.ModelInfo{
		ID:              m.ID,
		Name:            m.Name,
		Provider:        m.Provider,
		ContextWindow:   m.ContextWindow,
		MaxOutputTokens: m.MaxOutput,
	}
	// The wire name: the provider's API knows the bare model id, not the
	// "provider/model_id" registry key. Without this, custom models on bare-
	// name gateways (agnes/zhipu/sensenova) send the composite ID and fail
	// with 503 model_not_found. See types.ModelInfo.WireModel.
	if m.ModelID != "" && m.ModelID != m.ID {
		info.APIModelID = m.ModelID
	}
	s.reg.RegisterCustomModel(info, m.ModelID)
}

// handleFrontend serves the embedded desktop UI (or falls back to disk files
// during development). API routes are handled by the dedicated handlers.
func (s *Server) handleFrontend(w http.ResponseWriter, r *http.Request) {
	// API routes are handled by other handlers
	if len(r.URL.Path) >= 4 && r.URL.Path[:4] == "/api" {
		http.NotFound(w, r)
		return
	}

	// Strategy 1: Embedded frontend (from go:embed, always available in
	// the self-contained binary). This is the primary path for the
	// desktop launcher — no disk files needed.
	if embeddedFrontend != nil {
		path := r.URL.Path
		if path == "/" || path == "" {
			path = "/index.html"
		}
		path = strings.TrimPrefix(path, "/")
		data, err := fs.ReadFile(embeddedFrontend, path)
		if err == nil {
			// Set content type based on extension
			if strings.HasSuffix(path, ".css") {
				w.Header().Set("Content-Type", "text/css")
			} else if strings.HasSuffix(path, ".js") {
				w.Header().Set("Content-Type", "application/javascript")
			} else if strings.HasSuffix(path, ".html") {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
			} else if strings.HasSuffix(path, ".svg") {
				w.Header().Set("Content-Type", "image/svg+xml")
			}
			w.Write(data)
			return
		}
	}

	// Strategy 2: Disk files (for development without rebuild).
	candidates := []string{
		filepath.Join("desktop", "dist", "index.html"),
		filepath.Join("desktop", "index.html"),
		filepath.Join("..", "desktop", "dist", "index.html"),
	}

	for _, indexPath := range candidates {
		if _, err := os.Stat(indexPath); err == nil {
			if r.URL.Path == "/" || r.URL.Path == "" {
				http.ServeFile(w, r, indexPath)
				return
			}
			// Serve static assets (CSS/JS) relative to the chosen dir.
			dir := filepath.Dir(indexPath)
			fs := http.FileServer(http.Dir(dir))
			http.StripPrefix("/", fs).ServeHTTP(w, r)
			return
		}
	}

	// No UI found, show API info
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<html><body style="font-family:system-ui;padding:40px;background:#1e1e2e;color:#cdd6f4">
<h1>iCode API Server</h1><p>Desktop UI not found. Expected <code>desktop/index.html</code>.</p>
<p>API available at <a href="/api/health" style="color:#89b4fa">/api/health</a></p></body></html>`)
}

// recoverMiddleware turns any panic in a handler (or a goroutine it spawns
// that panics before returning) into a clean HTTP 500 and logs the full stack
// to desktop.log. Without this, a single bad request could crash the whole
// desktop process. net/http already recovers per-request, but this also
// captures the stack for diagnosis instead of losing it to a console-less
// (-H windowsgui) build.
func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rv := recover(); rv != nil {
				log.Printf("[server] PANIC recovered %s %s: %v\n%s", r.Method, r.URL.Path, rv, debug.Stack())
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" || strings.HasPrefix(r.URL.Path, "/") && !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		if isLocalRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		authHeader := r.Header.Get("Authorization")
		token := strings.TrimPrefix(authHeader, "Bearer ")
		if token != "" && token == s.apiToken {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
}

func isLocalRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

func (s *Server) APIToken() string {
	return s.apiToken
}

// serverOrigin returns the canonical http origin that this server presents.
// The desktop renderer is served from this same origin, so every legitimate
// browser-side request is same-origin; CORS is only shared with that exact
// origin rather than reflecting any localhost page.
func (s *Server) serverOrigin() string {
	host := "127.0.0.1"
	if s.listener != nil {
		if a := s.listener.Addr(); a != nil {
			host, _, _ = net.SplitHostPort(a.String())
		}
	}
	return fmt.Sprintf("http://%s:%d", host, s.port)
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowedOrigin := ""
		// Only ever reflect the exact origin this server itself serves. Any other
		// origin (e.g. a malicious page loaded from a different localhost port)
		// gets no CORS headers, so cross-site reads fail.
		if origin != "" {
			if origin == s.serverOrigin() {
				allowedOrigin = origin
			}
		}
		w.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

		if !strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Security-Policy",
				"default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; connect-src 'self'")
		}

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostGuard rejects requests whose Host header is not loopback. The server
// binds 127.0.0.1 only, so any other Host value is a DNS-rebinding attempt
// (attacker page resolves a hostname to 127.0.0.1 and same-origin policies
// then treat the requests as same-site). GET reads like /api/files and
// /api/sessions would otherwise be readable cross-origin.
func hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(r.Host); err == nil {
			host = h
		}
		switch host {
		case "127.0.0.1", "::1", "localhost":
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "forbidden host", http.StatusForbidden)
		}
	})
}

// sameOriginGuard rejects state-changing cross-origin requests (CSRF). The
// browser attaches an Origin header to every POST/PUT/DELETE; a cross-site page
// (or a malicious localhost page from a different port) carries a foreign
// Origin and is refused. Requests with no Origin at all (CLI, Node/VS Code
// extension, curl) are trusted — they are not subject to browser CSRF.
//
// serverOrigin is evaluated per-request because the actual port is only known
// after the listener is bound.
func sameOriginGuard(serverOrigin func() string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && strings.HasPrefix(r.URL.Path, "/api/") {
			if origin := r.Header.Get("Origin"); origin != "" && origin != serverOrigin() {
				http.Error(w, "cross-origin request denied", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// handleTodos serves the session-scoped todo list at /api/todos/{sessionID}.
//
//	GET  → { items: [...], counts: {pending, in_progress, completed, total} }
//	POST → replaces the list (used by the desktop for manual edits; the
//	       model-driven flow goes through the todo_write tool instead)
