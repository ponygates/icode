package tui

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// TestEndStreamBell verifies the task-completion bell: BEL (\x07) fires only
// when the turn ran ≥30s AND the bell is enabled — short turns and opt-out
// both stay silent.
func TestEndStreamBell(t *testing.T) {
	newTUI := func(bellOn bool, turnDur time.Duration) (*TUI, *bytes.Buffer) {
		buf := &bytes.Buffer{}
		tu := &TUI{
			theme: "dark", lang: "zh-CN", rawMode: false,
			bellOn: bellOn, writer: buf,
			streamDone: make(chan struct{}, 1),
		}
		tu.turnStart = time.Now().Add(-turnDur)
		return tu, buf
	}

	// Long turn + bell on → BEL present.
	tu, buf := newTUI(true, 40*time.Second)
	tu.EndStream()
	if !strings.Contains(buf.String(), "\x07") {
		t.Fatalf("expected BEL after a >30s turn (bell on): %q", buf.String())
	}

	// Short turn → silent.
	tu, buf = newTUI(true, 5*time.Second)
	tu.EndStream()
	if strings.Contains(buf.String(), "\x07") {
		t.Fatalf("unexpected BEL on a short turn: %q", buf.String())
	}

	// Long turn + bell off → silent.
	tu, buf = newTUI(false, 40*time.Second)
	tu.EndStream()
	if strings.Contains(buf.String(), "\x07") {
		t.Fatalf("unexpected BEL with bell disabled: %q", buf.String())
	}
}

// TestZeroTurnStartNeverRunsBell covers the EndStream/drainStream hand-off:
// turnStart is cleared before the streaming flag is observed as finished.
func TestZeroTurnStartNeverRunsBell(t *testing.T) {
	buf := &bytes.Buffer{}
	tu := &TUI{
		theme: "dark", lang: "en", rawMode: false,
		bellOn: true, writer: buf,
		streamDone: make(chan struct{}, 1),
	}
	tu.EndStream()
	if strings.Contains(buf.String(), "\x07") {
		t.Fatalf("zero turnStart must not look like a 292-year turn: %q", buf.String())
	}
	if got := tu.thinkingBar(); strings.Contains(got, "9223372036") || !strings.Contains(got, "0s") {
		t.Fatalf("zero turnStart rendered an invalid elapsed time: %q", got)
	}
}

// TestInterruptStreamingPaintsBeforeCallback verifies the acknowledgement is
// written to the always-visible thinking bar before cancellation starts.
func TestInterruptStreamingPaintsBeforeCallback(t *testing.T) {
	tu := newTestTUI()
	buf := &bytes.Buffer{}
	tu.writer = buf
	tu.rawMode = true
	tu.streaming = true
	tu.turnStart = time.Now()
	tu.width, tu.height = 100, 30
	tu.model = "test/model"
	tu.callback = &testCallback{onInterrupt: func() {
		if !strings.Contains(buf.String(), "正在中断") {
			t.Errorf("interrupt feedback was not painted before callback: %q", buf.String())
		}
	}}
	tu.interruptStreaming()
	if !tu.interrupting {
		t.Fatal("interrupting state was not set")
	}
	tu.EndStream()
	if tu.interrupting {
		t.Fatal("EndStream must clear the interrupting indicator")
	}
}

// TestInterruptFrameUsesCapturedState guards the render snapshot boundary:
// EndStream can clear live state while a previously captured streaming frame is
// still being assembled, but that frame must retain its acknowledgement.
func TestInterruptFrameUsesCapturedState(t *testing.T) {
	tu := newTestTUI()
	tu.streaming = true
	frame := tu.drawInputBox(100, 30, "", 0, true, "status", true)
	if !strings.Contains(frame, "正在中断") {
		t.Fatalf("captured interrupt state was lost during frame assembly: %q", frame)
	}
}
