package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/store"
)

// expiryCalls records what reached a device on behalf of a job: commands, backups and template steps.
type expiryCalls struct {
	mu    sync.Mutex
	calls []string
}

func (c *expiryCalls) add(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, s)
}

func (c *expiryCalls) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

type expiryRunner struct{ c *expiryCalls }

func (r expiryRunner) Run(_ context.Context, p model.Principal, id model.DeviceID, cmd string) (json.RawMessage, error) {
	r.c.add("command " + p.Subject + " " + strconv.FormatInt(int64(id), 10) + " " + cmd)
	return json.RawMessage(`{"Power":"ON"}`), nil
}

type expiryBackups struct{ c *expiryCalls }

func (b expiryBackups) Backup(_ context.Context, actor string, id model.DeviceID) ([]model.Backup, error) {
	b.c.add("backup " + actor + " " + strconv.FormatInt(int64(id), 10))
	return nil, nil
}

// expiryTemplates refuses every step after recording it: the test only asks whether anything was tried.
type expiryTemplates struct{ c *expiryCalls }

var errTemplateStep = errors.New("template step (test)")

func (f expiryTemplates) Read(context.Context, model.Device) (ota.TemplateReading, error) {
	f.c.add("template read")
	return ota.TemplateReading{}, errTemplateStep
}

func (f expiryTemplates) Baseline(context.Context, model.Device) (string, error) {
	f.c.add("template baseline")
	return "", errTemplateStep
}

func (f expiryTemplates) Send(context.Context, model.Device, string) error {
	f.c.add("template send")
	return errTemplateStep
}

func (f expiryTemplates) Verify(context.Context, model.Device, string, string) (ota.TemplateReading, error) {
	f.c.add("template verify")
	return ota.TemplateReading{}, errTemplateStep
}

// runJobsUntilIdle runs the engine until no job is active (bounded) and stops it.
func runJobsUntilIdle(t *testing.T, e *ota.Engine, st *store.SQLite) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		act, err := st.ActiveJobs(ctx)
		if err == nil && len(act) == 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			if rerr := <-done; rerr != nil {
				t.Errorf("Run: %v", rerr)
			}
			t.Fatalf("jobs did not finish: %+v %v", act, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func jobsOf(t *testing.T, st *store.SQLite, batch model.BatchID) []model.Job {
	t.Helper()
	jobs, err := st.ListJobs(t.Context(), store.JobFilter{BatchID: batch})
	if err != nil || len(jobs) == 0 {
		t.Fatalf("jobs of transaction %d: %v %v", batch, jobs, err)
	}
	return jobs
}

// Why (#1600): a command, template or backup job runs in its creator's name with the role their principal
// record holds. For a single sign-on user that record is confirmed only when they are seen, so an admin who
// was demoted at the IdP and stays away would keep running jobs as admin. Through the real resolver and store:
// once the role was last confirmed more than SESSION_MAX ago, every such job of that creator refuses with
// "sign in again" before anything reaches the device, and the refusal is audited with that reason. A retry by
// a user who was seen recently runs as that user, the stale creator's own retry is refused, and once the
// creator is seen again their jobs run.
func TestJobsOfACreatorWhoseRoleWasConfirmedLongAgoRefuse(t *testing.T) {
	ctx := t.Context()
	st := openBrokerStore(t)
	confirmed := time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)
	now := confirmed.Add(13 * time.Hour) // SESSION_MAX 12 h has passed
	var devs []model.DeviceID
	for i := range 3 {
		id, err := st.CreateDevice(ctx, model.Device{Name: "plug-" + strconv.Itoa(i), Address: "192.0.2." + strconv.Itoa(10+i)})
		if err != nil {
			t.Fatal(err)
		}
		devs = append(devs, id)
	}
	seen := func(subject string, at time.Time) {
		t.Helper()
		if err := st.RecordLogin(ctx, store.PrincipalRecord{Subject: subject, DisplayName: subject, Kind: "sso", Role: "admin", UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	seen("sso-anna", confirmed)
	calls := &expiryCalls{}
	aud := &auditCapture{}
	e := ota.NewEngine(ota.Options{
		Commands: expiryRunner{calls}, Templates: expiryTemplates{calls}, Audit: aud,
		Principals: principalResolver{local: st, dir: st, maxAge: 12 * time.Hour, clk: fixedClock{now: now}},
	}, st, st, nil, firmwareOff{}, expiryBackups{calls}, clock.Real{}, nil)
	asOIDC := ota.WithActorKind(ctx, "oidc")

	cmd, _, err := e.SubmitCommand(asOIDC, "sso-anna", []ota.PolicyRequest{{DeviceID: devs[0], Commands: []string{"Power1 ON"}}})
	if err != nil {
		t.Fatal(err)
	}
	bk, _, err := e.SubmitBackup(asOIDC, "sso-anna", []model.DeviceID{devs[1]})
	if err != nil {
		t.Fatal(err)
	}
	tpl, _, err := e.SubmitTemplate(asOIDC, "sso-anna", ota.TemplateStart{}, []ota.TemplateRequest{{DeviceID: devs[2],
		Command: `Template {"NAME":"NOUS A1T","GPIO":[0,2],"FLAG":0,"BASE":18}`, Name: "NOUS A1T", Have: "layout-old", Want: "layout-new"}})
	if err != nil {
		t.Fatal(err)
	}
	runJobsUntilIdle(t, e, st)
	for name, batch := range map[string]model.BatchID{"command": cmd, "backup": bk, "template": tpl} {
		j := jobsOf(t, st, batch)[0]
		if j.State != model.JobFailed || !strings.Contains(j.LastError, "sign in again") {
			t.Errorf("%s job of the stale creator: %s %q, want failed with sign in again", name, j.State, j.LastError)
		}
	}
	if got := calls.all(); len(got) != 0 {
		t.Fatalf("a job of a creator whose role expired reached the device: %v", got)
	}
	aud.mu.Lock()
	refused := 0
	for _, ev := range aud.evs {
		if ev.Action == "command.bulk.refused" && ev.Actor == "sso-anna" && strings.Contains(ev.Result, "sign in again") {
			refused++
		}
	}
	aud.mu.Unlock()
	if refused != 3 {
		t.Errorf("%d audited refusals naming sign in again, want 3", refused)
	}

	// The stale creator cannot retry; a fresh admin can, and the retry runs as that admin.
	if _, err := e.SubmitRetry(asOIDC, "sso-anna", cmd, nil); !errors.Is(err, ota.ErrNotAllowed) || !errors.Is(err, ErrRoleExpired) {
		t.Fatalf("retry by the stale creator: %v, want ErrNotAllowed and ErrRoleExpired", err)
	}
	seen("sso-ben", now.Add(-time.Minute))
	res, err := e.SubmitRetry(asOIDC, "sso-ben", cmd, nil)
	if err != nil {
		t.Fatalf("retry by a fresh admin: %v", err)
	}
	runJobsUntilIdle(t, e, st)
	if j := jobsOf(t, st, res.Batch)[0]; j.State != model.JobSucceeded || j.CreatedBy != "sso-ben" {
		t.Errorf("the fresh admin's retry: %s by %s (%q)", j.State, j.CreatedBy, j.LastError)
	}
	if got := calls.all(); len(got) != 1 || got[0] != "command sso-ben "+strconv.FormatInt(int64(devs[0]), 10)+" Power1 ON" {
		t.Errorf("sent %v, want the one command as the fresh admin", got)
	}

	// Seen again (a sign-in or a re-check confirmed the role): the creator's jobs run.
	seen("sso-anna", now.Add(-time.Minute))
	again, _, err := e.SubmitBackup(asOIDC, "sso-anna", []model.DeviceID{devs[1]})
	if err != nil {
		t.Fatal(err)
	}
	runJobsUntilIdle(t, e, st)
	if j := jobsOf(t, st, again)[0]; strings.Contains(j.LastError, "sign in again") {
		t.Errorf("a creator seen again is still refused: %s %q", j.State, j.LastError)
	}
	if got := calls.all(); len(got) != 2 || got[1] != "backup sso-anna "+strconv.FormatInt(int64(devs[1]), 10) {
		t.Errorf("calls %v, want the backup of the creator seen again", got)
	}
}

// plainSMTP is a loopback SMTP receiver without TLS or auth: it counts the messages it accepts.
type plainSMTP struct {
	ln   net.Listener
	mu   sync.Mutex
	msgs int
}

func newPlainSMTP(t *testing.T) *plainSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &plainSMTP{ln: ln}
	t.Cleanup(func() { _ = ln.Close() }) // test server shutdown
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.session(c)
		}
	}()
	return s
}

func (s *plainSMTP) session(c net.Conn) {
	defer func() { _ = c.Close() }()                    // test server connection
	_ = c.SetDeadline(time.Now().Add(10 * time.Second)) // a stuck test must end
	r := bufio.NewReader(c)
	w := func(l string) { _, _ = c.Write([]byte(l + "\r\n")) } // a lost reply fails the test through the count
	w("220 fake ESMTP")
	inData := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case inData:
			if cmd == "." {
				inData = false
				s.mu.Lock()
				s.msgs++
				s.mu.Unlock()
				w("250 queued")
			}
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			w("250 fake")
		case cmd == "DATA":
			inData = true
			w("354 go ahead")
		case cmd == "QUIT":
			w("221 bye")
			return
		default:
			w("250 ok")
		}
	}
}

func (s *plainSMTP) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.msgs
}

// Why (#1600, maintainer decision of 2026-12-06): notifications must stay reliable. The role expiry is for
// jobs only. When an update transaction of a creator whose role was last confirmed long ago ends, the webhook
// and the e-mail still go out, and the browser push to that admin is still attempted (the subscription is
// kept and the send recorded on it), because the push owner check reads the stored role without the age.
// Guard: it passes before #1600 too; it fails if the expiry is applied to notifications or to isAdmin.
func TestNotificationsReachEveryChannelWhenTheCreatorsRoleExpired(t *testing.T) {
	mail := newPlainSMTP(t)
	port := strconv.Itoa(mail.ln.Addr().(*net.TCPAddr).Port)
	a, svc, sent := notifyRuntime(t, map[string]string{"NOTIFY_SMTP": "true", "NOTIFY_SMTP_HOST": "127.0.0.1", "NOTIFY_SMTP_PORT": port,
		"NOTIFY_SMTP_SECURITY": "none", "NOTIFY_SMTP_FROM": "fleet@example.test", "NOTIFY_SMTP_TO": "admin@example.test"})
	ctx := t.Context()
	if a.push == nil {
		t.Fatal("web push is off")
	}
	confirmed := time.Now().Add(-30 * 24 * time.Hour) // far past SESSION_MAX
	if err := svc.Store.RecordLogin(ctx, store.PrincipalRecord{Subject: "sso-anna", DisplayName: "Anna", Kind: "sso", Role: "admin", UpdatedAt: confirmed}); err != nil {
		t.Fatal(err)
	}
	// The browser key is not valid base64url, so the send fails at once without any network, and the failure
	// is recorded on the row: proof that the owner check let the push through.
	sub := store.PushSubscription{Endpoint: "https://push.example.test/send/anna", P256dh: "not base64url!", Auth: "not base64url!",
		OwnerMethod: "oidc", OwnerSubject: "sso-anna", Label: "Firefox on Linux", CreatedAt: confirmed}
	if err := svc.Store.SavePushSubscription(ctx, sub); err != nil {
		t.Fatal(err)
	}
	d, err := svc.Store.CreateDevice(ctx, model.Device{Name: "plug", Address: "192.0.2.20"})
	if err != nil {
		t.Fatal(err)
	}
	job := model.Job{DeviceID: d, State: model.JobQueued, Stage: model.StageFinal, Policy: model.PolicyOnlyNewer, TargetRelease: "16.1.0",
		TargetVariant: "tasmota", CreatedKind: "oidc"}
	batch, ids, err := svc.Store.CreateBatch(ctx, "sso-anna", []model.Job{job})
	if err != nil {
		t.Fatal(err)
	}
	job.ID, job.BatchID, job.State = ids[0], batch, model.JobFailed
	if err := svc.Store.SaveTransition(ctx, job, model.JobEvent{JobID: ids[0], From: model.JobQueued, To: model.JobFailed, Event: "test"}); err != nil {
		t.Fatal(err)
	}
	a.notifyBatchDone(job)
	if got := sent(); len(got) != 1 || !strings.Contains(got[0], `"event":"update.finished"`) {
		t.Errorf("webhook got %v, want one update.finished", got)
	}
	if n := mail.count(); n != 1 {
		t.Errorf("%d e-mails, want 1", n)
	}
	subs, err := svc.Store.ListPushSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 1 || subs[0].LastError == "" {
		t.Errorf("push subscription of the admin %+v: want it kept and the send attempted", subs)
	}
}
