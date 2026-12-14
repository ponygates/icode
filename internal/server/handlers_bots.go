package server

// Resident iBot endpoints (M2): the desktop's Bot panel lists the squad,
// sends messages to a bot, broadcasts a wake keyword, and stops everything.
// All mutating actions sit behind requireAPITokenForMutating like every
// other privileged write; the status listing keeps loopback GET trust.
//
//	  GET  /api/bots                    → {bots, history, dropped, pending, questions}
//	  GET  /api/bots/{name}/transcript  → {turns}
//	  POST /api/bots/{name}/message     → {ok, bot}        (user → bot 直发)
//	  POST /api/bots/{name}/interrupt   → {ok}             (取消当前一轮)
//	  POST /api/bots/{name}/reset       → {ok}             (新对话/清空记忆)
//	  POST /api/bots/wake               → {ok, woken}      (关键词广播)
//	  POST /api/bots/stop               → {ok}             (StopAll)
//	  POST /api/bots/start              → {ok, restarted}  (RestartAll)
//	  POST /api/bots/approve            → {ok}             (裁决待审批)
//	  POST /api/bots/answer             → {ok}             (回答 bot 的提问)
//
//	  POST /api/bots/tell               → {ok, leader}      (任务派给主 bot)
//	  POST /api/bots/leader             → {ok, leader}      (查看/设置主 bot)
//	  POST /api/bots/add                → {ok, bot}         (按名或 .md 入群)
//	  POST /api/bots/create             → {ok, bot, path}   (AI 生成定义并入群)
//	  POST /api/bots/{name}/remove      → {ok, bot}         (移出群，定义保留)
//
// The handlers are a thin wrapper over Engine.Bots() (agent.BotManager).

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/core/agent"
	"github.com/ponygates/icode/internal/core/permission"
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
		Bots:      m.Status(),
		History:   history,
		Dropped:   m.Bus().Dropped(),
		Pending:   m.Pending(),
		Questions: m.PendingQuestions(),
		Leader:    m.Leader(),
		Report:    m.LeaderReport(),
	})
}

// botsStatusResponse is the GET /api/bots payload.
type botsStatusResponse struct {
	Bots      []agent.BotStatus       `json:"bots"`
	History   []agent.BotMessage      `json:"history"`
	Dropped   int                     `json:"dropped"`
	Pending   []agent.PendingApproval `json:"pending"`
	Questions []agent.PendingQuestion `json:"questions"`
	Leader    string                  `json:"leader"`
	// Report 是主 bot 最近一次实质汇报（tell 链路的终点）；无则 nil。
	// 客户端按 ID 去重，同一 ID 只展示一次。
	Report *agent.BotReport `json:"report,omitempty"`
}

// handleBotAction serves the routes under /api/bots/.
func (s *Server) handleBotAction(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/bots/")

	// Transcript is a read (GET) and can be larger than the status snapshot;
	// the desktop loads it only when a bot's chat view is open.
	if name, ok := botNameForSuffix(rest, "/transcript"); ok {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		turns, err := s.engine.Bots().Transcript(name)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "turns": turns})
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch {
	case rest == "wake":
		s.handleBotsWake(w, r)
		return
	case rest == "stop":
		s.handleBotsStop(w, r)
		return
	case rest == "start":
		s.handleBotsStart(w, r)
		return
	case rest == "approve":
		s.handleBotsApprove(w, r)
		return
	case rest == "answer":
		s.handleBotsAnswer(w, r)
		return
	case rest == "tell":
		s.handleBotsTell(w, r)
		return
	case rest == "leader":
		s.handleBotsLeader(w, r)
		return
	case rest == "add":
		s.handleBotsAdd(w, r)
		return
	case rest == "create":
		s.handleBotsCreate(w, r)
		return
	case strings.HasSuffix(rest, "/remove"):
		name, ok := botNameForSuffix(rest, "/remove")
		if !ok {
			http.Error(w, "bot name required", http.StatusBadRequest)
			return
		}
		if err := s.engine.Bots().RemoveBot(name); err != nil {
			writeBotActionError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": name})
		return
	case strings.HasSuffix(rest, "/message"):
		name, ok := botNameForSuffix(rest, "/message")
		if !ok {
			http.Error(w, "bot name required", http.StatusBadRequest)
			return
		}
		s.handleBotsMessage(w, r, name)
		return
	case strings.HasSuffix(rest, "/interrupt"):
		name, ok := botNameForSuffix(rest, "/interrupt")
		if !ok {
			http.Error(w, "bot name required", http.StatusBadRequest)
			return
		}
		if err := s.engine.Bots().Interrupt(name); err != nil {
			writeBotActionError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": name})
		return
	case strings.HasSuffix(rest, "/reset"):
		name, ok := botNameForSuffix(rest, "/reset")
		if !ok {
			http.Error(w, "bot name required", http.StatusBadRequest)
			return
		}
		if err := s.engine.Bots().Reset(name); err != nil {
			writeBotActionError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": name})
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

// botNameForSuffix splits "<name><suffix>" and rejects empty names.
func botNameForSuffix(rest, suffix string) (string, bool) {
	if !strings.HasSuffix(rest, suffix) {
		return "", false
	}
	name := strings.TrimSuffix(rest, suffix)
	if name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return name, true
}

// writeBotActionError maps manager errors to HTTP codes the panel can act on.
func writeBotActionError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	msg := err.Error()
	switch {
	case strings.Contains(msg, "not found"), strings.Contains(msg, "不在群里"), strings.Contains(msg, "找不到"):
		status = http.StatusNotFound
	case strings.Contains(msg, "正在执行"), strings.Contains(msg, "not running"),
		strings.Contains(msg, "已在群里"), strings.Contains(msg, "是主 bot"):
		status = http.StatusConflict
	}
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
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

// handleBotsTell serves POST /api/bots/tell {"message": "..."}: deliver the
// user's task to the current group leader only — the "talk to the manager"
// entry point. Returns the leader that took it.
func (s *Server) handleBotsTell(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Message) == "" {
		http.Error(w, "message required", http.StatusBadRequest)
		return
	}
	leader, err := s.engine.Bots().TellLeader(body.Message)
	if err != nil {
		writeBotActionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "leader": leader})
}

// handleBotsLeader serves POST /api/bots/leader {"name": "..."}: designate
// the group leader (who gets /tell tasks and reports back to the user).
func (s *Server) handleBotsLeader(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Name) == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}
	if err := s.engine.Bots().SetLeader(body.Name); err != nil {
		writeBotActionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "leader": body.Name})
}

// handleBotsAdd serves POST /api/bots/add {"source": "name-or-.md-path"}:
// load a bot definition and add it to the group (re-enabling a removed name).
func (s *Server) handleBotsAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Source) == "" {
		http.Error(w, "source required", http.StatusBadRequest)
		return
	}
	name, err := s.engine.Bots().AddBot(body.Source)
	if err != nil {
		writeBotActionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": name})
}

// botsCreateTimeout bounds POST /api/bots/create: the LLM generation is one
// model call (tens of seconds on slow providers); three minutes leaves headroom
// for a slow first token while still failing instead of hanging the panel.
const botsCreateTimeout = 3 * time.Minute

// handleBotsCreate serves POST /api/bots/create {"description": "..."}: turn
// one sentence of natural language into a bot definition file (LLM generation)
// and add the new bot to the group. Returns {"ok","bot","path"}.
func (s *Server) handleBotsCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Description) == "" {
		http.Error(w, "description required", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), botsCreateTimeout)
	defer cancel()
	name, path, err := s.engine.Bots().CreateBot(ctx, body.Description, "")
	if err != nil {
		// 生成失败多为模型/网络问题（502）；文件已存在是冲突（409）。
		status := http.StatusInternalServerError
		msg := err.Error()
		switch {
		case strings.Contains(msg, "已存在"):
			status = http.StatusConflict
		case strings.Contains(msg, "生成失败"), strings.Contains(msg, "没有可用的 name"):
			status = http.StatusBadGateway
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": msg, "path": path})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": name, "path": path})
}

// handleBotsStop serves POST /api/bots/stop: StopAll (process-shutdown or
// panel's "halt the squad" button). A stopped manager answers status with
// stopped bots and rejects further sends.
func (s *Server) handleBotsStop(w http.ResponseWriter, r *http.Request) {
	s.engine.Bots().StopAll()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleBotsStart serves POST /api/bots/start: rebuild every stopped bot
// from its recorded definition (the inverse of /stop).
func (s *Server) handleBotsStart(w http.ResponseWriter, r *http.Request) {
	n := s.engine.Bots().RestartAll()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarted": n})
}

// handleBotsApprove serves POST /api/bots/approve
// {"id":"botask-…","decision":"allow"|"allow_all"|"deny"}. A bot blocked on
// a gate "ask" resumes as soon as the decision lands; an unknown or already
// resolved id is a 404 so the panel can drop a stale row.
func (s *Server) handleBotsApprove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID       string `json:"id"`
		Decision string `json:"decision"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.ID) == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}
	var decision permission.Decision
	switch strings.ToLower(strings.TrimSpace(body.Decision)) {
	case "allow", "approve", "":
		decision = permission.DecisionAllow
	case "allow_all", "always":
		decision = permission.DecisionAllowAll
	case "deny", "reject":
		decision = permission.DecisionDeny
	default:
		http.Error(w, "decision must be allow | allow_all | deny", http.StatusBadRequest)
		return
	}
	if err := s.engine.Bots().Resolve(body.ID, decision); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": body.ID})
}

// handleBotsAnswer serves POST /api/bots/answer {"id":"botq-…","index":1}.
// index is the 0-based option position (the panel sends the clicked option's
// index). An unknown or already-answered id is a 404 so the panel can drop a
// stale card; an out-of-range index is a 400.
func (s *Server) handleBotsAnswer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID    string `json:"id"`
		Index int    `json:"index"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.ID) == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}
	if err := s.engine.Bots().AnswerQuestion(body.ID, body.Index); err != nil {
		status := http.StatusNotFound
		if strings.Contains(err.Error(), "超出范围") {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": body.ID})
}
