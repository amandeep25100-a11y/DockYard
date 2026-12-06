package worker

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/dockyard/dockyard/internal/store"
)

// logBuffer batches build/runtime log lines. Writing one INSERT per output line
// would put the database on the critical path of a build, so lines are flushed
// on a short interval and on close.
type logBuffer struct {
	st           *store.Store
	deploymentID string
	mu           sync.Mutex
	lines        []store.BuildLog
	stop         chan struct{}
	done         chan struct{}
	closed       bool
}

func newLogBuffer(st *store.Store, deploymentID string, interval time.Duration) *logBuffer {
	b := &logBuffer{st: st, deploymentID: deploymentID, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(b.done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-b.stop:
				return
			case <-t.C:
				b.flush()
			}
		}
	}()
	return b
}

func (b *logBuffer) Write(stream, line string) {
	b.mu.Lock()
	b.lines = append(b.lines, store.BuildLog{Stream: stream, Line: line, CreatedAt: time.Now().UTC()})
	tooMany := len(b.lines) >= 200
	b.mu.Unlock()
	if tooMany {
		b.flush()
	}
}

func (b *logBuffer) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.mu.Unlock()
	close(b.stop)
	<-b.done
	b.flush()
}

func (b *logBuffer) flush() {
	b.mu.Lock()
	lines := b.lines
	b.lines = nil
	b.mu.Unlock()
	if len(lines) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.st.AppendBuildLogs(ctx, b.deploymentID, lines); err != nil && !errors.Is(err, context.Canceled) {
		if b.st.Log != nil {
			b.st.Log.Warn("flush build logs", "deployment_id", b.deploymentID, "error", err)
		}
	}
}

// runtimeLogBuffer writes container output with a ts column separate from the
// insert time.
type runtimeLogBuffer struct {
	st           *store.Store
	deploymentID string
	containerID  string
	mu           sync.Mutex
	lines        []store.BuildLog
	stop         chan struct{}
	done         chan struct{}
	closed       bool
}

func newRuntimeLogBuffer(st *store.Store, deploymentID, containerID string, interval time.Duration) *runtimeLogBuffer {
	b := &runtimeLogBuffer{st: st, deploymentID: deploymentID, containerID: containerID,
		stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(b.done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-b.stop:
				return
			case <-t.C:
				b.flush()
			}
		}
	}()
	return b
}

func (b *runtimeLogBuffer) Write(stream, line string) {
	b.mu.Lock()
	b.lines = append(b.lines, store.BuildLog{Stream: stream, Line: line, CreatedAt: time.Now().UTC()})
	tooMany := len(b.lines) >= 200
	b.mu.Unlock()
	if tooMany {
		b.flush()
	}
}

func (b *runtimeLogBuffer) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.mu.Unlock()
	close(b.stop)
	<-b.done
	b.flush()
}

func (b *runtimeLogBuffer) flush() {
	b.mu.Lock()
	lines := b.lines
	b.lines = nil
	b.mu.Unlock()
	if len(lines) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = b.st.AppendRuntimeLogs(ctx, b.deploymentID, b.containerID, lines)
}
