package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	antigravityRequestBudgetKey = "sub2api.antigravity.attempt_budget"
	// A normal request can exhaust two full three-attempt account cycles.
	// The upstream capacity protocol permits up to 60 one-second retries.
	// All sends count toward both limits, including credits and rectification.
	antigravityRequestAttempts  = 2 * antigravityMaxRetries
	antigravityCapacityAttempts = 1 + antigravityModelCapacityRetryMaxAttempts
	antigravityAdmissionWindow  = 90 * time.Second
)

var (
	errAntigravityAttemptLimit     = errors.New("antigravity request attempt limit reached")
	errAntigravityOutcomeUnknown   = errors.New("antigravity request outcome unknown")
	errAntigravityAlreadyCommitted = errors.New("antigravity response already committed")
	errAntigravityAdmissionChanged = errors.New("antigravity account eligibility changed before dispatch")
)

type antigravityBudgetContextKey struct{}

type antigravityAttemptBudget struct {
	mu                sync.Mutex
	attempts          int
	sent              int
	previousAccountID int64
	deadline          time.Time
	client            context.Context
	terminal          error
}

// The Gin context stays with the logical request across account changes. A
// request-local context value also carries the budget into nested retries when
// a non-HTTP caller (e.g. a connection check) has no Gin context.
func antigravityBudgetFor(ctx context.Context, c *gin.Context) *antigravityAttemptBudget {
	if c != nil {
		if existing, ok := c.Get(antigravityRequestBudgetKey); ok {
			if budget, ok := existing.(*antigravityAttemptBudget); ok {
				return budget
			}
		}
	}
	if budget, ok := ctx.Value(antigravityBudgetContextKey{}).(*antigravityAttemptBudget); ok {
		return budget
	}
	client := ctx
	if c != nil && c.Request != nil {
		client = c.Request.Context()
	}
	deadline := time.Now().Add(antigravityAdmissionWindow)
	for _, candidate := range []context.Context{ctx, client} {
		if earlier, ok := candidate.Deadline(); ok && earlier.Before(deadline) {
			deadline = earlier
		}
	}
	budget := &antigravityAttemptBudget{deadline: deadline, client: client}
	if c != nil {
		c.Set(antigravityRequestBudgetKey, budget)
	}
	return budget
}

func isAntigravityAttemptTerminal(err error) bool {
	return errors.Is(err, errAntigravityAdmissionChanged) || errors.Is(err, errAntigravityAttemptLimit) || errors.Is(err, errAntigravityOutcomeUnknown) ||
		errors.Is(err, errAntigravityAlreadyCommitted) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

// The outer handlers must not treat these failures as an account-switch
// signal. Preserve an already committed stream instead of appending JSON.
func (s *AntigravityGatewayService) endAntigravityAttempt(c *gin.Context, err error, googleProtocol bool) error {
	if c == nil || c.Writer == nil || c.Writer.Written() || IsResponseCommitted(c) {
		return err
	}
	status, message := http.StatusBadGateway, "Upstream request outcome is unknown"
	switch {
	case errors.Is(err, context.Canceled):
		status, message = antigravityStatusClientClosed, "Client disconnected before upstream response"
	case errors.Is(err, context.DeadlineExceeded):
		status, message = http.StatusGatewayTimeout, "Upstream request deadline reached"
	case errors.Is(err, errAntigravityAttemptLimit):
		status, message = http.StatusServiceUnavailable, "Upstream request attempt limit reached"
	case errors.Is(err, errAntigravityAdmissionChanged):
		status, message = http.StatusServiceUnavailable, "Account eligibility changed during the request"
	}
	if googleProtocol {
		_ = s.writeGoogleError(c, status, message)
	} else {
		_ = s.writeClaudeError(c, status, "upstream_error", message)
	}
	return err
}

func (b *antigravityAttemptBudget) stop(err error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.terminal == nil {
		b.terminal = err
	}
	return b.terminal
}

// Admission constrains starting a new attempt. Do not attach this deadline to
// the established SSE response: the caller still owns cancellation and drain.
func (b *antigravityAttemptBudget) admit(ctx context.Context, c *gin.Context, capacity, consume bool, wait time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.terminal != nil {
		return b.terminal
	}
	limit := antigravityRequestAttempts
	if capacity {
		limit = antigravityCapacityAttempts
	}
	switch {
	case ctx.Err() != nil:
		b.terminal = ctx.Err()
	case b.client.Err() != nil:
		b.terminal = b.client.Err()
	case b.attempts > 0 && c != nil && (IsResponseCommitted(c) || (c.Writer != nil && c.Writer.Written())):
		b.terminal = errAntigravityAlreadyCommitted
	case b.attempts >= limit:
		b.terminal = errAntigravityAttemptLimit
	case !time.Now().Add(wait).Before(b.deadline):
		b.terminal = context.DeadlineExceeded
	case consume:
		b.attempts++
	}
	return b.terminal
}

func (b *antigravityAttemptBudget) wait(ctx context.Context, c *gin.Context, delay time.Duration, capacity bool) error {
	if err := b.admit(ctx, c, capacity, false, delay); err != nil {
		return err
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return b.stop(ctx.Err())
	case <-b.client.Done():
		return b.stop(b.client.Err())
	case <-timer.C:
		return nil
	}
}

// Only affirmative evidence of a pre-send failure permits transport retries.
// Some HTTPUpstream implementations do not emit trace events, so absence of a
// write callback by itself cannot establish that a generation was never sent.
func antigravityBeforeSendFailure(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) {
		return op.Op == "dial"
	}
	var dns *net.DNSError
	return errors.As(err, &dns)
}

func (b *antigravityAttemptBudget) send(p antigravityRetryLoopParams, req *http.Request, capacity bool) (*http.Response, error) {
	closeUnsent := func() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
	}
	b.mu.Lock()
	retry := b.attempts > 0
	b.mu.Unlock()
	if retry {
		if err := b.admit(req.Context(), p.c, capacity, false, 0); err != nil {
			closeUnsent()
			return nil, err
		}
		if err := recheckAntigravityAttempt(req.Context(), p); err != nil {
			closeUnsent()
			return nil, b.stop(err)
		}
	}
	if err := b.admit(req.Context(), p.c, capacity, true, 0); err != nil {
		closeUnsent()
		return nil, err
	}
	var written atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteHeaders:         func() { written.Store(true) },
		WroteRequest:         func(httptrace.WroteRequestInfo) { written.Store(true) },
		GotFirstResponseByte: func() { written.Store(true) },
	}
	ctx := httptrace.WithClientTrace(WithHTTPUpstreamRedirectsDisabled(req.Context()), trace)
	attempt := b.nextDispatch(p, capacity)
	resp, err := p.httpUpstream.Do(req.WithContext(ctx), p.proxyURL, p.account.ID, p.account.Concurrency)
	attempt.record(b.client, p, resp, err, written.Load())
	if err == nil && resp != nil {
		return resp, nil
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if ctx.Err() != nil {
		return nil, b.stop(ctx.Err())
	}
	if b.client.Err() != nil {
		return nil, b.stop(b.client.Err())
	}
	if resp == nil && !written.Load() && antigravityBeforeSendFailure(err) {
		return nil, err
	}
	return nil, b.stop(errAntigravityOutcomeUnknown)
}

// A wait can outlive an administrator's disable, group removal or rotation.
// Compare against the request that is about to be sent, never mutate the
// selected account or silently substitute fresh credentials in an old body.
func recheckAntigravityAttempt(ctx context.Context, p antigravityRetryLoopParams) error {
	guard, ok := p.accountRepo.(AntigravityManagerEligibilityRepository)
	if !ok || p.account == nil || p.account.Platform != PlatformAntigravity || p.account.Type != AccountTypeOAuth {
		return nil
	}
	managed, allowed, err := guard.CheckAntigravityManagerEligibility(ctx, p.account.ID)
	if err != nil || !allowed {
		return errAntigravityAdmissionChanged
	}
	if !managed && !antigravityProtectionActive(p.account) {
		return nil
	}
	selected, err := captureAntigravityManagerRoutingSnapshot(p.account)
	if err != nil {
		return errAntigravityAdmissionChanged
	}
	current, err := p.accountRepo.GetByID(ctx, p.account.ID)
	if err != nil || current == nil || !current.IsSchedulable() || !selected.matches(current) {
		return errAntigravityAdmissionChanged
	}
	if managed && (p.accessToken == "" || current.GetCredential("access_token") != p.accessToken) {
		return errAntigravityAdmissionChanged
	}
	model := gjson.GetBytes(p.body, "model").String()
	if model == "" || EvaluateAntigravityResolvedQuotaProtection(current, model, time.Now()).Blocked {
		return errAntigravityAdmissionChanged
	}
	return nil
}
