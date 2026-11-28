// Package debuglog writes timestamped diagnostics without ever logging the
// shared secret.
package debuglog

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const maxMemoryLines = 256

type Logger struct {
	mu      sync.Mutex
	file    *os.File
	lines   []string
	flushed int
}

func New(path string) (*Logger, error) {
	if path == "" {
		return &Logger{}, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	return &Logger{file: f}, nil
}

func (l *Logger) Printf(format string, args ...any) {
	if l == nil {
		return
	}
	line := fmt.Sprintf("%s %s\n", time.Now().Format(time.RFC3339Nano), fmt.Sprintf(format, args...))
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
	if len(l.lines) > maxMemoryLines {
		dropped := len(l.lines) - maxMemoryLines
		l.lines = append([]string(nil), l.lines[dropped:]...)
		l.flushed -= dropped
		if l.flushed < 0 {
			l.flushed = 0
		}
	}
	if l.file != nil {
		if _, err := l.file.WriteString(line); err == nil {
			l.flushed = len(l.lines)
		}
	}
}

func (l *Logger) SetFile(path string) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if path == "" {
		if l.file == nil {
			return nil
		}
		err := l.file.Close()
		l.file = nil
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	for _, line := range l.lines[l.flushed:] {
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close()
			return err
		}
	}
	if l.file != nil {
		_ = l.file.Close()
	}
	l.file = f
	l.flushed = len(l.lines)
	return nil
}

func (l *Logger) Lines(limit int) []string {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit <= 0 || limit > len(l.lines) {
		limit = len(l.lines)
	}
	return append([]string(nil), l.lines[len(l.lines)-limit:]...)
}

func (l *Logger) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.file.Close()
}
