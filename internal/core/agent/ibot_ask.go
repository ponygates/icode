package agent

// 问答回路：bot 需要用户拍板时挂起等人（QBot 式"问答卡"）。
//
// 与审批回路（ibot_runtime.go）的分工：审批是门禁拦下了这次工具调用，
// 问答是模型自己不知道该走哪条路。两者共用同一套"登记 → 通知宿主 →
// 阻塞等待 → 超时/取消收场"的语义，但问答不碰权限——它只是把一道
// 多选题交给用户，答案原样回到模型手里。
//
// 为什么常驻 bot 需要它：没有这条回路，bot 遇到只有用户能决定的事
// （哪个目录、哪种方案、要不要继续）只能硬猜或原地结束，而
// ask_user_question 在常驻轮次里没有交互器，只会退化成一句错误。

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// botQuestionWait 是一次提问的默认等待上限。问答比审批更该有短上限：
// 审批等的是"要不要放行"，挂一小时只是慢；提问等的是"这一步往哪走"，
// 挂一小时等于这一轮白跑。到点按"无人回答"收场，让 bot 按最保守假设
// 继续并在回报里写明——这比替用户做决定安全，也比挂死一整夜便宜。
const botQuestionWait = 30 * time.Minute

// maxQuestionOptions 与 tool.AskUserTool 的上限保持一致（9 个选项）。
const maxQuestionOptions = 9

// PendingQuestion 是一条等待用户回答的多选题。
type PendingQuestion struct {
	ID        string    `json:"id"`
	Bot       string    `json:"bot"`
	Question  string    `json:"question"`
	Options   []string  `json:"options"`
	CreatedAt time.Time `json:"created_at"`
}

// pendingQuestion 在对外快照之外多带一个答案通道。
type pendingQuestion struct {
	PendingQuestion
	ch chan int
}

// resolve 投递一次答案；通道带缓冲且只投一次，不阻塞、不重复。
func (p *pendingQuestion) resolve(idx int) {
	select {
	case p.ch <- idx:
	default:
	}
}

// AskUser 登记一条待回答的问题，并阻塞到用户作答、超时或本轮被取消。
// 返回值是 0 基选项下标；任何非"用户作答"的结局都返回 -1 与原因——
// 调用方（tool.AskUserTool）会把它变成一条工具错误，模型据此继续。
//
// 只认已注册的 bot：这条通道和审批一样是给常驻小队开的，不接受任意外部
// 会话借道挂起。
func (m *BotManager) AskUser(ctx context.Context, bot, question string, options []string) (int, error) {
	name := strings.TrimSpace(bot)
	question = strings.TrimSpace(question)
	opts := make([]string, 0, len(options))
	for _, o := range options {
		if o = strings.TrimSpace(o); o != "" {
			opts = append(opts, o)
		}
	}
	if name == "" || question == "" || len(opts) == 0 {
		return -1, fmt.Errorf("提问需要 bot 名、问题与至少一个选项")
	}
	if len(opts) > maxQuestionOptions {
		opts = opts[:maxQuestionOptions]
	}

	m.mu.Lock()
	if _, ok := m.bots[name]; !ok {
		m.mu.Unlock()
		return -1, fmt.Errorf("bot %q 未注册", name)
	}
	m.seq++
	item := &pendingQuestion{
		PendingQuestion: PendingQuestion{
			ID:        fmt.Sprintf("botq-%d-%d", time.Now().UnixNano(), m.seq),
			Bot:       name,
			Question:  question,
			Options:   opts,
			CreatedAt: time.Now(),
		},
		ch: make(chan int, 1),
	}
	m.questions[item.ID] = item
	wait := m.questionWait
	hook := m.onQuestion
	m.mu.Unlock()

	if wait == 0 {
		wait = botQuestionWait
	}
	if hook != nil {
		hook(item.PendingQuestion)
	}
	defer func() {
		m.mu.Lock()
		delete(m.questions, item.ID)
		m.mu.Unlock()
	}()

	if wait < 0 {
		// 负值 = 一直等（直到用户作答或本轮被取消）。
		select {
		case idx := <-item.ch:
			return idx, nil
		case <-ctx.Done():
			return -1, fmt.Errorf("本轮已取消")
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case idx := <-item.ch:
		return idx, nil
	case <-timer.C:
		return -1, fmt.Errorf("等待用户回答超时")
	case <-ctx.Done():
		return -1, fmt.Errorf("本轮已取消")
	}
}

// AnswerQuestion 回答一条待答问题；index 是 0 基选项下标。
func (m *BotManager) AnswerQuestion(id string, index int) error {
	m.mu.Lock()
	item, ok := m.questions[id]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("question %q not found（可能已超时或已回答）", id)
	}
	if index < 0 || index >= len(item.Options) {
		return fmt.Errorf("选项 %d 超出范围（可选 1-%d）", index+1, len(item.Options))
	}
	item.resolve(index)
	return nil
}

// PendingQuestions 返回全部待答问题快照（按发起时间）。
func (m *BotManager) PendingQuestions() []PendingQuestion {
	m.mu.Lock()
	out := make([]PendingQuestion, 0, len(m.questions))
	for _, q := range m.questions {
		out = append(out, q.PendingQuestion)
	}
	m.mu.Unlock()
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].CreatedAt.Before(out[j-1].CreatedAt); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// SetQuestionWait 覆盖提问等待上限（测试用；<0 = 一直等）。
func (m *BotManager) SetQuestionWait(d time.Duration) {
	m.mu.Lock()
	m.questionWait = d
	m.mu.Unlock()
}

// SetQuestionHook 登记新问题挂起的回调（提醒用户来答）。传 nil 清除。
// 回调在 bot 的 goroutine 里同步调用，必须轻量。
func (m *BotManager) SetQuestionHook(fn func(PendingQuestion)) {
	m.mu.Lock()
	m.onQuestion = fn
	m.mu.Unlock()
}
