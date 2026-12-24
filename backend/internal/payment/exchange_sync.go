package payment

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// exchange_sync.go schedules rate checks and joins administrator requests to
// the same in-flight fetch. Only the local publication phase owns a settings slot.

const (
	// Check daily reference rates periodically, not on the checkout path.
	exchangeRateInterval = 6 * time.Hour
)

// ExchangeQuote is a normalized foreign-to-base rate and its provider date.
type ExchangeQuote struct {
	Rate float64 // units of the site base for one foreign unit
	Date string  // provider date, YYYY-MM-DD
}

// ExchangeRateFetcher reads one base's complete reference table.
type ExchangeRateFetcher func(context.Context, string) (map[string]ExchangeQuote, error)

// ExchangeRateResult is the committed administrator view of a refresh.
type ExchangeRateResult struct {
	BaseCurrency               string                        `json:"base_currency"`                 // pricing base used for this round
	ExchangeRates              ExchangeRateSettings          `json:"exchange_rates"`                // full effective rate table
	ExchangeRateAutoCurrencies []string                      `json:"exchange_rate_auto_currencies"` // saved policy
	ExchangeRateSyncState      map[string]ExchangeRateStatus `json:"exchange_rate_sync_state"`      // per-code outcomes
}

// exchangeRound publishes one result to all callers via done.
type exchangeRound struct {
	done   chan struct{}       // closed after the result is final
	result *ExchangeRateResult // immutable after publication
	err    error               // configuration or persistence failure
}

// ExchangeRateSync runs a single cancellable loop for scheduled and manual refreshes.
type ExchangeRateSync struct {
	store   *settings.Store     // shared update coordinator and configuration
	fetch   ExchangeRateFetcher // outbound adapter
	wake    chan struct{}       // coalesced settings changes and refresh requests
	done    chan struct{}       // loop termination
	mu      sync.Mutex          // protects lifecycle and round membership
	cancel  context.CancelFunc  // nil before start
	stopped bool                // permanently closed
	round   *exchangeRound      // queued or running fetch
}

// NewExchangeRateSync binds dependencies without starting network work.
func NewExchangeRateSync(store *settings.Store, fetch ExchangeRateFetcher) *ExchangeRateSync {
	return &ExchangeRateSync{store: store, fetch: fetch, wake: make(chan struct{}, 1), done: make(chan struct{})}
}

// Start checks persisted freshness asynchronously and subscribes to committed settings changes.
func (s *ExchangeRateSync) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil || s.stopped {
		return nil
	}
	ctx, s.cancel = context.WithCancel(ctx)
	unsubscribe := s.store.Subscribe(s.signal)
	go func() {
		defer close(s.done)
		defer unsubscribe()
		s.run(ctx)
	}()
	return nil
}

// Stop permanently closes admission, cancelling and draining any network operation.
func (s *ExchangeRateSync) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.stopped {
		s.stopped = true
		if s.cancel != nil {
			s.cancel()
		} else {
			close(s.done)
		}
	}
	s.mu.Unlock()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// signal never waits on a network request from inside a settings commit callback.
func (s *ExchangeRateSync) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Sync joins the active check. Disconnecting one waiter does not cancel a shared fetch.
func (s *ExchangeRateSync) Sync(ctx context.Context) (*ExchangeRateResult, error) {
	s.mu.Lock()
	if s.cancel == nil || s.stopped {
		s.mu.Unlock()
		return nil, apperror.ServiceUnavailable("PAYMENT_SYNC_STOPPED", "exchange rate synchronization is not running")
	}
	if s.round == nil {
		s.round = &exchangeRound{done: make(chan struct{})}
		s.signal()
	}
	round := s.round
	s.mu.Unlock()
	select {
	case <-round.done:
		return round.result, round.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		return nil, apperror.ServiceUnavailable("PAYMENT_SYNC_STOPPED", "exchange rate synchronization stopped")
	}
}

// run sleeps until the earliest due currency, a settings commit or a manual request.
func (s *ExchangeRateSync) run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-s.wake:
		}
		if ctx.Err() != nil {
			return
		}
		wait := s.check(ctx)
		if wait > 0 {
			timer.Reset(wait)
		} else {
			timer.Stop()
		}
	}
}

// check reads the effective policy before deciding whether to open a round.
func (s *ExchangeRateSync) check(ctx context.Context) time.Duration {
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	values, err := s.store.GetMultiple(readCtx, exchangeRateKeys)
	cancel()
	cfg := readExchangeRates(values)
	enabled := cfg.Enabled && len(cfg.ExchangeRateAutoCurrencies) > 0
	wait := exchangeRateInterval
	for _, status := range cfg.ExchangeRateSyncState {
		wait = min(wait, time.Until(status.LastAttemptAt.Add(exchangeRateInterval)))
	}
	s.mu.Lock()
	if s.round == nil && err == nil {
		if !enabled {
			s.mu.Unlock()
			return 0
		}
		if wait > 0 {
			s.mu.Unlock()
			return wait
		}
	}
	if s.round == nil {
		s.round = &exchangeRound{done: make(chan struct{})}
	}
	round := s.round
	s.mu.Unlock()
	// Read/write failures have no persisted attempt timestamp; retry locally.
	wait = time.Minute
	switch {
	case err != nil:
		round.err = err
	case !enabled:
		round.err = apperror.BadRequest("PAYMENT_SYNC_DISABLED", "enable payments and at least one automatic currency first")
		wait = 0
	default:
		round.result, round.err = s.refresh(ctx, cfg)
		if round.err == nil {
			wait = exchangeRateInterval
		}
	}
	if round.err != nil && ctx.Err() == nil && wait > 0 {
		slog.Warn("payment exchange rate check failed", "error", round.err)
	}
	s.mu.Lock()
	s.round = nil
	close(round.done)
	s.mu.Unlock()
	return wait
}

// refresh performs I/O outside update admission, then reconciles with the latest
// manual edits. A policy change discards the response rather than resurrecting rows.
func (s *ExchangeRateSync) refresh(ctx context.Context, before *PaymentConfig) (*ExchangeRateResult, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	quotes, fetchErr := s.fetch(fetchCtx, before.BaseCurrency)
	cancel()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	commitCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	session, err := s.store.Updates().Begin(commitCtx)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	values, err := s.store.GetMultiple(session.Context(), exchangeRateKeys)
	if err != nil {
		return nil, err
	}
	cfg := readExchangeRates(values)
	if !cfg.Enabled || cfg.BaseCurrency != before.BaseCurrency || !slices.Equal(cfg.ExchangeRateAutoCurrencies, before.ExchangeRateAutoCurrencies) {
		s.signal()
		return nil, apperror.Conflict("PAYMENT_SYNC_CONFIG_CHANGED", "exchange rate settings changed during synchronization")
	}
	now := time.Now().UTC()
	rates := cfg.EffectiveExchangeRates()
	for _, code := range cfg.ExchangeRateAutoCurrencies {
		status := cfg.ExchangeRateSyncState[code]
		quote, found := quotes[code]
		quote.Rate = roundExchangeRate(quote.Rate)
		date, dateErr := time.Parse(time.DateOnly, quote.Date)
		status.LastAttemptAt = now
		switch {
		case fetchErr != nil:
			status.Error = "unavailable"
		case !found:
			status.Error = "missing"
		case dateErr != nil || date.After(now) || quote.Rate == 0:
			status.Error = "invalid"
		case quote.Date < status.QuoteDate:
			status.Error = "older"
		default:
			status = ExchangeRateStatus{Source: "frankfurter", QuoteDate: quote.Date, LastAttemptAt: now, LastSuccessAt: now}
			rates[code] = quote.Rate
		}
		if status.Error != "" || status.QuoteDate != "" && status.QuoteDate < now.AddDate(0, 0, -7).Format(time.DateOnly) {
			slog.Warn("payment exchange rate unavailable or stale", "base", cfg.BaseCurrency, "currency", code, "reason", status.Error, "quote_date", status.QuoteDate, "source", status.Source)
		}
		cfg.ExchangeRateSyncState[code] = status
	}
	state, err := json.Marshal(cfg.ExchangeRateSyncState)
	if err != nil {
		return nil, err
	}
	writes := map[string]string{SettingExchangeRateSyncState: string(state)}
	writeExchangeRates(writes, cfg.BaseCurrency, rates)
	if err := session.Commit(settings.PreparedChange{Module: "payment", Values: writes}); err != nil {
		return nil, err
	}
	return &ExchangeRateResult{BaseCurrency: cfg.BaseCurrency, ExchangeRates: rates, ExchangeRateAutoCurrencies: cfg.ExchangeRateAutoCurrencies, ExchangeRateSyncState: cfg.ExchangeRateSyncState}, nil
}
