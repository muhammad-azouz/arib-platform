package device

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/model"
	"github.com/aribpos/license-api/internal/updates"
)

// This file serves old desktops of tenants on the new license system. They keep
// calling /v1/devices/* and keep getting the old token, written from the
// tenant's entitlement: a License value is built for each answer and never
// stored, so there is no second copy of what the tenant owns.

// UseEntitlements connects the service to the new license system. Accounts that
// are not on it (entitlement.ErrNotMigrated) go on as before. Call it before
// serving requests.
func (s *Service) UseEntitlements(d *entitlement.Devices) { s.entitled = d }

// notEntitled reports whether err leaves the request to the old system.
func notEntitled(err error) bool {
	return errors.Is(err, entitlement.ErrNotMigrated) || errors.Is(err, entitlement.ErrMembersCannotCreateTenant)
}

func (s *Service) bindEntitled(ctx context.Context, accountID string, pc entitlement.PC, appVersion string) (*Result, error) {
	b, err := s.entitled.Bind(ctx, accountID, entitlement.BindRequest{PC: pc, AnyBranch: true})
	switch {
	case errors.Is(err, entitlement.ErrSlotLimit), errors.Is(err, entitlement.ErrBranchInactive):
		return nil, ErrNoLicense
	case errors.Is(err, entitlement.ErrTrialUsed):
		return nil, ErrTrialUsed
	case errors.Is(err, entitlement.ErrSuspended):
		return nil, ErrLicenseInactive
	case err != nil:
		return nil, err
	case entitlement.Trial(*b.Tenant.Entitlement, time.Now()) == entitlement.TrialEnded:
		return nil, ErrTrialEnded
	}
	return s.issueEntitled(b, appVersion)
}

func (s *Service) validateEntitled(ctx context.Context, accountID, machineID, appVersion string) (*Result, error) {
	b, err := s.entitled.Find(ctx, accountID, machineID)
	switch {
	case errors.Is(err, entitlement.ErrUnknownBinding):
		return nil, ErrNotBound
	case errors.Is(err, entitlement.ErrSuspended):
		return nil, ErrLicenseInactive
	case err != nil:
		return nil, err
	case entitlement.Trial(*b.Tenant.Entitlement, time.Now()) == entitlement.TrialEnded:
		return nil, ErrLicenseInactive
	}
	return s.issueEntitled(b, appVersion)
}

func (s *Service) releaseEntitled(ctx context.Context, accountID, deviceID string) error {
	err := s.entitled.ReleaseByID(ctx, accountID, deviceID)
	var limit *entitlement.ReleaseLimitError
	switch {
	case errors.As(err, &limit):
		return ErrReleaseLimit
	case errors.Is(err, entitlement.ErrForbidden):
		return ErrForbidden
	}
	return err
}

func (s *Service) issueEntitled(b *entitlement.Binding, appVersion string) (*Result, error) {
	e := *b.Tenant.Entitlement
	l := s.licenseFor(b.Tenant, b.AribLinkSlots())
	tok, reval, hard, err := s.licenses.TokenFor(&l, b.Device.MachineID, appVersion != "")
	if err != nil {
		return nil, err
	}
	res := &Result{
		License: tok, LicenseID: l.ID, Features: l.Features, Modules: l.Modules,
		RevalidateBy: reval, HardExpiry: hard, DeviceID: b.Device.ID,
	}
	// As in issue: a refused version still gets the current token.
	return res, s.checkVersion(e, *l.UpdatesUntil, appVersion)
}

// licenseFor writes a tenant's entitlement as an old license.
func (s *Service) licenseFor(t *model.Tenant, aribLinkSlots int) model.License {
	e := *t.Entitlement
	until := s.updatesUntil(e)
	l := model.License{
		ID: t.ID, AccountID: t.AccountID, Type: model.LicensePaid, Status: model.LicenseActive,
		Modules: legacyModules(e.Modules), Seats: aribLinkSlots,
		ExpiresAt: e.TrialEndsAt, UpdatesUntil: &until,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
	if e.TrialEndsAt != nil {
		l.Type, l.Features = model.LicenseTrial, "Trial"
	}
	if t.Status != model.TenantActive {
		l.Status = model.LicenseSuspended
	}
	return l
}

// legacyModules adds AribLink, which is no longer a module but a number of
// slots, and the core modules. Without those an empty list would read as "every
// module" (model.IsLegacyModuleList).
func legacyModules(modules []string) []string {
	known := []string{model.ModuleAribLink}
	for _, m := range modules {
		if _, ok := model.ModuleByCode(m); ok {
			known = append(known, m)
		}
	}
	out, _ := model.NormalizeModules(known) // fails only on unknown codes
	return out
}

// updatesUntil is the one date an old desktop understands. Paid cloud and a
// granted version cannot be told to it in any other way than a later date.
func (s *Service) updatesUntil(e model.Entitlement) time.Time {
	until := e.UpdatesUntil
	if e.Cloud != nil && e.Cloud.PaidUntil.After(until) {
		until = e.Cloud.PaidUntil
	}
	if e.GrantedVersion != "" {
		for _, r := range s.versions.Releases() {
			r.Critical = false // free without moving the date
			if r.CoveredBy(model.Entitlement{GrantedVersion: e.GrantedVersion}) && r.PublishedAt.After(until) {
				until = r.PublishedAt
			}
		}
	}
	// The token has whole seconds. Rounding down would put a release outside
	// its own date.
	if t := until.Truncate(time.Second); !t.Equal(until) {
		until = t.Add(time.Second)
	}
	return until
}

// checkVersion refuses a known release that the entitlement does not cover. It
// lets through old clients, which send no version, and versions that no
// changelog knows.
func (s *Service) checkVersion(e model.Entitlement, until time.Time, appVersion string) error {
	if appVersion == "" {
		return nil
	}
	r, known := s.versions.Release(appVersion)
	if !known || r.CoveredBy(e) {
		return nil
	}
	newest, _ := s.versions.Newest(func(r updates.Release) bool { return r.CoveredBy(e) })
	return &VersionNotEntitledError{UpdatesUntil: until, MaxEntitledVersion: newest.Version}
}

// Overview is what /v1/me shows of an account's tenants on the new system.
type Overview struct {
	Licenses []model.License
	Devices  []model.Device
	// Owner is false when the account was only invited to those tenants. It may
	// then still have a license of its own in the old system.
	Owner bool
}

// Overview lists the account's tenants on the new system as old licenses, with
// their PCs. It is empty for an account that has none.
func (s *Service) Overview(ctx context.Context, accountID string) (*Overview, error) {
	out := &Overview{}
	if s.entitled == nil {
		return out, nil
	}
	tenants, err := s.entitled.Tenants(ctx, accountID)
	if err != nil {
		return nil, err
	}
	for _, t := range tenants {
		out.Owner = out.Owner || t.Tenant.AccountID == accountID
		out.Licenses = append(out.Licenses, s.licenseFor(t.Tenant, t.AribLinkSlots))
		for _, d := range slices.Backward(t.Devices) { // newest first, as before
			out.Devices = append(out.Devices, model.Device{
				ID: d.ID, LicenseID: t.Tenant.ID, AccountID: accountID,
				MachineID: d.MachineID, MachineName: d.MachineName, OS: d.OS, Status: d.Status,
				BoundAt: d.BoundAt, LastSeenAt: d.LastSeenAt, LastValidatedAt: d.LastSeenAt,
			})
		}
	}
	return out, nil
}
