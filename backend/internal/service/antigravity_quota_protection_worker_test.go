//go:build unit

package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type quotaProtectionWorkerStore struct {
	AccountRepository
	accounts   []*Account
	started    chan int64
	inFlight   atomic.Int32
	unexpected atomic.Bool
}

func (r *quotaProtectionWorkerStore) ListDueAntigravityQuotaProtectionAccounts(context.Context, int) ([]*Account, error) {
	return r.accounts, nil
}

func (r *quotaProtectionWorkerStore) ClaimAntigravityQuotaRefresh(ctx context.Context, a *Account, force bool) (string, *UsageInfo, error) {
	if force || a.ID < 10 || !antigravityProtectionActive(a) {
		r.unexpected.Store(true)
	}
	active := r.inFlight.Add(1)
	if active > 4 {
		r.unexpected.Store(true)
	}
	defer r.inFlight.Add(-1)
	r.started <- a.ID
	<-ctx.Done()
	return "", nil, ctx.Err()
}

func (r *quotaProtectionWorkerStore) FinishAntigravityQuotaRefresh(context.Context, *Account, string, *UsageInfo) error {
	r.unexpected.Store(true)
	return errors.New("no lease was issued")
}

func TestAntigravityQuotaProtectionWorkerCancellationAndBudget(t *testing.T) {
	// The picker and hydration are separate. An account disabled between them
	// must not issue a probe, even if it still has usable OAuth credentials.
	repo := &quotaProtectionWorkerStore{started: make(chan int64, 16)}
	off := quotaProtectedAccount("off")
	off.Credentials["access_token"] = "SYNTHETIC_OFF"
	inactive := quotaProtectedAccount("enforce")
	inactive.Schedulable = false
	inactive.Credentials["access_token"] = "SYNTHETIC_INACTIVE"
	repo.accounts = []*Account{nil, off, inactive}
	for i := range 12 {
		account := quotaProtectedAccount("observe")
		account.ID = int64(i + 10)
		account.Credentials["access_token"] = "SYNTHETIC_ACTIVE"
		repo.accounts = append(repo.accounts, account)
	}
	usage := &AccountUsageService{accountRepo: repo, antigravityQuotaFetcher: &AntigravityQuotaFetcher{}}
	worker := NewAntigravityQuotaRefreshWorker(usage, repo)
	t.Cleanup(worker.Stop)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); worker.refreshDue(ctx) }()
	for range 4 {
		select {
		case id := <-repo.started:
			require.GreaterOrEqual(t, id, int64(10))
		case <-time.After(3 * time.Second):
			t.Fatal("refresh worker failed to start bounded probes")
		}
	}
	require.EqualValues(t, 4, repo.inFlight.Load())
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not propagate caller cancellation")
	}
	require.Zero(t, repo.inFlight.Load())
	require.False(t, repo.unexpected.Load())
	stopped := make(chan struct{})
	go func() { defer close(stopped); worker.Stop(); worker.Stop() }()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("worker Stop blocked on the next polling interval")
	}
}
