package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/mail"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

const dayLong = 24 * time.Hour

// lapsed is a retention service on a clock the test moves, with a fake mail
// server and a fake gateway.
type lapsed struct {
	*Retention
	t     *testing.T
	store *mongostore.Store
	clock time.Time

	mu     sync.Mutex
	mails  []string // "to daysLeft keptUntil"
	drops  []string
	broken error
	gate   error
	stop   time.Time // when sync stopped
}

func (l *lapsed) SendCloudDataWarning(_ context.Context, to, _ string, _, kept time.Time, days int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.broken != nil {
		return l.broken
	}
	l.mails = append(l.mails, fmt.Sprintf("%s %d %s", to, days, kept.Format(time.DateOnly)))
	return nil
}

func (l *lapsed) drop(_ context.Context, _, tenantID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.gate != nil {
		return l.gate
	}
	l.drops = append(l.drops, tenantID)
	return nil
}

// newLapsed has tenant "t" whose cloud was paid until 1 Mar 2027: sync stops on
// 8 Mar and the data is kept until 7 Apr.
func newLapsed(t *testing.T, edit func(*model.Tenant)) *lapsed {
	t.Helper()
	store, _ := testStore(t)
	l := &lapsed{t: t, store: store}
	paid := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	tn := &model.Tenant{ID: "t", AccountID: "a", Name: "Shop", Status: model.TenantActive, DBName: "arib_t", ShardID: "s",
		Entitlement: &model.Entitlement{Cloud: &model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: paid}}}
	if edit != nil {
		edit(tn)
	}
	l.stop = Summarize(tn, nil, paid).GraceUntil
	ctx := context.Background()
	if err := store.InsertAccount(ctx, &model.Account{ID: "a", Email: "a@shop.test"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertTenant(ctx, tn); err != nil {
		t.Fatal(err)
	}
	l.Retention = NewRetention(store, l, l.drop, slog.New(slog.DiscardHandler))
	l.Retention.now = func() time.Time { return l.clock }
	return l
}

// hourly runs the job every hour from one day after sync stopped to another,
// twice each time as two servers would.
func (l *lapsed) hourly(from, to int) {
	l.t.Helper()
	for l.clock = l.stop.Add(time.Duration(from) * dayLong); !l.clock.After(l.stop.Add(time.Duration(to) * dayLong)); l.clock = l.clock.Add(time.Hour) {
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				if err := l.Warn(context.Background()); err != nil && l.broken == nil {
					l.t.Error(err)
				}
			})
		}
		wg.Wait()
	}
	l.clock = l.stop.Add(time.Duration(to) * dayLong)
}

func (l *lapsed) delete(want error) {
	l.t.Helper()
	if err := l.Delete(context.Background(), "admin", "t"); !errors.Is(err, want) || (want == nil && err != nil) {
		l.t.Fatalf("delete at day %.1f = %v, want %v", l.clock.Sub(l.stop).Hours()/24, err, want)
	}
}

func (l *lapsed) wantMails(want ...string) {
	l.t.Helper()
	if fmt.Sprint(l.mails) != fmt.Sprint(want) {
		l.t.Fatalf("mails %q, want %q", l.mails, want)
	}
}

func (l *lapsed) list() []LapsedTenant {
	l.t.Helper()
	out, err := l.Lapsed(context.Background())
	if err != nil {
		l.t.Fatal(err)
	}
	return out
}

func (l *lapsed) pay(until time.Time) {
	l.t.Helper()
	seen, err := l.store.TenantByID(context.Background(), "t")
	if err != nil {
		l.t.Fatal(err)
	}
	if ok, err := l.store.ReplaceCloud(context.Background(), "t", seen.Entitlement.Cloud, &model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: until}, l.clock); err != nil || !ok {
		l.t.Fatal(ok, err)
	}
}

func TestRetention_WarnsTwiceThenAnAdminDeletes(t *testing.T) {
	l := newLapsed(t, nil)
	l.hourly(-3, -1) // the grace week
	if len(l.list()) != 0 {
		t.Error("listed while sync works")
	}
	l.delete(ErrCloudRunning)
	l.hourly(0, 22)
	l.wantMails()
	l.hourly(22, 25)
	l.wantMails("a@shop.test 7 2027-04-07")
	l.hourly(25, 29)
	l.delete(ErrStillKept)
	l.hourly(29, 30)
	l.wantMails("a@shop.test 7 2027-04-07", "a@shop.test 1 2027-04-07")
	if got := l.list(); len(got) != 1 || got[0].Deletable || got[0].WeekSentAt == nil || got[0].DaySentAt == nil || got[0].Email != "a@shop.test" {
		t.Errorf("list %+v", got)
	}
	l.delete(ErrStillKept)
	l.hourly(31, 60)
	if len(l.mails) != 2 || len(l.drops) != 0 {
		t.Fatalf("mails %q; deleted without an admin: %v", l.mails, l.drops)
	}
	if got := l.list(); !got[0].Deletable {
		t.Errorf("list %+v", got)
	}
	l.delete(nil)
	if len(l.drops) != 1 || len(l.list()) != 0 {
		t.Errorf("dropped %v, list %+v", l.drops, l.list())
	}
	l.delete(ErrNoCentralData)

	// The client comes back: a full resync is needed. Then cloud ends again, and
	// everything counts from the start.
	tn, _ := l.store.TenantByID(context.Background(), "t")
	if _, needed := NeedsFullResync(tn, l.clock); needed {
		t.Error("resync while sync is stopped")
	}
	l.pay(l.clock.Add(30 * dayLong))
	tn, _ = l.store.TenantByID(context.Background(), "t")
	if _, needed := NeedsFullResync(tn, l.clock); !needed {
		t.Error("nobody tells the client to resync")
	}
	l.stop = tn.Entitlement.Cloud.PaidUntil.Add(graceAfter)
	l.hourly(20, 31)
	if len(l.mails) != 4 || len(l.list()) != 1 {
		t.Errorf("second time: mails %q, list %+v", l.mails, l.list())
	}
}

func TestRetention_PayingStopsEverything(t *testing.T) {
	l := newLapsed(t, nil)
	l.hourly(22, 31)
	stale, err := l.store.TenantByID(context.Background(), "t")
	if err != nil {
		t.Fatal(err)
	}
	l.pay(l.clock.Add(30 * dayLong))
	if len(l.list()) != 0 {
		t.Error("still listed")
	}
	l.delete(ErrCloudRunning)

	// The payment came after the deletion looked, but before it began.
	if ok, err := l.store.ClaimCloudDeletion(context.Background(), stale, l.stop, l.clock); ok || err != nil {
		t.Errorf("claimed = %v %v on an old date", ok, err)
	}
	if ok, err := l.store.ClaimCloudWarning(context.Background(), stale, mongostore.WarningDay, l.stop, l.clock); ok || err != nil {
		t.Errorf("warned a client who paid: %v %v", ok, err)
	}
	if len(l.drops) != 0 {
		t.Error("deleted")
	}
}

func TestRetention_TrialCloudAndClientsFromTheOldSystem(t *testing.T) {
	trial := newLapsed(t, func(t *model.Tenant) { t.Entitlement.Cloud.Interval = model.CloudTrial })
	if !trial.stop.Equal(time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("trial cloud stops %v, want at its end", trial.stop)
	}
	trial.hourly(0, 31)
	trial.wantMails("a@shop.test 7 2027-03-31", "a@shop.test 1 2027-03-31")
	trial.delete(nil)

	// Cloud ended long before the migration, on day 400.
	migrated := time.Date(2027, 3, 8, 12, 0, 0, 0, time.UTC).Add(400 * dayLong)
	old := newLapsed(t, func(t *model.Tenant) { t.Entitlement.MigratedAt = &migrated })
	old.hourly(400, 422)
	old.wantMails()
	old.delete(ErrStillKept)
	old.hourly(423, 430)
	old.wantMails("a@shop.test 7 2028-05-11", "a@shop.test 1 2028-05-11")
	old.delete(ErrStillKept)
	old.clock = old.clock.Add(2 * time.Hour)
	old.delete(nil)
}

func TestRetention_LateAndFailedMail(t *testing.T) {
	l := newLapsed(t, nil)
	l.broken = mail.ErrNotConfigured
	l.hourly(20, 40)
	l.delete(ErrNotWarnedTwice) // never warned: never deletable
	l.broken = nil
	l.hourly(40, 48) // the week and the day count from when they were sent
	l.wantMails("a@shop.test 7 2027-04-24", "a@shop.test 1 2027-04-24")
	l.delete(nil)

	// The connection broke at the end of the message: not again, but the admin
	// sees it.
	l = newLapsed(t, nil)
	l.broken = mail.ErrUncertain
	l.hourly(23, 24)
	l.broken = nil
	l.hourly(24, 26)
	l.wantMails()
	if got := l.list(); len(got) != 1 || !got[0].Uncertain || got[0].WeekSentAt != nil {
		t.Errorf("list %+v", got)
	}
}

func TestRetention_GatewayFails(t *testing.T) {
	l := newLapsed(t, nil)
	l.hourly(22, 31)
	l.gate = errors.New("no gateway")
	if err := l.Delete(context.Background(), "admin", "t"); err == nil || !strings.Contains(err.Error(), "no gateway") {
		t.Fatalf("err = %v", err)
	}
	if got := l.list(); len(got) != 1 || !got[0].Unfinished || !got[0].Deletable {
		t.Errorf("list %+v", got)
	}
	l.gate = nil
	l.delete(nil)
}

func TestRetention_OnlyTheirBusiness(t *testing.T) {
	for name, edit := range map[string]func(*model.Tenant){
		"old system":       func(t *model.Tenant) { t.Entitlement = nil },
		"never had cloud":  func(t *model.Tenant) { t.Entitlement.Cloud = nil },
		"no central data":  func(t *model.Tenant) { t.DBName = "" },
		"cloud is running": func(t *model.Tenant) { t.Entitlement.Cloud.PaidUntil = time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC) },
	} {
		l := newLapsed(t, edit)
		l.stop = time.Date(2027, 3, 8, 0, 0, 0, 0, time.UTC)
		l.hourly(22, 31)
		if len(l.mails) != 0 || len(l.list()) != 0 {
			t.Errorf("%s: mails %v, list %v", name, l.mails, l.list())
		}
		if err := l.Delete(context.Background(), "admin", "t"); err == nil || len(l.drops) != 0 {
			t.Errorf("%s: deleted, %v", name, err)
		}
	}
}
