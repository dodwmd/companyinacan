// Package outhook is can-core's outbound webhooks (specs/081-outbound-webhooks): the owner
// subscribes an outside https address to events of the bus, and can-core sends it a signed copy of
// each with only the allow-listed fields (payload.go).
//
// The queue is the event outbox: one `deliveries` row per event and subscription, retried and
// dead-lettered by package webhook. The rows are taken by this package's own workers, never by
// the dispatcher that delivers to modules, so a slow receiver cannot delay a module.
//
// Wire format: that of package webhook (headers, signature over "<timestamp>." + body, verified
// with webhook.Verify). The key is the subscription's secret as shown, "whsec_" included.
package outhook

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dodwmd/companyinacan/core/server/audit"
	"github.com/dodwmd/companyinacan/core/server/events"
	"github.com/dodwmd/companyinacan/core/server/store"
	"github.com/dodwmd/companyinacan/core/server/webhook"
)

// Limits.
const (
	MaxSubscriptions = 10
	// MaxPending is the queue of one subscription; further events are counted and not queued.
	MaxPending = 200
	// DisableAfter consecutive failed attempts switch a subscription off. With the waits between
	// them (webhook.DefaultBackoff) that is more than five hours of nothing but failures.
	DisableAfter = 15
	// Retention is how long the delivery log of a webhook is kept.
	Retention = 7 * 24 * time.Hour

	concurrency = 4 // requests in flight, over all subscriptions
	batch       = 5 // deliveries one subscription makes before giving up its turn
	maxName     = 60
	urlPrefix   = "can-hook:" // what the delivery log holds instead of the address
)

// Errors of the changes.
var (
	ErrStepUp  = errors.New("recent authentication required")
	ErrName    = errors.New("the name must be 1 to 60 characters")
	ErrURL     = errors.New("the address must be https on port 443 with a public host name and no user name or password")
	ErrEvents  = errors.New("choose at least one of the event types that can be sent")
	ErrTooMany = errors.New("there are already as many webhooks as are allowed")
)

// Actor is who makes a change; Recent says they proved who they are lately.
type Actor struct {
	Name   string
	Recent bool
}

// Options configure a Service.
type Options struct {
	// KeyFile holds the key the signing secrets are sealed with; "" keeps one in memory.
	KeyFile string
	// OwnAddresses are this server's public addresses, which are never connected to.
	OwnAddresses []string
	Log          *slog.Logger
	// Client replaces the guarded HTTP client. Tests only.
	Client webhook.Doer
	Now    func() time.Time
}

// Service manages subscriptions and delivers to them.
type Service struct {
	db     *store.DB
	audit  *audit.Log
	log    *slog.Logger
	now    func() time.Time
	client webhook.Doer
	keys   *sealer
	disp   *webhook.Dispatcher

	// sealing is held from sealing a secret until it is stored, and while the key is replaced, so
	// that no new secret is stored under a key being replaced.
	sealing sync.Mutex

	wake  chan struct{}
	slots chan struct{}
	mu    sync.Mutex
	busy  map[string]bool
	// missed: something was due that could not be started; the next worker to finish looks again.
	missed bool
}

// New returns a Service.
func New(db *store.DB, al *audit.Log, o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Client == nil {
		o.Client = newGuard(o.OwnAddresses).client()
	}
	s := &Service{db: db, audit: al, log: o.Log, now: o.Now, client: o.Client, keys: &sealer{path: o.KeyFile},
		wake: make(chan struct{}, 1), slots: make(chan struct{}, concurrency), busy: map[string]bool{}}
	s.disp = webhook.NewDispatcher(db, nil)
	s.disp.Log, s.disp.Send, s.disp.Now = o.Log, s.send, o.Now
	return s
}

// List returns the subscriptions.
func (s *Service) List(ctx context.Context) ([]store.OutboundWebhook, error) {
	return s.db.OutboundWebhooks(ctx)
}

func random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	return b
}

func newSecret() string { return "whsec_" + base64.RawURLEncoding.EncodeToString(random(32)) }

// change runs f and its audit entry in one transaction.
func (s *Service) change(ctx context.Context, actor, action, id string, detail map[string]any, f func(*sql.Tx) error) error {
	return s.db.InTx(ctx, func(tx *sql.Tx) error {
		if err := f(tx); err != nil {
			return err
		}
		_, err := s.audit.AppendTx(ctx, tx, audit.Entry{Actor: actor, Action: action, Target: id, Detail: detail})
		return err
	})
}

// Create subscribes an address to event types and returns the signing secret, which is shown once.
func (s *Service) Create(ctx context.Context, a Actor, name, address string, types []string) (store.OutboundWebhook, string, error) {
	var none store.OutboundWebhook
	if !a.Recent {
		return none, "", ErrStepUp
	}
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxName || strings.ContainsFunc(name, unicode.IsControl) {
		return none, "", ErrName
	}
	address = strings.TrimSpace(address)
	u, ok := parseURL(address)
	if !ok {
		return none, "", ErrURL
	}
	types = slices.Clone(types)
	slices.Sort(types)
	types = slices.Compact(types)
	if len(types) == 0 || slices.ContainsFunc(types, func(t string) bool { _, ok := allowed[t]; return !ok }) {
		return none, "", ErrEvents
	}
	w := store.OutboundWebhook{ID: "wh_" + hex.EncodeToString(random(8)), Name: name, URL: address, Events: types,
		State: store.WebhookEnabled, CreatedBy: a.Name, CreatedAt: s.now()}
	secret := newSecret()
	s.sealing.Lock()
	defer s.sealing.Unlock()
	var err error
	if w.SecretSealed, err = s.keys.seal(secret, w.ID); err != nil {
		return none, "", err
	}
	// The audit log is permanent and exported: it names the host, not the path, which may be a token.
	err = s.change(ctx, a.Name, "webhook.create", w.ID, map[string]any{"name": name, "host": u.Hostname(), "events": types}, func(tx *sql.Tx) error {
		ok, err := store.InsertOutboundWebhookTx(ctx, tx, w, MaxSubscriptions)
		if err == nil && !ok {
			err = ErrTooMany
		}
		return err
	})
	if err != nil {
		return none, "", err
	}
	return w, secret, nil
}

// Rotate replaces the signing secret and returns the new one; the old one stops at once.
func (s *Service) Rotate(ctx context.Context, a Actor, id string) (string, error) {
	if !a.Recent {
		return "", ErrStepUp
	}
	if _, err := s.db.OutboundWebhook(ctx, id); err != nil {
		return "", err
	}
	secret := newSecret()
	s.sealing.Lock()
	defer s.sealing.Unlock()
	sealed, err := s.keys.seal(secret, id)
	if err != nil {
		return "", err
	}
	if err := s.change(ctx, a.Name, "webhook.rotate_secret", id, nil, func(tx *sql.Tx) error { return store.SetOutboundSecretTx(ctx, tx, id, sealed) }); err != nil {
		return "", err
	}
	return secret, nil
}

// ReplaceKey replaces the key the signing secrets are sealed with, for when a copy of it may exist
// elsewhere (in a backup, say). The secrets sealed with the old one are given up: every webhook
// that was on is switched off, and each needs a new secret before it can send again.
func (s *Service) ReplaceKey(ctx context.Context, a Actor) error {
	if !a.Recent {
		return ErrStepUp
	}
	s.sealing.Lock()
	defer s.sealing.Unlock()
	hooks, err := s.db.OutboundWebhooks(ctx)
	if err != nil {
		return err
	}
	// The key is written last inside the transaction: if it cannot be, nothing is switched off.
	return s.change(ctx, a.Name, "webhook.replace_key", "webhooks", nil, func(tx *sql.Tx) error {
		for _, w := range hooks {
			if w.State != store.WebhookEnabled {
				continue
			}
			// deleted since it was listed: nothing to switch off
			if err := store.DisableOutboundTx(ctx, tx, w.ID, store.ReasonSecret); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		return s.keys.replace()
	})
}

// SetEnabled switches a subscription on or off.
func (s *Service) SetEnabled(ctx context.Context, a Actor, id string, on bool) error {
	if !a.Recent {
		return ErrStepUp
	}
	action, f := "webhook.disable", func(tx *sql.Tx) error { return store.DisableOutboundTx(ctx, tx, id, store.ReasonOperator) }
	if on {
		action, f = "webhook.enable", func(tx *sql.Tx) error { return store.EnableOutboundTx(ctx, tx, id) }
	}
	err := s.change(ctx, a.Name, action, id, nil, f)
	if err == nil {
		s.kick()
	}
	return err
}

// Delete removes a subscription and its delivery log.
func (s *Service) Delete(ctx context.Context, a Actor, id string) error {
	if !a.Recent {
		return ErrStepUp
	}
	return s.change(ctx, a.Name, "webhook.delete", id, nil, func(tx *sql.Tx) error { return store.DeleteOutboundTx(ctx, tx, id) })
}

// Targets is events.Bus.External: one delivery per enabled subscription to the type, only when the
// event comes from the publisher the allow-list names. The function returned counts, once the
// event is stored, the subscriptions it was not queued for because their queue is full.
func (s *Service) Targets(ctx context.Context, source, eventType string) ([]store.DeliveryTarget, func(context.Context)) {
	if r, ok := allowed[eventType]; !ok || r.source != source {
		return nil, nil
	}
	hooks, err := s.db.OutboundWebhooks(ctx)
	if err != nil {
		s.log.Error("outbound webhooks: cannot list the subscriptions; the event is not sent outside", "type", eventType, "error", err)
		return nil, nil
	}
	var out []store.DeliveryTarget
	var full []string
	for _, w := range hooks {
		if w.State != store.WebhookEnabled || !slices.Contains(w.Events, eventType) {
			continue
		}
		n, err := s.db.OutboundPending(ctx, w.ID)
		if err == nil && n >= MaxPending {
			full = append(full, w.ID)
			continue
		}
		if err != nil {
			s.log.Error("outbound webhooks: cannot queue", "webhook", w.ID, "error", err)
			continue
		}
		out = append(out, store.DeliveryTarget{ModuleID: store.OutboundPrefix + w.ID, URL: urlPrefix + w.ID})
	}
	return out, func(ctx context.Context) {
		for _, id := range full {
			s.log.Warn("outbound webhooks: queue full; the event is not sent", "webhook", id, "type", eventType)
			if err := s.db.OutboundDropped(ctx, id); err != nil {
				s.log.Error("outbound webhooks: cannot count a dropped event", "webhook", id, "error", err)
			}
		}
	}
}

// HandleEvent wakes the workers once an event has been stored (events.Bus.SubscribeAll).
func (s *Service) HandleEvent(_ context.Context, e events.Envelope) {
	if _, ok := allowed[e.Type]; ok {
		s.kick()
	}
}

func (s *Service) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// send is webhook.Dispatcher.Send: one signed POST. What it returns is stored and shown, so it
// never holds the address or anything the receiver answered.
func (s *Service) send(ctx context.Context, del store.Delivery, attempt int, at time.Time) (int, string) {
	w, err := s.db.OutboundWebhook(ctx, strings.TrimPrefix(del.ModuleID, store.OutboundPrefix))
	if err != nil || w.State != store.WebhookEnabled {
		return 0, "the webhook is switched off or gone"
	}
	secret, err := s.keys.open(w.SecretSealed, w.ID)
	if errors.Is(err, errSealed) {
		return 0, errSealed.Error()
	}
	if err != nil {
		s.log.Error("outbound webhooks: no sealing key", "error", err)
		return 0, "can-core cannot read its sealing key"
	}
	if _, ok := parseURL(w.URL); !ok {
		return 0, ErrURL.Error()
	}
	body, err := Payload(del.Event)
	if err != nil {
		return 0, err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return 0, "the request could not be built"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "can-core")
	req.Header.Set(webhook.HeaderEventID, del.Event.ID)
	req.Header.Set(webhook.HeaderEventType, del.Event.Type)
	req.Header.Set(webhook.HeaderAttempt, strconv.Itoa(attempt))
	req.Header.Set(webhook.HeaderTimestamp, strconv.FormatInt(at.Unix(), 10))
	req.Header.Set(webhook.HeaderSignature, webhook.Sign(secret, at, body))
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, describe(err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Sprintf("the receiver answered HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, ""
}

// describe names a transport failure without repeating the error, which holds the address.
func describe(err error) string {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var ne net.Error
	switch {
	case errors.Is(err, errAddress):
		return errAddress.Error()
	case errors.As(err, &dns):
		return "the host name could not be resolved"
	case errors.As(err, &cert):
		return "the receiver's certificate is not valid"
	case errors.As(err, &ne) && ne.Timeout():
		return "the receiver did not answer in time"
	}
	return "the connection failed"
}

// deliver makes a subscription's due deliveries until one fails, at most batch of them. It reports
// whether more may be waiting.
func (s *Service) deliver(ctx context.Context, id string) bool {
	due, err := s.db.DueOutboundDeliveries(ctx, id, s.now(), batch)
	if err != nil {
		s.log.Error("outbound webhooks: cannot read the queue", "webhook", id, "error", err)
		return false
	}
	for _, del := range due {
		// Switched off or deleted since the batch was read: nothing more is attempted.
		if w, err := s.db.OutboundWebhook(ctx, id); err != nil || w.State != store.WebhookEnabled {
			return false
		}
		problem, err := s.disp.Attempt(ctx, del)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			s.log.Error("outbound webhooks: cannot record an attempt", "webhook", id, "error", err)
			return false
		}
		if problem != "" {
			s.failed(ctx, id, problem)
			return false
		}
		if err := s.db.OutboundSucceeded(ctx, id, s.now()); err != nil {
			s.log.Error("outbound webhooks: cannot record a delivery", "webhook", id, "error", err)
			return false
		}
	}
	return len(due) == batch
}

// failed counts a failure, holds the subscription back and switches it off when it keeps failing.
func (s *Service) failed(ctx context.Context, id, problem string) {
	w, err := s.db.OutboundWebhook(ctx, id)
	if err != nil || w.State != store.WebhookEnabled {
		return // switched off or deleted meanwhile
	}
	n, err := s.db.OutboundFailed(ctx, id, s.now(), problem, webhook.DefaultBackoff)
	if err != nil {
		s.log.Error("outbound webhooks: cannot record a failure", "webhook", id, "error", err)
		return
	}
	reason := ""
	switch {
	case problem == errSealed.Error():
		reason = store.ReasonSecret
	case n >= DisableAfter:
		reason = store.ReasonFailures
	default:
		return
	}
	err = s.change(ctx, "can-core", "webhook.auto_disable", id, map[string]any{"reason": reason, "failures": n},
		func(tx *sql.Tx) error { return store.DisableOutboundTx(ctx, tx, id, reason) })
	if err != nil {
		s.log.Error("outbound webhooks: cannot switch off", "webhook", id, "error", err)
		return
	}
	s.log.Warn("outbound webhooks: switched off", "webhook", id, "reason", reason)
}

// dispatch starts a worker for every subscription with something due, as far as slots allow. At
// most one request per subscription is in flight.
func (s *Service) dispatch(ctx context.Context, wg *sync.WaitGroup) {
	ids, err := s.db.DueOutbound(ctx, s.now())
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("outbound webhooks: cannot read the queue", "error", err)
		}
		return
	}
	for _, id := range ids {
		s.mu.Lock()
		if s.busy[id] {
			s.missed = true
			s.mu.Unlock()
			continue
		}
		select {
		case s.slots <- struct{}{}:
		default:
			s.missed = true
			s.mu.Unlock()
			return
		}
		s.busy[id] = true
		s.mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			more := s.deliver(ctx, id)
			<-s.slots
			s.mu.Lock()
			delete(s.busy, id)
			again := more || s.missed
			s.missed = false
			s.mu.Unlock()
			if again {
				s.kick()
			}
		}()
	}
}

// RunOnce makes one round of deliveries and waits for it.
func (s *Service) RunOnce(ctx context.Context) {
	var wg sync.WaitGroup
	s.dispatch(ctx, &wg)
	wg.Wait()
}

// Run delivers until ctx ends.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	var wg sync.WaitGroup
	defer wg.Wait()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s.dispatch(ctx, &wg)
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-t.C:
		}
	}
}
