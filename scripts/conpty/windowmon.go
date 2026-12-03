//go:build windows

package main

import (
	"encoding/json"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

type windowInfo struct {
	HWND  uintptr `json:"hwnd"`
	Class string  `json:"class"`
	PID   uint32  `json:"pid"`
	Exe   string  `json:"exe"`
}

var consoleClasses = map[string]bool{
	"ConsoleWindowClass":            true,
	"CASCADIA_HOSTING_WINDOW_CLASS": true,
}

func visibleConsoleWindows() []windowInfo {
	var out []windowInfo
	cb := syscall.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
		if hwnd == 0 || !windows.IsWindowVisible(hwnd) {
			return 1
		}
		var classBuf [256]uint16
		n, err := windows.GetClassName(hwnd, &classBuf[0], int32(len(classBuf)))
		if err != nil || n <= 0 {
			return 1
		}
		class := windows.UTF16ToString(classBuf[:n])
		if !consoleClasses[class] {
			return 1
		}
		var pid uint32
		_, _ = windows.GetWindowThreadProcessId(hwnd, &pid)
		exe := ""
		if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid); err == nil {
			var buf [32768]uint16
			size := uint32(len(buf))
			if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err == nil {
				exe = windows.UTF16ToString(buf[:size])
			}
			windows.CloseHandle(h)
		}
		out = append(out, windowInfo{HWND: uintptr(hwnd), Class: class, PID: pid, Exe: exe})
		return 1
	})
	_ = windows.EnumWindows(cb, nil)
	return out
}

func emit(v any) {
	enc := json.NewEncoder(os.Stdout)
	_ = enc.Encode(v)
}

func main() {
	seen := make(map[uintptr]bool)
	for _, w := range visibleConsoleWindows() {
		seen[w.HWND] = true
	}
	emit(map[string]any{"type": "baseline", "windows": visibleConsoleWindows()})
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		for _, w := range visibleConsoleWindows() {
			if !seen[w.HWND] {
				seen[w.HWND] = true
				emit(map[string]any{"type": "new", "window": w})
			}
		}
	}
}
