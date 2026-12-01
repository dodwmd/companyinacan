package outhook

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/server/audit"
	"github.com/dodwmd/companyinacan/core/server/events"
	"github.com/dodwmd/companyinacan/core/server/store"
	"github.com/dodwmd/companyinacan/core/server/webhook"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type got struct {
	header http.Header
	body   []byte
}

// receiver is a fake outside endpoint on the loopback interface.
type receiver struct {
	srv *httptest.Server

	mu     sync.Mutex
	status int
	got    []got
	// hold, when set, keeps every request waiting until it is closed; entered gets each one.
	hold    chan struct{}
	entered chan string
}

func newReceiver(t *testing.T) *receiver {
	rc := &receiver{status: http.StatusOK, entered: make(chan string, 100)}
	rc.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rc.mu.Lock()
		rc.got = append(rc.got, got{r.Header.Clone(), b})
		status, hold := rc.status, rc.hold
		rc.mu.Unlock()
		if hold != nil {
			rc.entered <- r.URL.Path
			<-hold
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(rc.srv.Close)
	return rc
}

func (rc *receiver) requests() []got {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]got(nil), rc.got...)
}

func (rc *receiver) set(status int) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.status = status
}

// client connects every host name to the fake receiver, so no test resolves or reaches anything.
func (rc *receiver) client() *http.Client {
	addr := rc.srv.Listener.Addr().String()
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // a fake receiver in a test
	}}
}

type fixture struct {
	t     *testing.T
	db    *store.DB
	audit *audit.Log
	bus   *events.Bus
	svc   *Service
	rc    *receiver
	clock *clock
	key   string
}

var owner = Actor{Name: "root", Recent: true}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db, err := store.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	db.Now = c.Now
	f := &fixture{t: t, db: db, audit: audit.New(db), rc: newReceiver(t), clock: c, key: filepath.Join(t.TempDir(), "webhook-seal.key")}
	f.bus = events.NewBus(db)
	f.restart()
	return f
}

// restart builds the service again over the same database and key file.
func (f *fixture) restart() {
	f.svc = New(f.db, f.audit, Options{KeyFile: f.key, Client: f.rc.client(), Now: f.clock.Now, Log: slog.New(slog.DiscardHandler)})
	f.bus.External = f.svc.Targets
	f.bus.SubscribeAll(f.svc.HandleEvent)
}

func (f *fixture) create(name string, types ...string) (store.OutboundWebhook, string) {
	f.t.Helper()
	if len(types) == 0 {
		types = []string{"lead.created.v1"}
	}
	w, secret, err := f.svc.Create(context.Background(), owner, name, "https://hooks.example.com/"+name+"?token=urltoken", types)
	if err != nil {
		f.t.Fatal(err)
	}
	return w, secret
}

func (f *fixture) publish() {
	f.t.Helper()
	if _, err := f.bus.Publish(context.Background(), "forms", "lead.created.v1",
		json.RawMessage(`{"lead_id":"ld_0123456789abcdef01234567","form_id":"contact","email":"ann@example.com"}`)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) hook(id string) store.OutboundWebhook {
	f.t.Helper()
	w, err := f.db.OutboundWebhook(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return w
}

func (f *fixture) deliveries(status string) int {
	f.t.Helper()
	var n int
	if err := f.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM deliveries WHERE module_id LIKE 'webhook:%' AND status=?`, status).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *fixture) auditText() string {
	f.t.Helper()
	recs, err := f.audit.Query(context.Background(), audit.Filter{})
	if err != nil {
		f.t.Fatal(err)
	}
	b, _ := json.Marshal(recs)
	return string(b)
}

func TestSignedDeliveryWithAllowedFieldsOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	w, secret := f.create("crm")
	if !strings.HasPrefix(secret, "whsec_") || len(secret) < 40 {
		t.Fatalf("secret %q", secret)
	}
	if s := f.hook(w.ID).SecretSealed; strings.Contains(s, secret) || !strings.HasPrefix(s, "v1.") {
		t.Fatalf("stored %q", s)
	}
	if st, err := os.Stat(f.key); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", st, err)
	}
	f.publish()
	f.svc.RunOnce(ctx)
	reqs := f.rc.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	r := reqs[0]
	if err := webhook.Verify(secret, r.header, r.body, f.clock.Now(), webhook.DefaultReplayWindow); err != nil {
		t.Error(err)
	}
	if r.header.Get(webhook.HeaderEventType) != "lead.created.v1" || r.header.Get(webhook.HeaderEventID) == "" || strings.Contains(string(r.body), "ann@") {
		t.Errorf("%v %s", r.header, r.body)
	}
	if f.deliveries("delivered") != 1 || f.hook(w.ID).LastSuccess.IsZero() {
		t.Error("not recorded as delivered")
	}
	log := f.auditText()
	if !strings.Contains(log, "webhook.create") || !strings.Contains(log, "hooks.example.com") || strings.Contains(log, "urltoken") || strings.Contains(log, secret) {
		t.Errorf("audit: %s", log)
	}
	// The delivery log holds neither the address nor a token in it.
	ds, err := f.db.ListDeliveries(ctx, 10)
	if err != nil || len(ds) != 1 || ds[0].URL != "can-hook:"+w.ID {
		t.Errorf("%v %v", ds, err)
	}

	// Another publisher of the same type is not sent outside.
	if _, err := f.bus.Publish(ctx, "wiki", "lead.created.v1", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	// Nor is an approval fan-out restricted to one module.
	if _, err := f.bus.PublishTo(ctx, "forms", "lead.created.v1", json.RawMessage(`{}`), "crm"); err != nil {
		t.Fatal(err)
	}
	if n := f.deliveries("pending"); n != 0 {
		t.Errorf("%d queued", n)
	}
}

func TestChangesNeedARecentSignInAndValidValues(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	w, _ := f.create("one")
	old := Actor{Name: "root"}
	_, _, cerr := f.svc.Create(ctx, old, "x", "https://example.com", []string{"lead.created.v1"})
	_, rerr := f.svc.Rotate(ctx, old, w.ID)
	for i, err := range []error{cerr, rerr, f.svc.SetEnabled(ctx, old, w.ID, false), f.svc.Delete(ctx, old, w.ID)} {
		if !errors.Is(err, ErrStepUp) {
			t.Errorf("change %d: %v", i, err)
		}
	}
	for _, c := range []struct {
		name, url string
		types     []string
		want      error
	}{
		{"", "https://example.com", []string{"lead.created.v1"}, ErrName},
		{"a\nb", "https://example.com", []string{"lead.created.v1"}, ErrName},
		{"x", "http://example.com", []string{"lead.created.v1"}, ErrURL},
		{"x", "https://example.com", nil, ErrEvents},
		{"x", "https://example.com", []string{"lead.created.v1", "person.created.v1"}, ErrEvents},
	} {
		if _, _, err := f.svc.Create(ctx, owner, c.name, c.url, c.types); !errors.Is(err, c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	for i := 1; i < MaxSubscriptions; i++ {
		f.create("n" + string(rune('a'+i)))
	}
	if _, _, err := f.svc.Create(ctx, owner, "x", "https://example.com", []string{"lead.created.v1"}); !errors.Is(err, ErrTooMany) {
		t.Errorf("limit: %v", err)
	}
	for _, err := range []error{f.svc.SetEnabled(ctx, owner, "wh_missing", true), f.svc.Delete(ctx, owner, "wh_missing")} {
		if !errors.Is(err, store.ErrNotFound) {
			t.Error(err)
		}
	}
}

func TestRotateDeleteAndRetention(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	w, first := f.create("one")
	second, err := f.svc.Rotate(ctx, owner, w.ID)
	if err != nil || second == first {
		t.Fatal(second, err)
	}
	f.publish()
	f.svc.RunOnce(ctx)
	r := f.rc.requests()[0]
	if webhook.Verify(second, r.header, r.body, f.clock.Now(), time.Minute) != nil || webhook.Verify(first, r.header, r.body, f.clock.Now(), time.Minute) == nil {
		t.Error("not signed with the new secret alone")
	}
	if n, err := f.db.PruneOutboundDeliveries(ctx, f.clock.Now().Add(-Retention)); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	f.clock.add(Retention + time.Hour)
	if n, err := f.db.PruneOutboundDeliveries(ctx, f.clock.Now().Add(-Retention)); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	f.publish()
	if err := f.svc.Delete(ctx, owner, w.ID); err != nil {
		t.Fatal(err)
	}
	if f.deliveries("pending") != 0 {
		t.Error("deliveries of a deleted webhook remain")
	}
}

func TestRepeatedFailureSwitchesOff(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	w, _ := f.create("one")
	f.rc.set(http.StatusFound)
	f.publish()
	f.publish()
	f.publish()
	f.svc.RunOnce(ctx)
	// After a failure the whole subscription waits, not only the delivery that failed.
	f.svc.RunOnce(ctx)
	if n := len(f.rc.requests()); n != 1 {
		t.Fatalf("%d requests straight after a failure", n)
	}
	started := f.clock.Now()
	for i := 1; i < 40 && f.hook(w.ID).State == store.WebhookEnabled; i++ {
		f.clock.add(webhook.DefaultBackoff(f.hook(w.ID).Failures))
		f.publish()
		f.svc.RunOnce(ctx)
	}
	h := f.hook(w.ID)
	if h.State != store.WebhookDisabled || h.DisabledReason != store.ReasonFailures || h.Failures != DisableAfter || len(f.rc.requests()) != DisableAfter {
		t.Fatalf("%+v after %d requests", h, len(f.rc.requests()))
	}
	if lasted := f.clock.Now().Sub(started); lasted < 5*time.Hour {
		t.Errorf("switched off after only %s", lasted)
	}
	if h.LastError != "the receiver answered HTTP 302" {
		t.Errorf("last error %q", h.LastError)
	}
	if f.deliveries("pending") != 0 || f.deliveries("dead") == 0 {
		t.Error("what waited was not given up")
	}
	if !strings.Contains(f.auditText(), "webhook.auto_disable") {
		t.Error("not audited")
	}
	before := f.deliveries("dead")
	f.publish()
	if f.deliveries("pending") != 0 || f.deliveries("dead") != before {
		t.Error("a switched-off webhook was given another delivery")
	}
	// Switched on again it starts with a clean count.
	f.rc.set(http.StatusNoContent)
	if err := f.svc.SetEnabled(ctx, owner, w.ID, true); err != nil {
		t.Fatal(err)
	}
	f.publish()
	f.svc.RunOnce(ctx)
	if h := f.hook(w.ID); h.State != store.WebhookEnabled || h.Failures != 0 || h.LastError != "" || f.deliveries("delivered") != 1 {
		t.Errorf("%+v", h)
	}
}

func TestSecretSurvivesARestartAndIsLostWithItsKey(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	w, secret := f.create("one")
	f.restart()
	f.publish()
	f.svc.RunOnce(ctx)
	r := f.rc.requests()
	if len(r) != 1 || webhook.Verify(secret, r[0].header, r[0].body, f.clock.Now(), time.Minute) != nil {
		t.Fatal("the secret did not survive a restart")
	}
	// A database restored without its key file sends nothing.
	if err := os.Remove(f.key); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.publish()
	f.svc.RunOnce(ctx)
	if h := f.hook(w.ID); len(f.rc.requests()) != 1 || h.State != store.WebhookDisabled || h.DisabledReason != store.ReasonSecret {
		t.Fatalf("%+v", h)
	}
	if err := os.WriteFile(f.key, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.restart()
	if _, err := f.svc.Rotate(ctx, owner, w.ID); err == nil {
		t.Error("a damaged key file was used or replaced")
	}
}

func TestQueueIsBounded(t *testing.T) {
	f := newFixture(t)
	w, _ := f.create("one")
	for range MaxPending + 3 {
		f.publish()
	}
	if n, h := f.deliveries("pending"), f.hook(w.ID); n != MaxPending || h.Dropped != 3 {
		t.Fatalf("%d queued, %d dropped", n, h.Dropped)
	}
	// A publisher repeating an event drops it once.
	for range 3 {
		if _, _, err := f.bus.PublishOnce(context.Background(), "forms", "lead.created.v1", json.RawMessage(`{}`), "evt_form_1"); err != nil {
			t.Fatal(err)
		}
	}
	if h := f.hook(w.ID); h.Dropped != 4 {
		t.Errorf("%d dropped after a repeated publish", h.Dropped)
	}
}

// Switching off while a request is in flight leaves nothing waiting; a request that still arrives
// is recorded as delivered.
func TestSwitchOffDuringARequest(t *testing.T) {
	for status, want := range map[int]string{http.StatusInternalServerError: store.StatusDead, http.StatusOK: store.StatusDelivered} {
		f := newFixture(t)
		ctx := context.Background()
		w, _ := f.create("one")
		hold := make(chan struct{})
		f.rc.hold, f.rc.status = hold, status
		f.publish()
		done := make(chan struct{})
		go func() { f.svc.RunOnce(ctx); close(done) }()
		<-f.rc.entered
		if err := f.svc.SetEnabled(ctx, owner, w.ID, false); err != nil {
			t.Fatal(err)
		}
		close(hold)
		<-done
		if f.deliveries(want) != 1 || f.deliveries(store.StatusPending) != 0 {
			t.Errorf("HTTP %d: not recorded as %s", status, want)
		}
	}
}

// A receiver that never answers holds at most `concurrency` requests, one per subscription, and
// no delivery to a module waits for it.
func TestSlowReceiverDoesNotDelayModules(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	for i := range concurrency + 2 {
		f.create("slow" + string(rune('a'+i)))
	}
	m := store.Module{ID: "crm", Version: "1", Namespace: "mod-crm", ServiceAccount: "crm", State: store.StateEnabled, HMACSecret: "s",
		Manifest: config.Module{ID: "crm"}}
	if err := f.db.UpsertModule(ctx, m, nil, []store.Subscription{{ModuleID: "crm", Event: "lead.created.v1", Service: "crm", Port: 80, Webhook: "/hook"}}); err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	f.rc.hold = hold
	f.publish()
	f.publish()
	done := make(chan struct{})
	go func() { f.svc.Run(ctx, time.Hour); close(done) }()
	seen := map[string]bool{}
	for range concurrency {
		select {
		case p := <-f.rc.entered:
			if seen[p] {
				t.Errorf("two requests at once to %s", p)
			}
			seen[p] = true
		case <-time.After(5 * time.Second):
			t.Fatal("the receiver was not called")
		}
	}
	select {
	case p := <-f.rc.entered:
		t.Errorf("more than %d requests in flight: %s", concurrency, p)
	case <-time.After(100 * time.Millisecond):
	}

	module := &fakeDoer{}
	internal := webhook.NewDispatcher(f.db, module)
	internal.Now = f.clock.Now
	if n, err := internal.RunOnce(ctx); err != nil || n != 2 || module.n != 2 {
		t.Errorf("module deliveries: %d %d %v", n, module.n, err)
	}
	for _, r := range f.rc.requests() {
		if len(r.header.Get(webhook.HeaderSignature)) == 0 {
			t.Error("unsigned request")
		}
	}
	cancel()
	close(hold)
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not end")
	}
}

type fakeDoer struct{ n int }

func (d *fakeDoer) Do(*http.Request) (*http.Response, error) {
	d.n++
	return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
}
