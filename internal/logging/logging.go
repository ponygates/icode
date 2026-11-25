// Package logging provides local-only structured logging for iCode.
//
// The sink is a size-rotated JSON file under the user's home directory. There
// is intentionally no HTTP, OTel, or telemetry handler: diagnostics stay on
// the machine unless the user chooses to share the file manually.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Options configures the local sink. Zero values use the documented defaults.
type Options struct {
	Path       string
	Level      string
	MaxSizeMB  int
	MaxBackups int
}

// Logger owns the slog logger and its rolling file.
type Logger struct {
	*slog.Logger
	path   string
	closer io.Closer
}

// Path returns the active log file path.
func (l *Logger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Close flushes/closes the local file. It is safe to call more than once.
func (l *Logger) Close() error {
	if l == nil || l.closer == nil {
		return nil
	}
	return l.closer.Close()
}

// DefaultPath returns ~/.icode/logs/icode.log (or a cwd-relative fallback).
func DefaultPath() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(".icode", "logs", "icode.log")
	}
	return filepath.Join(home, ".icode", "logs", "icode.log")
}

// ParseLevel maps config values to slog levels. The second result is false for
// "off" (and empty after defaulting), letting Bootstrap skip creating a file.
func ParseLevel(s string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "info":
		return slog.LevelInfo, true
	case "debug":
		return slog.LevelDebug, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	case "off", "disabled", "none":
		return slog.LevelInfo, false
	default:
		return slog.LevelInfo, true
	}
}

// Open creates the local rolling sink. A disabled level returns (nil, nil) and
// does not create directories or files.
func Open(opts Options) (*Logger, error) {
	level, enabled := ParseLevel(opts.Level)
	if !enabled {
		return nil, nil
	}
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		path = DefaultPath()
	}
	maxMB := opts.MaxSizeMB
	if maxMB <= 0 {
		maxMB = 10
	}
	backups := opts.MaxBackups
	if backups <= 0 {
		backups = 3
	}
	w, err := OpenRotatingWriter(path, int64(maxMB)*1024*1024, backups)
	if err != nil {
		return nil, err
	}
	handler := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:     level,
		AddSource: true,
	})
	return &Logger{Logger: slog.New(handler), path: path, closer: w}, nil
}

// RotatingWriter is a small size-based rolling writer. It keeps the active file
// open for appends and rotates to path.1 .. path.N before a write would exceed
// maxSize. Writes are serialized; rotation closes the file first so Windows
// rename semantics do not leave a locked active log.
type RotatingWriter struct {
	mu         sync.Mutex
	path       string
	maxSize    int64
	maxBackups int
	file       *os.File
	size       int64
	closed     bool
}

// OpenRotatingWriter opens or creates path with owner-only permissions.
func OpenRotatingWriter(path string, maxSize int64, maxBackups int) (*RotatingWriter, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("logging: empty path")
	}
	if maxSize <= 0 {
		maxSize = 10 * 1024 * 1024
	}
	if maxBackups <= 0 {
		maxBackups = 3
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("logging: create log dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("logging: open %s: %w", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("logging: stat %s: %w", path, err)
	}
	return &RotatingWriter{path: path, maxSize: maxSize, maxBackups: maxBackups, file: f, size: info.Size()}, nil
}

// Write implements io.Writer.
func (w *RotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if len(p) == 0 {
		return 0, nil
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxSize {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

// Close closes the active file.
func (w *RotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	return w.file.Close()
}

func (w *RotatingWriter) rotateLocked() error {
	if err := w.file.Close(); err != nil {
		return fmt.Errorf("logging: close for rotation: %w", err)
	}
	// Drop the oldest backup, then shift .N-1 -> .N ... .1 -> .2.
	_ = os.Remove(w.path + fmt.Sprintf(".%d", w.maxBackups))
	for i := w.maxBackups - 1; i >= 1; i-- {
		old := w.path + fmt.Sprintf(".%d", i)
		newer := w.path + fmt.Sprintf(".%d", i+1)
		if err := os.Rename(old, newer); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("logging: rotate %s -> %s: %w", old, newer, err)
		}
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil {
		return fmt.Errorf("logging: rotate active file: %w", err)
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("logging: reopen after rotation: %w", err)
	}
	w.file = f
	w.size = 0
	return nil
}
