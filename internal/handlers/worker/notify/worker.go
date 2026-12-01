// Package notify is the worker that claims due notifications and sends them.
package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/techorionai/constellation-pager/internal/domain"
)

// Sender claims and sends the notifications.
type Sender interface {
	// Claim takes at most limit due notifications with a lease.
	Claim(ctx context.Context, limit int) ([]domain.ClaimedNotification, error)
	// Process sends one notification and writes the result.
	Process(ctx context.Context, c domain.ClaimedNotification)
}

// Config is the config of the worker.
type Config struct {
	Sender Sender
	// Workers is the largest number of open sends.
	Workers int
	// Poll is the time between two claims.
	Poll time.Duration
	// StopWait is the longest time that Run waits for the open sends after it
	// canceled them.
	StopWait time.Duration
	Log      *slog.Logger
}

// Worker polls for due notifications.
type Worker struct {
	cfg Config
	sem chan struct{}
	wg  sync.WaitGroup
}

// New checks the config and makes the worker.
func New(cfg Config) (*Worker, error) {
	if cfg.Sender == nil || cfg.Workers < 1 || cfg.Poll <= 0 || cfg.StopWait <= 0 {
		return nil, errors.New("make the notification worker: the use cases, the workers, the poll interval, and the stop wait are required")
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Worker{cfg: cfg, sem: make(chan struct{}, cfg.Workers)}, nil
}

// Run polls until ctx ends. The end of ctx cancels the open sends, and each of
// them gives its notification back with no attempt counted. Run then waits for
// them at most StopWait.
func (w *Worker) Run(ctx context.Context) {
	t := time.NewTicker(w.cfg.Poll)
	defer t.Stop()
	for ctx.Err() == nil {
		w.poll(ctx)
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	done := make(chan struct{})
	go func() {
		w.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(w.cfg.StopWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		w.cfg.Log.WarnContext(context.WithoutCancel(ctx), "the notification worker stopped with open sends")
	}
}

func (w *Worker) poll(ctx context.Context) {
	free := cap(w.sem) - len(w.sem)
	if free <= 0 {
		return
	}
	claimed, err := w.cfg.Sender.Claim(ctx, free)
	if err != nil {
		if ctx.Err() == nil {
			w.cfg.Log.WarnContext(ctx, "the notification worker cannot claim notifications", "error_type", fmt.Sprintf("%T", err))
		}
		return
	}
	for _, c := range claimed {
		w.sem <- struct{}{}
		w.wg.Add(1)
		go func() {
			defer func() {
				<-w.sem
				w.wg.Done()
			}()
			w.cfg.Sender.Process(ctx, c)
		}()
	}
}
