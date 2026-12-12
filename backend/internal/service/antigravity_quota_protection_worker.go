package service

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"
)

// The picker only returns active OAuth accounts whose administrator has opted
// into quota protection. The durable claim is acquired by the usage reader
// immediately before contacting the provider, including for manual refreshes.
type antigravityQuotaProtectionPicker interface {
	ListDueAntigravityQuotaProtectionAccounts(context.Context, int) ([]*Account, error)
}

type AntigravityQuotaRefreshWorker struct {
	usage  *AccountUsageService
	picker antigravityQuotaProtectionPicker
	cancel context.CancelFunc
	done   chan struct{}
}

func NewAntigravityQuotaRefreshWorker(usage *AccountUsageService, repo AccountRepository) *AntigravityQuotaRefreshWorker {
	ctx, cancel := context.WithCancel(context.Background())
	picker, _ := repo.(antigravityQuotaProtectionPicker)
	worker := &AntigravityQuotaRefreshWorker{usage: usage, picker: picker, cancel: cancel, done: make(chan struct{})}
	if picker == nil || usage == nil || usage.antigravityQuotaFetcher == nil {
		close(worker.done)
		return worker
	}
	go worker.run(ctx)
	return worker
}

func (w *AntigravityQuotaRefreshWorker) Stop() {
	if w == nil || w.cancel == nil {
		return
	}
	w.cancel()
	<-w.done
}

func (w *AntigravityQuotaRefreshWorker) run(ctx context.Context) {
	defer close(w.done)
	for {
		timer := time.NewTimer(15*time.Second + time.Duration(rand.Int64N(int64(5*time.Second))))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			w.refreshDue(ctx)
		}
	}
}

func (w *AntigravityQuotaRefreshWorker) refreshDue(ctx context.Context) {
	accounts, err := w.picker.ListDueAntigravityQuotaProtectionAccounts(ctx, 32)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("antigravity_quota_refresh_pick_failed")
		}
		return
	}
	// Limit both parallelism and the number of pending goroutines per host.
	var group sync.WaitGroup
	defer group.Wait()
	slots := make(chan struct{}, 4)
	for _, account := range accounts {
		// The account can be disabled between the picker query and hydration.
		// Never fall through to the ordinary usage path for a revoked policy.
		if !antigravityProtectionActive(account) || !account.IsActive() || !account.Schedulable || !w.usage.antigravityQuotaFetcher.CanFetch(account) {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		group.Add(1)
		go func(a *Account) {
			defer group.Done()
			defer func() { <-slots }()
			probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			_, _ = w.usage.getAntigravityUsage(probeCtx, a, false)
		}(account)
	}
}
