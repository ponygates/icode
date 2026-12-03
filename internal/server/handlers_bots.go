package server

// Resident iBot endpoints (M2): the desktop's Bot panel lists the squad,
// sends messages to a bot, broadcasts a wake keyword, and stops everything.
// All mutating actions sit behind requireAPITokenForMutating like every
// other privileged write; the status listing keeps loopback GET trust.
//
//	  GET  /api/bots                 → {bots, history, dropped}
//	  POST /api/bots/{name}/message  → {ok, bot}        (user → bot 直发)
//	  POST /api/bots/wake            → {ok, woken}      (关键词广播)
//	  POST /api/bots/stop            → {ok}             (StopAll)
//
// The handlers are a thin wrapper over Engine.Bots() (agent.BotManager);
// bots are lazily materialised on the first hit, so CLI-only processes
// never pay for a squad they never use.

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ponygates/icode/internal/core/agent"
)

// botsHistoryLimit caps how much bus history one status poll returns — the
// bus itself keeps 256 (historyCap), but a 2s panel poll doesn't need all of
// it and JSON encoding 256 messages on every tick is waste.
const botsHistoryLimit = 60

// handleBots serves GET /api/bots: every bot's runtime snapshot plus the
// recent bus history and the drop counter (a non-zero dropped means some
// bot is spamming peers faster than they consume — panel surfaces it).
func (s *Server) handleBots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	m := s.engine.Bots()
	history := m.Bus().History()
	if len(history) > botsHistoryLimit {
		history = history[len(history)-botsHistoryLimit:]
	}
	writeJSON(w, http.StatusOK, botsStatusResponse{
		Bots:    m.Status(),
		History: history,
		Dropped: m.Bus().Dropped(),
	})
}

// botsStatusResponse is the GET /api/bots payload.
type botsStatusResponse struct {
	Bots    []agent.BotStatus `json:"bots"`
	History []agent.BotMessage `json:"history"`
	Dropped int               `json:"dropped"`
}

// handleBotAction serves the mutating POST routes under /api/bots/.
func (s *Server) handleBotAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/bots/")
	switch {
	case rest == "wake":
		s.handleBotsWake(w, r)
		return
	case rest == "stop":
		s.handleBotsStop(w, r)
		return
	case strings.HasSuffix(rest, "/message"):
		name := strings.TrimSuffix(rest, "/message")
		if name == "" {
			http.Error(w, "bot name required", http.StatusBadRequest)
			return
		}
		s.handleBotsMessage(w, r, name)
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

// handleBotsMessage serves POST /api/bots/{name}/message {"content": "..."}.
func (s *Server) handleBotsMessage(w http.ResponseWriter, r *http.Request, name string) {
	var body struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Content) == "" {
		http.Error(w, "content required", http.StatusBadRequest)
		return
	}
	if err := s.engine.Bots().SendTo(name, body.Content); err != nil {
		// 不存在的 bot 与满箱投递都归 404/409；文案里已带原因。
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		} else if strings.Contains(err.Error(), "inbox full") {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": name})
}

// handleBotsWake serves POST /api/bots/wake {"prompt": "..."}: delivers the
// prompt to every bot whose wake keywords match. Returns the woken names so
// the panel can highlight who picked it up.
func (s *Server) handleBotsWake(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Prompt string `json:"prompt"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Prompt) == "" {
		http.Error(w, "prompt required", http.StatusBadRequest)
		return
	}
	woken := s.engine.Bots().WakeMatching(body.Prompt)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "woken": woken})
}

// handleBotsStop serves POST /api/bots/stop: StopAll (process-shutdown or
// panel's "halt the squad" button). A stopped manager answers status with
// stopped bots and rejects further sends.
func (s *Server) handleBotsStop(w http.ResponseWriter, r *http.Request) {
	s.engine.Bots().StopAll()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
