package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/logs"
)

// scanBarrier pauses a real file search at its first cancellation check.
type scanBarrier struct {
	context.Context
	once            sync.Once
	entered, resume chan struct{}
}

func (b *scanBarrier) Err() error {
	b.once.Do(func() {
		close(b.entered)
		select {
		case <-b.resume:
		case <-b.Context.Done():
		}
	})
	return b.Context.Err()
}

func TestFileScanSlotSharedByReadersNotOtherSupervisors(t *testing.T) {
	makeSupervisor := func() *Supervisor {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "cmd_config.json"), []byte(`{"log_file_enable":true,"log_file_path":"bot.log"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "bot.log"), []byte("[2026-01-02 12:34:56.000] [Core] [INFO] [test:1]: test\n"), 0600); err != nil {
			t.Fatal(err)
		}
		s := New(dir, 5)
		s.logFiles = logs.FileSource{DataDir: dir, Zone: "UTC"}
		return s
	}
	first, second := makeSupervisor(), makeSupervisor()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	barrier := &scanBarrier{Context: ctx, entered: make(chan struct{}), resume: make(chan struct{})}
	query := logs.FileQuery{Options: logs.Options{Limit: 1}}
	done := make(chan error, 1)
	go func() { _, err := first.FileLogReader()(barrier, query); done <- err }()
	select {
	case <-barrier.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, busy := first.FileLogReader()(ctx, query)
	other, err := second.FileLogReader()(ctx, query)
	close(barrier.resume)
	if err1 := <-done; err1 != nil {
		t.Fatal(err1)
	}
	if !errors.Is(busy, ErrFileScanBusy) || err != nil || other.Count != 1 {
		t.Fatalf("failed to isolate scans: busy=%v other=%+v err=%v", busy, other, err)
	}
	if _, err := first.FileLogReader()(ctx, query); err != nil {
		t.Fatalf("completed scan retained its slot: %v", err)
	}
}
