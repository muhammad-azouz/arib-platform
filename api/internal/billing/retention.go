package billing

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/aribpos/license-api/internal/mail"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

// This file is about the central data of a tenant whose cloud ended. It is kept
// for 30 days from the day sync stops, the owner is warned twice, and then an
// admin may delete it. Nothing here deletes by itself, and the databases on the
// merchant's own PCs are never touched.

const (
	keepFor    = 30 * 24 * time.Hour
	warnedWeek = 7 * 24 * time.Hour
	warnedDay  = 24 * time.Hour
)

// Refusals of Delete.
var (
	ErrCloudRunning  = errors.New("cloud is not over for this client; nothing was deleted")
	ErrNoCentralData = errors.New("there is no central data to delete")
	ErrStillKept     = errors.New("the central data is still kept for this client; nothing was deleted")
	// ErrDropNotStarted, wrapped by drop, means the database is certainly still
	// there: nothing was sent to the server that has it.
	ErrDropNotStarted = errors.New("the deletion did not start; nothing was deleted")
	ErrNotWarnedTwice = errors.New("the client has not had both warnings yet; nothing was deleted")
)

// RetentionState is where the central data of a tenant is after sync stopped.
type RetentionState struct {
	StoppedAt time.Time
	KeptUntil time.Time // at least; it moves if a warning goes out late
	Week, Day *model.CloudWarning
	Deleted   bool
	// Unfinished means a deletion was started and its end is not known.
	Unfinished bool
}

// Deletable reports whether an admin may delete the data.
func (r RetentionState) Deletable(now time.Time) bool {
	return !r.Deleted && r.Week != nil && r.Day != nil && now.After(r.KeptUntil)
}

// RetentionOf derives the state of a tenant's central data. False: sync has not
// stopped, or there is no central data.
//
// Nobody gets less than 30 days from the day they came from the old system, less
// than 7 days from the first warning, or less than one from the second.
func RetentionOf(t *model.Tenant, now time.Time) (RetentionState, bool) {
	if t.Entitlement == nil || t.DBName == "" {
		return RetentionState{}, false
	}
	sum := Summarize(t, nil, now)
	if sum.State != StateExpired {
		return RetentionState{}, false
	}
	r := RetentionState{StoppedAt: sum.GraceUntil, KeptUntil: sum.GraceUntil.Add(keepFor)}
	atLeast := func(until time.Time) {
		if until.After(r.KeptUntil) {
			r.KeptUntil = until
		}
	}
	if at := t.Entitlement.MigratedAt; at != nil {
		atLeast(at.Add(keepFor))
	}
	if d := t.CloudData; d != nil {
		if d.StoppedAt.Equal(r.StoppedAt) {
			r.Week, r.Day = d.Week, d.Day
		}
		if d.DeletedStop != nil && d.DeletedStop.Equal(r.StoppedAt) {
			r.Deleted = d.DeletedAt != nil
			r.Unfinished = !r.Deleted
		}
	}
	if r.Week != nil {
		atLeast(r.Week.ClaimedAt.Add(warnedWeek))
	}
	if r.Day != nil {
		atLeast(r.Day.ClaimedAt.Add(warnedDay))
	}
	return r, true
}

// NeedsFullResync reports whether a tenant's cloud runs again after its central
// data was deleted, and when that was. Each branch then has to send everything
// again.
func NeedsFullResync(t *model.Tenant, now time.Time) (deletedAt time.Time, needed bool) {
	if t.CloudData == nil || t.CloudData.DeletingAt == nil || !SyncAllowed(Summarize(t, nil, now)) {
		return time.Time{}, false
	}
	return *t.CloudData.DeletingAt, true
}

// WarningMailer sends the warnings. An error other than mail.ErrUncertain means
// the message was certainly not sent.
type WarningMailer interface {
	SendCloudDataWarning(ctx context.Context, to, tenantName string, stoppedAt, keptUntil time.Time, daysLeft int) error
}

// Retention warns owners whose cloud ended and deletes their central data when
// an admin says so.
type Retention struct {
	store *mongostore.Store
	mail  WarningMailer
	drop  func(ctx context.Context, actor, tenantID string) error
	log   *slog.Logger
	now   func() time.Time
}

// NewRetention builds a Retention. drop deletes a tenant's central database.
func NewRetention(store *mongostore.Store, m WarningMailer, drop func(ctx context.Context, actor, tenantID string) error, log *slog.Logger) *Retention {
	return &Retention{store: store, mail: m, drop: drop, log: log, now: mongoNow}
}

// Run sends the warnings that are due, now and then every interval.
func (r *Retention) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := r.Warn(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("cloud data warnings", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Warn sends every warning that is due. It is safe to run twice at once.
func (r *Retention) Warn(ctx context.Context) error {
	tenants, err := r.store.TenantsWithEndedCloud(ctx, r.now())
	if err != nil {
		return err
	}
	var all []error
	for i := range tenants {
		all = append(all, r.warn(ctx, &tenants[i]))
	}
	return errors.Join(all...)
}

func (r *Retention) warn(ctx context.Context, t *model.Tenant) error {
	now := r.now()
	state, ok := RetentionOf(t, now)
	if !ok || state.Deleted {
		return nil
	}
	var which mongostore.CloudWarningField
	var days int
	kept := state.KeptUntil
	switch {
	case state.Week == nil && !now.Before(kept.Add(-warnedWeek)):
		which, days = mongostore.WarningWeek, 7
		kept = later(kept, now.Add(warnedWeek))
	case state.Week != nil && state.Day == nil && !now.Before(kept.Add(-warnedDay)):
		which, days = mongostore.WarningDay, 1
		kept = later(kept, now.Add(warnedDay))
	default:
		return nil
	}
	owner, err := r.store.AccountByID(ctx, t.AccountID)
	if err != nil {
		return err
	}
	claimed, err := r.store.ClaimCloudWarning(ctx, t, which, state.StoppedAt, now)
	if err != nil || !claimed {
		return err
	}
	err = r.mail.SendCloudDataWarning(ctx, owner.Email, t.Name, state.StoppedAt, kept, days)
	if errors.Is(err, mail.ErrUncertain) {
		return err // keep the claim: once too few is better than twice
	}
	// The answer must be stored even if the server is shutting down.
	return errors.Join(err, r.store.EndCloudWarning(context.WithoutCancel(ctx), t.ID, which, now, err == nil, r.now()))
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// LapsedTenant is a line of the admin's list.
type LapsedTenant struct {
	TenantID   string     `json:"tenant_id"`
	AccountID  string     `json:"account_id"`
	Name       string     `json:"name"`
	Email      string     `json:"email"`
	StoppedAt  time.Time  `json:"stopped_at"`
	KeptUntil  time.Time  `json:"kept_until"`
	WeekSentAt *time.Time `json:"week_sent_at"`
	DaySentAt  *time.Time `json:"day_sent_at"`
	// Uncertain: a warning was started, and nobody knows if it arrived.
	Uncertain bool `json:"uncertain"`
	// Unfinished: a deletion was started and did not end well.
	Unfinished bool `json:"unfinished"`
	// AwaitingPayment: the client has an unpaid invoice for cloud.
	AwaitingPayment bool `json:"awaiting_payment"`
	Deletable       bool `json:"deletable"`
}

// Lapsed lists the tenants whose sync stopped and whose central data is still
// there, the oldest first.
func (r *Retention) Lapsed(ctx context.Context) ([]LapsedTenant, error) {
	now := r.now()
	tenants, err := r.store.TenantsWithEndedCloud(ctx, now)
	if err != nil {
		return nil, err
	}
	out := []LapsedTenant{}
	for i := range tenants {
		t := &tenants[i]
		s, ok := RetentionOf(t, now)
		if !ok || s.Deleted {
			continue
		}
		line := LapsedTenant{TenantID: t.ID, AccountID: t.AccountID, Name: t.Name, StoppedAt: s.StoppedAt, KeptUntil: s.KeptUntil,
			Unfinished: s.Unfinished, Deletable: s.Deletable(now)}
		if s.Week != nil {
			line.WeekSentAt = s.Week.SentAt
		}
		if s.Day != nil {
			line.DaySentAt = s.Day.SentAt
		}
		line.Uncertain = (s.Week != nil && s.Week.SentAt == nil) || (s.Day != nil && s.Day.SentAt == nil)
		owner, err := r.store.AccountByID(ctx, t.AccountID)
		if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
			return nil, err
		}
		if owner != nil {
			line.Email = owner.Email
		}
		invoices, err := r.store.InvoicesByTenant(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		line.AwaitingPayment = slices.ContainsFunc(invoices, func(inv model.Invoice) bool {
			return inv.Status == model.InvoicePending && slices.ContainsFunc(inv.Lines, func(l model.InvoiceLine) bool { return strings.HasPrefix(l.Code, "cloud_") })
		})
		out = append(out, line)
	}
	slices.SortFunc(out, func(a, b LapsedTenant) int {
		return cmp.Or(a.KeptUntil.Compare(b.KeptUntil), cmp.Compare(a.TenantID, b.TenantID))
	})
	return out, nil
}

// Delete deletes the central data of one tenant for an admin. Everything is
// checked again here, and a payment that arrives before the deletion starts
// prevents it.
func (r *Retention) Delete(ctx context.Context, actor, tenantID string) error {
	t, err := r.store.TenantByID(ctx, tenantID)
	if err != nil {
		return err
	}
	now := r.now()
	s, ok := RetentionOf(t, now)
	switch {
	case t.DBName == "" || s.Deleted:
		return ErrNoCentralData
	case !ok:
		return ErrCloudRunning
	case !now.After(s.KeptUntil):
		return ErrStillKept
	case !s.Deletable(now):
		return ErrNotWarnedTwice
	}
	claimed, err := r.store.ClaimCloudDeletion(ctx, t, s.StoppedAt, now)
	if err != nil {
		return err
	}
	if !claimed {
		return ErrCloudRunning
	}
	// From here on it has begun: a closed browser must not stop it halfway.
	ctx = context.WithoutCancel(ctx)
	if err := r.drop(ctx, actor, tenantID); err != nil {
		if errors.Is(err, ErrDropNotStarted) {
			return errors.Join(err, r.store.UndoCloudDeletion(ctx, t, now))
		}
		return err // DeletingAt stays: the data may be gone all the same
	}
	return r.store.EndCloudDeletion(ctx, tenantID, r.now())
}
