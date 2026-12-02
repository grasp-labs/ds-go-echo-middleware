package fakes

import (
	"context"
	"fmt"
)

type MockLogger struct {
	infoCalled    bool
	warningCalled bool
	errorCalled   bool
	lastMsg       string
}

// Levels reports which levels were logged at.
func (l *MockLogger) Levels() (info, warning, err bool) {
	return l.infoCalled, l.warningCalled, l.errorCalled
}

func (l *MockLogger) Info(ctx context.Context, format string, args ...any) {
	l.infoCalled = true
	l.lastMsg = fmt.Sprintf(format, args...)
}

func (l *MockLogger) Warning(ctx context.Context, format string, args ...any) {
	l.warningCalled = true
	l.lastMsg = fmt.Sprintf(format, args...)
}

func (l *MockLogger) Error(ctx context.Context, format string, args ...any) {
	l.errorCalled = true
	l.lastMsg = fmt.Sprintf(format, args...)
}
