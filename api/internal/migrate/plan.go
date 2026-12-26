package migrate

import (
	"cmp"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/model"
)

// goodwillMonths is how long everyone who paid gets updates from the day they
// are migrated, unless their license already says longer.
const goodwillMonths = 12

// Kind is what the customer is on the new system.
type Kind string

const (
	KindPaid  Kind = "paid"
	KindTrial Kind = "trial" // also one that has ended
)

// Plan is what the migration does for one account.
type Plan struct {
	AccountID, Email, Client string
	TenantID, TenantName     string
	NewTenant                bool // the account has none yet

	Kind    Kind
	Modules []string
	// LatestUpdates is the latest updates date on the licenses. The tenant gets
	// it, or 12 months from the migration if that is later. Zero = none has one.
	LatestUpdates    time.Time
	UnlimitedUpdates bool // a license had no updates date at all
	TrialEndsAt      *time.Time
	TrialEndsToday   bool // nobody knows an end, so it is the day of the migration
	Cloud            *model.CloudSubscription

	// PendingSlots are the PC slots of a tenant without a branch; 0 = it has
	// branches.
	PendingSlots int
	Branches     []BranchPlan
	PCs          []PC
	Bills        []model.Bill

	// Blockers keep the account on the old system until somebody decides.
	Blockers []Issue
	// Notes are worth reading and change nothing.
	Notes []Issue

	// PaidLicenses counts the usable paid licenses, which is how many PCs the
	// old system lets in.
	PaidLicenses int
	HasCentralDB bool
	Members      []Member
}

// BranchPlan is one existing branch.
type BranchPlan struct {
	ID, Name    string
	Slots       int
	SeatsBefore int
}

// PC is a PC that keeps working.
type PC struct {
	MachineID, MachineName, OS string
	BranchID                   string // empty = waits for the pending branch
	BindingID                  string // its BranchDevice; empty = has none yet
	BoundAt, LastSeenAt        time.Time
}

// Member is somebody invited to the tenant.
type Member struct {
	Email   string
	Pending bool
}

// Issue is one thing to know about an account.
type Issue struct {
	Code IssueCode
	Text string
}

// IssueCode names a section of the report.
type IssueCode string

const (
	// Blockers.
	NeedPlace         IssueCode = "place"
	NeedTenant        IssueCode = "tenant"
	NeedEndDate       IssueCode = "end_date"
	NeedStopped       IssueCode = "stopped"
	NeedNoLicense     IssueCode = "no_license"
	NeedSuspended     IssueCode = "tenant_suspended"
	NeedBranch        IssueCode = "branch"
	NeedUnderstanding IssueCode = "not_understood"
	NeedSkip          IssueCode = "skip"

	// Notes.
	NoteUnlimited   IssueCode = "unlimited"
	NoteCount       IssueCode = "count"
	NotePending     IssueCode = "pending"
	NoteCloud       IssueCode = "cloud"
	NoteStopped     IssueCode = "stopped_too"
	NoteMembers     IssueCode = "members"
	NoteSharedPC    IssueCode = "shared_pc"
	NoteTwoBranches IssueCode = "two_branches"
	NoteAribLink    IssueCode = "ariblink"
	NoteTrial       IssueCode = "trial"
)

// Decision is what the owner decided for one account. It is given to the dry
// run, and the plan file carries it to the real run.
type Decision struct {
	Skip          bool              `json:"skip,omitempty"`           // leave it on the old system
	Tenant        string            `json:"tenant,omitempty"`         // which tenant gets everything
	Place         map[string]string `json:"place,omitempty"`          // machine id -> branch id
	PCSlots       map[string]int    `json:"pc_slots,omitempty"`       // branch id, or "pending" -> PCs
	TreatAs       Kind              `json:"treat_as,omitempty"`       // "paid" or "trial", when the licenses do not say
	KeepSuspended bool              `json:"keep_suspended,omitempty"` // the tenant stays suspended, and its PCs stop
}

// Decisions are by account id.
type Decisions map[string]Decision

// Blocked reports whether the account stays on the old system.
func (p *Plan) Blocked() bool { return len(p.Blockers) > 0 }

func (p *Plan) block(code IssueCode, format string, a ...any) {
	p.Blockers = append(p.Blockers, Issue{code, fmt.Sprintf(format, a...)})
}

func (p *Plan) note(code IssueCode, format string, a ...any) {
	p.Notes = append(p.Notes, Issue{code, fmt.Sprintf(format, a...)})
}

// Fingerprint identifies the outcome of the plan. It is equal as long as the
// customer would get the same, whatever else changed in their documents.
func (p *Plan) Fingerprint() string {
	type pc struct{ Machine, Branch string }
	type branch struct {
		ID    string
		Slots int
	}
	type bill struct {
		ID, Status string
		Amount     int64
		EndsAt     int64
	}
	out := struct {
		Tenant        string
		New           bool
		Kind          Kind
		Modules       []string
		LatestUpdates int64
		Unlimited     bool
		TrialEndsAt   int64
		Cloud         string
		Pending       int
		Branches      []branch
		PCs           []pc
		Bills         []bill
		Blockers      []IssueCode
	}{
		Tenant: p.TenantID, New: p.NewTenant, Kind: p.Kind, Modules: p.Modules, LatestUpdates: p.LatestUpdates.UnixMilli(),
		Unlimited: p.UnlimitedUpdates, Pending: p.PendingSlots,
	}
	// An end of "today" is another date tomorrow, but the same decision.
	if p.TrialEndsAt != nil && !p.TrialEndsToday {
		out.TrialEndsAt = p.TrialEndsAt.UnixMilli()
	}
	if p.Cloud != nil {
		out.Cloud = fmt.Sprint(p.Cloud.Interval, p.Cloud.PaidUntil.UnixMilli())
	}
	for _, b := range p.Branches {
		out.Branches = append(out.Branches, branch{b.ID, b.Slots})
	}
	for _, d := range p.PCs {
		out.PCs = append(out.PCs, pc{d.MachineID, d.BranchID})
	}
	for _, b := range p.Bills {
		out.Bills = append(out.Bills, bill{b.ID, string(b.Status), b.Amount, b.EndsAt.UnixMilli()})
	}
	for _, i := range p.Blockers {
		out.Blockers = append(out.Blockers, i.Code)
	}
	raw, _ := json.Marshal(out)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// Entitlement is what the tenant owns if it is migrated at the given moment.
func (p *Plan) Entitlement(at time.Time) *model.Entitlement {
	e := &model.Entitlement{Modules: p.Modules, UpdatesUntil: p.UpdatesUntil(at), TrialEndsAt: p.TrialEndsAt, Cloud: p.Cloud, MigratedAt: &at}
	if p.PendingSlots > 0 {
		e.PendingBranch = &model.PendingBranch{PCSlots: p.PendingSlots, AribLinkSlots: 1}
	}
	return e
}

// UpdatesUntil is the updates date for a migration at the given moment. A trial
// has updates for as long as it lasts, as every trial.
func (p *Plan) UpdatesUntil(at time.Time) time.Time {
	until := entitlement.AddMonths(at, goodwillMonths)
	if p.Kind == KindTrial {
		until = *p.TrialEndsAt
	}
	if p.LatestUpdates.After(until) {
		until = p.LatestUpdates
	}
	return until
}

// Result is the plan for a whole snapshot.
type Result struct {
	Plans []Plan // by client email
	// Done are accounts that are on the new system already.
	Done int
	// Staff are invited members with nothing of their own to migrate, except
	// maybe a signup trial.
	Staff []string
	// Empty are accounts without a license or a tenant.
	Empty int
	// Problems belong to no account that is planned.
	Problems      []Problem
	UnknownFields map[string]int
}

// Build plans every account in the snapshot. It is pure.
func Build(s *Snapshot, decisions Decisions, now time.Time) *Result {
	b := newBuilder(s, decisions, now)
	res := &Result{UnknownFields: s.UnknownFields}
	planned := map[string]bool{}
	for _, a := range s.Accounts {
		owned := b.tenants[a.ID]
		switch {
		case slices.ContainsFunc(owned, func(t model.Tenant) bool { return t.Entitlement != nil }):
			res.Done++
			continue
		case len(owned) == 0 && len(b.licenses[a.ID]) == 0 && len(b.problems[a.ID]) == 0:
			res.Empty++
			continue
		case len(owned) == 0 && a.HasBeenMember && !b.hasPaid(a.ID) && len(b.problems[a.ID]) == 0:
			// A tenant of its own would hide the one it was invited to.
			res.Staff = append(res.Staff, a.Email)
			continue
		}
		res.Plans = append(res.Plans, b.plan(a))
		planned[a.ID] = true
	}
	slices.SortFunc(res.Plans, func(x, y Plan) int { return cmp.Compare(x.Email, y.Email) })
	for _, p := range b.all {
		if !planned[p.AccountID] {
			res.Problems = append(res.Problems, p)
		}
	}
	return res
}

// BuildAccount plans one account as if it were still on the old system.
func BuildAccount(s *Snapshot, decisions Decisions, now time.Time) (*Plan, error) {
	if len(s.Accounts) != 1 {
		return nil, fmt.Errorf("%d accounts read, want 1", len(s.Accounts))
	}
	p := newBuilder(s, decisions, now).plan(s.Accounts[0])
	return &p, nil
}

type builder struct {
	now       time.Time
	decisions Decisions

	licenses  map[string][]model.License // by account
	devices   map[string][]model.Device  // by account
	tenants   map[string][]model.Tenant  // by account
	companies map[string][]model.Company // by tenant, as the rest
	branches  map[string][]model.Branch
	bindings  map[string][]model.BranchDevice // active only
	bills     map[string][]model.Bill
	members   map[string][]model.TenantMember
	emails    map[string]string    // by account
	users     map[string][]string  // accounts by machine id
	problems  map[string][]Problem // by account
	all       []Problem
}

func newBuilder(s *Snapshot, decisions Decisions, now time.Time) *builder {
	b := &builder{
		now: now, decisions: decisions,
		licenses:  group(s.Licenses, func(l model.License) string { return l.AccountID }),
		devices:   group(s.Devices, func(d model.Device) string { return d.AccountID }),
		tenants:   group(s.Tenants, func(t model.Tenant) string { return t.AccountID }),
		companies: group(s.Companies, func(c model.Company) string { return c.TenantID }),
		branches:  group(s.Branches, func(b model.Branch) string { return b.TenantID }),
		bills:     group(s.Bills, func(b model.Bill) string { return b.TenantID }),
		members:   group(s.Members, func(m model.TenantMember) string { return m.TenantID }),
		bindings:  map[string][]model.BranchDevice{}, emails: map[string]string{}, users: map[string][]string{}, problems: map[string][]Problem{},
	}
	for _, list := range b.tenants {
		slices.SortFunc(list, func(x, y model.Tenant) int { return cmp.Or(x.CreatedAt.Compare(y.CreatedAt), cmp.Compare(x.ID, y.ID)) })
	}
	for _, list := range b.branches {
		slices.SortFunc(list, func(x, y model.Branch) int { return cmp.Or(x.CreatedAt.Compare(y.CreatedAt), cmp.Compare(x.ID, y.ID)) })
	}
	for _, list := range b.bills {
		slices.SortFunc(list, func(x, y model.Bill) int { return cmp.Or(x.CreatedAt.Compare(y.CreatedAt), cmp.Compare(x.ID, y.ID)) })
	}
	for _, a := range s.Accounts {
		b.emails[a.ID] = a.Email
	}
	b.check(s)
	return b
}

func group[T any](all []T, key func(T) string) map[string][]T {
	out := map[string][]T{}
	for _, v := range all {
		out[key(v)] = append(out[key(v)], v)
	}
	return out
}

// check finds documents that belong to nobody or have values the code does not
// know, and fills bindings and users on the way.
func (b *builder) check(s *Snapshot) {
	owner := map[string]string{} // account by tenant
	for _, t := range s.Tenants {
		owner[t.ID] = t.AccountID
	}
	licenses := map[string]model.License{}
	for _, l := range s.Licenses {
		licenses[l.ID] = l
	}
	branches := map[string]model.Branch{}
	for _, br := range s.Branches {
		branches[br.ID] = br
	}
	add := func(p Problem) {
		if p.AccountID == "" {
			p.AccountID = owner[p.TenantID]
		}
		b.problems[p.AccountID] = append(b.problems[p.AccountID], p)
		b.all = append(b.all, p)
	}
	for _, p := range s.Problems {
		if p.Collection == "tenants" {
			p.TenantID = p.ID
		}
		if p.Collection == "accounts" {
			p.AccountID = p.ID
		}
		add(p)
	}
	bad := func(ok bool, coll, id, account, tenant, format string, a ...any) {
		if !ok {
			add(Problem{Collection: coll, ID: id, Text: fmt.Sprintf(format, a...), AccountID: account, TenantID: tenant})
		}
	}
	account := func(coll, id, account string) {
		_, ok := b.emails[account]
		bad(ok, coll, id, account, "", "belongs to account %q, which does not exist", account)
	}
	tenant := func(coll, id, tenantID string) {
		_, ok := owner[tenantID]
		bad(ok, coll, id, "", tenantID, "belongs to tenant %q, which does not exist", tenantID)
	}
	for _, l := range s.Licenses {
		account("licenses", l.ID, l.AccountID)
		bad(l.Type == model.LicensePaid || l.Type == model.LicenseTrial, "licenses", l.ID, l.AccountID, "", "unknown type %q", l.Type)
		bad(slices.Contains([]model.LicenseStatus{model.LicenseActive, model.LicenseSuspended, model.LicenseExpired}, l.Status),
			"licenses", l.ID, l.AccountID, "", "unknown status %q", l.Status)
		bad(l.Type != model.LicenseTrial || l.ExpiresAt != nil, "licenses", l.ID, l.AccountID, "", "a trial without an end date")
		if !model.IsLegacyModuleList(l.Modules) {
			_, err := model.NormalizeModules(l.Modules)
			bad(err == nil, "licenses", l.ID, l.AccountID, "", "%v", err)
		}
	}
	for _, d := range s.Devices {
		account("devices", d.ID, d.AccountID)
		bad(d.Status == model.DeviceActive || d.Status == model.DeviceReleased, "devices", d.ID, d.AccountID, "", "unknown status %q", d.Status)
		if d.Status != model.DeviceActive {
			continue
		}
		bad(d.MachineID != "", "devices", d.ID, d.AccountID, "", "a PC without a machine id")
		l, ok := licenses[d.LicenseID]
		bad(ok && l.AccountID == d.AccountID, "devices", d.ID, d.AccountID, "", "its license %q is not one of this account", d.LicenseID)
		b.uses(d.MachineID, d.AccountID)
	}
	for _, t := range s.Tenants {
		account("tenants", t.ID, t.AccountID)
		bad(t.Status == model.TenantActive || t.Status == model.TenantSuspended, "tenants", t.ID, t.AccountID, "", "unknown status %q", t.Status)
	}
	for _, c := range s.Companies {
		tenant("companies", c.ID, c.TenantID)
	}
	for _, br := range s.Branches {
		tenant("branches", br.ID, br.TenantID)
		bad(br.Status == model.BranchActive || br.Status == model.BranchDeactivated, "branches", br.ID, "", br.TenantID, "unknown status %q", br.Status)
	}
	for _, d := range s.BranchDevices {
		if d.FromLicense && owner[d.TenantID] == "" {
			// From a migration that stopped before it created the tenant.
			if d.Status == model.DeviceActive {
				b.bindings[d.TenantID] = append(b.bindings[d.TenantID], d)
			}
			continue
		}
		tenant("branch_devices", d.ID, d.TenantID)
		bad(d.Status == model.DeviceActive || d.Status == model.DeviceReleased, "branch_devices", d.ID, "", d.TenantID, "unknown status %q", d.Status)
		if d.Status != model.DeviceActive {
			continue
		}
		if d.BranchID != "" {
			br, ok := branches[d.BranchID]
			bad(ok && br.TenantID == d.TenantID, "branch_devices", d.ID, "", d.TenantID, "its branch %q is not one of this tenant", d.BranchID)
		}
		bad(d.MachineID != "", "branch_devices", d.ID, "", d.TenantID, "a PC without a machine id")
		b.bindings[d.TenantID] = append(b.bindings[d.TenantID], d)
		b.uses(d.MachineID, owner[d.TenantID])
	}
	for _, bl := range s.Bills {
		tenant("bills", bl.ID, bl.TenantID)
		bad(bl.Status == model.BillPaid || bl.Status == model.BillVoid, "bills", bl.ID, "", bl.TenantID, "unknown status %q", bl.Status)
		bad(bl.Amount > 0 && bl.EndsAt.After(bl.StartsAt), "bills", bl.ID, "", bl.TenantID, "amount %d for %s to %s", bl.Amount, day(bl.StartsAt), day(bl.EndsAt))
	}
	for _, m := range s.Members {
		if _, ok := owner[m.TenantID]; !ok && m.Role == model.RoleOwner && strings.HasPrefix(m.TenantID, newTenantPrefix) {
			continue // as for branch_devices
		}
		tenant("tenant_members", m.ID, m.TenantID)
	}
}

func (b *builder) uses(machineID, accountID string) {
	if machineID != "" && !slices.Contains(b.users[machineID], accountID) {
		b.users[machineID] = append(b.users[machineID], accountID)
	}
}

func (b *builder) usable(l model.License) bool {
	return l.Status == model.LicenseActive && (l.ExpiresAt == nil || b.now.Before(*l.ExpiresAt))
}

func (b *builder) hasPaid(accountID string) bool {
	return slices.ContainsFunc(b.licenses[accountID], func(l model.License) bool { return l.Type == model.LicensePaid })
}

func (b *builder) plan(a model.Account) Plan {
	d := b.decisions[a.ID]
	p := Plan{AccountID: a.ID, Email: a.Email, Client: strings.TrimSpace(a.FirstName + " " + a.LastName)}
	for _, pr := range b.problems[a.ID] {
		p.block(NeedUnderstanding, "%s %s: %s", pr.Collection, pr.ID, pr.Text)
	}
	if d.Skip {
		p.block(NeedSkip, "you decided to leave this client on the old system")
	}
	t := b.chooseTenant(&p, d)
	b.license(&p, d)
	b.cloud(&p, t)
	b.place(&p, d, t)
	b.notes(&p, t)
	return p
}

// chooseTenant fills in which tenant gets everything. nil = a new one.
func (b *builder) chooseTenant(p *Plan, d Decision) *model.Tenant {
	owned := b.tenants[p.AccountID]
	if len(owned) == 0 {
		p.TenantID, p.NewTenant = newTenantID(p.AccountID), true
		return nil
	}
	t := &owned[0]
	if len(owned) > 1 {
		i := slices.IndexFunc(owned, func(t model.Tenant) bool { return t.ID == d.Tenant })
		if i < 0 {
			var names []string
			for _, o := range owned {
				names = append(names, fmt.Sprintf("%s %q: %d branches, %d PCs linked, %d bills", o.ID, o.Name, len(b.branches[o.ID]), len(b.bindings[o.ID]), len(b.bills[o.ID])))
			}
			p.block(NeedTenant, "owns %d tenants: %s", len(owned), strings.Join(names, "; "))
		} else {
			t = &owned[i]
		}
		// The licenses belong to the account, so one tenant gets everything. PCs
		// of the others would find their account on the new system and no slot.
		for _, o := range owned {
			if i >= 0 && o.ID != t.ID && (len(b.bindings[o.ID]) > 0 || billing.Derive(b.bills[o.ID], b.now).State != billing.StateNone) {
				p.block(NeedTenant, "%s %q still has PCs or bills; delete or empty it in the admin panel first", o.ID, o.Name)
			}
		}
	}
	p.TenantID, p.TenantName, p.HasCentralDB = t.ID, t.Name, t.DBName != ""
	if t.Status == model.TenantSuspended && !d.KeepSuspended {
		p.block(NeedSuspended, "tenant %q is suspended; today that stops only cloud, afterwards it stops the PCs too", t.Name)
	}
	return t
}

// license decides what the licenses are worth.
func (b *builder) license(p *Plan, d Decision) {
	var paid, trial, stopped, held []model.License
	for _, l := range b.licenses[p.AccountID] {
		switch {
		case !b.usable(l) && l.Type == model.LicensePaid:
			stopped = append(stopped, l)
		case b.usable(l) && l.Type == model.LicensePaid:
			paid = append(paid, l)
		case l.Status != model.LicenseActive && l.ExpiresAt != nil && b.now.Before(*l.ExpiresAt):
			held = append(held, l) // a trial that somebody stopped before its end
		case l.ExpiresAt != nil: // running or over
			trial = append(trial, l)
		}
	}
	p.PaidLicenses = len(paid)
	for _, l := range slices.Concat(stopped, held) {
		if len(paid) > 0 {
			p.note(NoteStopped, "%s is %s; the client's other licenses are used and this one is not", l.Key, b.stoppedText(l))
		}
	}

	from := paid
	switch {
	case d.TreatAs == KindPaid:
		p.Kind = KindPaid
		if len(paid) == 0 {
			from = slices.Concat(stopped, trial, held)
		}
	case d.TreatAs == KindTrial:
		p.Kind = KindTrial
		from = slices.Concat(paid, stopped, trial, held)
	case d.TreatAs != "":
		p.block(NeedUnderstanding, `treat_as must be "paid" or "trial", not %q`, d.TreatAs)
	case len(paid) > 0:
		p.Kind = KindPaid
		dated := paid
		if slices.ContainsFunc(paid, func(l model.License) bool { return l.ExpiresAt == nil }) {
			dated = nil // one of them never ends, so the client stays paid anyway
		}
		for _, l := range dated {
			p.block(NeedEndDate, "paid license %s stops on %s; the new system has no paid license with an end", l.Key, day(*l.ExpiresAt))
		}
	case len(stopped) > 0:
		p.Kind, from = KindPaid, stopped
		for _, l := range stopped {
			p.block(NeedStopped, "paid license %s is %s, and there is no other", l.Key, b.stoppedText(l))
		}
	case len(held) > 0 && !slices.ContainsFunc(trial, b.usable):
		p.Kind, from = KindTrial, slices.Concat(trial, held)
		for _, l := range held {
			p.block(NeedStopped, "trial license %s is %s, and there is no other", l.Key, b.stoppedText(l))
		}
	case len(trial) > 0:
		p.Kind, from = KindTrial, trial
	default:
		p.Kind = KindPaid
		p.block(NeedNoLicense, "tenant %q has no license at all", p.TenantName)
	}

	if p.Kind == KindTrial {
		end := time.Time{}
		for _, l := range from {
			// The end of a license that was stopped earlier would start it again.
			stoppedEarly := !b.usable(l) && l.ExpiresAt != nil && b.now.Before(*l.ExpiresAt)
			if l.ExpiresAt != nil && !stoppedEarly && l.ExpiresAt.After(end) {
				end = *l.ExpiresAt
			}
		}
		if end.IsZero() {
			end = b.now.Truncate(24 * time.Hour) // decided by hand: it ends today
			p.TrialEndsToday = true
		}
		p.TrialEndsAt = &end
	}
	p.Modules = modules(from)
	for _, l := range from {
		if l.UpdatesUntil == nil {
			p.UnlimitedUpdates = true
		} else if l.UpdatesUntil.After(p.LatestUpdates) {
			p.LatestUpdates = *l.UpdatesUntil
		}
		if l.Seats > 1 && slices.Contains(l.Modules, model.ModuleAribLink) {
			p.note(NoteAribLink, "%s allows %d AribLink terminals; every branch gets 1", l.Key, l.Seats)
		}
	}
	switch {
	case p.Kind == KindTrial && b.now.After(*p.TrialEndsAt):
		p.note(NoteTrial, "trial ended %s; stays ended", day(*p.TrialEndsAt))
	case p.Kind == KindTrial:
		p.note(NoteTrial, "trial runs until %s; unchanged", day(*p.TrialEndsAt))
	case p.UnlimitedUpdates:
		p.note(NoteUnlimited, "unlimited updates today; becomes %s", day(p.UpdatesUntil(b.now)))
	}
}

func (b *builder) stoppedText(l model.License) string {
	if l.Status == model.LicenseActive {
		return "expired on " + day(*l.ExpiresAt)
	}
	return string(l.Status)
}

// modules is everything any of the licenses includes. AribLink is sold as slots
// now, and a list from before the catalogue means every module.
func modules(from []model.License) []string {
	var all []string
	for _, l := range from {
		if model.IsLegacyModuleList(l.Modules) {
			all = append(all, model.AllModules...)
		} else {
			all = append(all, l.Modules...)
		}
	}
	if len(from) == 0 {
		all = model.AllModules
	}
	all = slices.DeleteFunc(slices.Clone(all), func(m string) bool {
		_, known := model.ModuleByCode(m)
		return m == model.ModuleAribLink || !known // unknown ones are reported by check
	})
	out, _ := model.NormalizeModules(all)
	return out
}

// yearly is the shortest bill that counts as a year. The old system stores only
// two dates, so the interval is a guess that decides nothing but the wording and
// the price of a branch added in the middle of the period.
const yearly = 330 * 24 * time.Hour

// cloud carries the cloud subscription over: it ends when the last paid bill
// ends, which is what billing.Derive uses today.
func (b *builder) cloud(p *Plan, t *model.Tenant) {
	if t == nil {
		return
	}
	p.Bills = b.bills[t.ID]
	var last *model.Bill
	for i, bl := range p.Bills {
		if bl.Status == model.BillPaid && (last == nil || bl.EndsAt.After(last.EndsAt)) {
			last = &p.Bills[i]
		}
	}
	if last != nil {
		p.Cloud = &model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: last.EndsAt}
		if last.EndsAt.Sub(last.StartsAt) >= yearly {
			p.Cloud.Interval = model.CloudYearly
		}
	}
	// The answer must be the same as today, whatever the two functions do.
	before := billing.Derive(p.Bills, b.now)
	after := billing.Summarize(&model.Tenant{Entitlement: &model.Entitlement{Cloud: p.Cloud}}, nil, b.now)
	if before != after {
		p.block(NeedUnderstanding, "cloud would change from %+v to %+v", before, after)
	}
	switch {
	case p.Cloud != nil:
		active := 0
		for _, bl := range p.Bills {
			if bl.Status == model.BillPaid && bl.EndsAt.After(b.now) {
				active++
			}
		}
		p.note(NoteCloud, "%s, %s until %s, sync stops %s; %d of %d bills still running", before.State, p.Cloud.Interval, day(p.Cloud.PaidUntil), day(before.GraceUntil), active, len(p.Bills))
	case p.HasCentralDB:
		p.note(NoteCloud, "has a central database but no paid bill, so sync is off today and stays off")
	}
}

// place gives every PC in use a slot.
func (b *builder) place(p *Plan, d Decision, t *model.Tenant) {
	var branches []model.Branch
	var bindings []model.BranchDevice
	if t != nil {
		branches, bindings = b.branches[t.ID], b.bindings[t.ID]
	} else {
		bindings = b.bindings[p.TenantID]
	}
	licensed, refused := b.licensedPCs(p)

	has := map[string]bool{}
	for _, bd := range bindings {
		if _, ok := licensed[bd.MachineID]; bd.FromLicense && !ok {
			continue // our own copy of a device that was released since
		}
		if bd.FromLicense && d.Place[bd.MachineID] != "" && d.Place[bd.MachineID] != bd.BranchID {
			continue // placed somewhere else now
		}
		if bd.FromLicense && bd.BranchID == "" && len(branches) > 0 {
			continue // waited for a branch, and there is one now
		}
		if has[bd.MachineID] {
			p.note(NoteTwoBranches, "PC %s is linked to two branches; it keeps both slots", pcName(bd.MachineName, bd.MachineID))
		}
		has[bd.MachineID] = true
		p.PCs = append(p.PCs, PC{MachineID: bd.MachineID, MachineName: bd.MachineName, OS: bd.OS, BranchID: bd.BranchID, BindingID: bd.ID, BoundAt: bd.BoundAt, LastSeenAt: bd.LastSeenAt})
	}
	var open []model.Branch
	for _, br := range branches {
		if br.Status == model.BranchActive {
			open = append(open, br)
		}
	}
	for _, machine := range slices.Sorted(maps.Keys(licensed)) {
		if has[machine] {
			continue
		}
		dev := licensed[machine]
		pc := PC{MachineID: machine, MachineName: dev.MachineName, OS: dev.OS, BoundAt: dev.BoundAt, LastSeenAt: dev.LastSeenAt}
		chosen := d.Place[machine]
		switch {
		case len(branches) == 0:
		case slices.ContainsFunc(branches, func(br model.Branch) bool { return br.ID == chosen }):
			pc.BranchID = chosen
		case len(open) == 1:
			pc.BranchID = open[0].ID
		case len(open) > 1:
			p.block(NeedPlace, "PC %s, machine id %s, last seen %s: which branch?", pcName(dev.MachineName, machine), machine, day(dev.LastSeenAt))
		}
		p.PCs = append(p.PCs, pc)
	}
	slices.SortFunc(p.PCs, func(x, y PC) int {
		return cmp.Or(cmp.Compare(x.MachineID, y.MachineID), cmp.Compare(x.BranchID, y.BranchID))
	})
	for _, r := range refused {
		if !has[r.MachineID] {
			p.note(NoteStopped, "PC %s has a license that stopped, and no other is free; it is refused today and gets no slot", pcName(r.MachineName, r.MachineID))
		}
	}

	count := map[string]int{}
	for _, pc := range p.PCs {
		count[pc.BranchID]++
	}
	slots := func(key string, inUse int) int {
		n := max(1, inUse)
		if want, ok := d.PCSlots[key]; ok {
			if want < n {
				p.block(NeedUnderstanding, "pc_slots for %s is %d, but %d PCs are in use", key, want, inUse)
			}
			n = max(n, want)
		}
		return n
	}
	if len(branches) == 0 {
		p.PendingSlots = slots("pending", count[""])
		return
	}
	if len(b.companies[t.ID]) == 0 {
		p.block(NeedBranch, "has branches but no company")
	}
	if len(open) == 0 {
		p.block(NeedBranch, "every branch is switched off; switch one on first")
	}
	for _, br := range branches {
		p.Branches = append(p.Branches, BranchPlan{ID: br.ID, Name: br.Name, Slots: slots(br.ID, count[br.ID]), SeatsBefore: br.Seats})
	}
}

// licensedPCs splits the account's active PCs into those that keep a slot, and
// those whose license stopped while no other is free: they are refused today.
func (b *builder) licensedPCs(p *Plan) (works map[string]model.Device, refused []model.Device) {
	works = map[string]model.Device{}
	usable := map[string]bool{} // license id -> usable; removed once a PC has it
	for _, l := range b.licenses[p.AccountID] {
		if b.usable(l) {
			usable[l.ID] = true
		}
	}
	none := len(usable) == 0
	free := maps.Clone(usable)
	devices := slices.Clone(b.devices[p.AccountID])
	slices.SortFunc(devices, func(x, y model.Device) int { // last seen first
		return cmp.Or(y.LastSeenAt.Compare(x.LastSeenAt), cmp.Compare(x.ID, y.ID))
	})
	var rest []model.Device
	for _, d := range devices {
		switch _, seen := works[d.MachineID]; {
		case d.Status != model.DeviceActive || d.MachineID == "":
		case !usable[d.LicenseID]:
			rest = append(rest, d)
		default:
			delete(free, d.LicenseID)
			if !seen {
				works[d.MachineID] = d
			}
		}
	}
	spare := len(free)
	for _, d := range rest {
		if _, seen := works[d.MachineID]; seen {
			continue
		}
		// With no usable license at all the client is moved as a whole: an ended
		// trial keeps its PCs, which open read-only. Otherwise a PC still counts if
		// it could sign in again onto a license that nobody uses.
		if none || spare > 0 {
			works[d.MachineID] = d
			spare--
			continue
		}
		if !slices.ContainsFunc(refused, func(r model.Device) bool { return r.MachineID == d.MachineID }) {
			refused = append(refused, d)
		}
	}
	return works, refused
}

func (b *builder) notes(p *Plan, t *model.Tenant) {
	if p.Kind == KindPaid && p.PaidLicenses > 0 && p.PaidLicenses != len(p.machines()) {
		p.note(NoteCount, "%d paid licenses, %d PCs in use", p.PaidLicenses, len(p.machines()))
	}
	if p.PendingSlots > 0 {
		what := "no branch yet"
		if p.NewTenant {
			what = "no tenant yet; one is created"
		}
		p.note(NotePending, "%s; %s for the first branch", what, plural(p.PendingSlots, "PC slot"))
	}
	for _, m := range p.machines() {
		if users := b.users[m]; len(users) > 1 {
			var others []string
			for _, u := range users {
				if u != p.AccountID {
					others = append(others, cmp.Or(b.emails[u], u))
				}
			}
			slices.Sort(others)
			p.note(NoteSharedPC, "machine id %s is also used by %s", m, strings.Join(others, ", "))
		}
	}
	if t == nil {
		return
	}
	for _, m := range b.members[t.ID] {
		if m.Role != model.RoleOwner {
			p.Members = append(p.Members, Member{Email: cmp.Or(b.emails[m.AccountID], m.AccountID), Pending: m.AcceptedAt == nil})
		}
	}
	slices.SortFunc(p.Members, func(x, y Member) int { return cmp.Compare(x.Email, y.Email) })
	if len(p.Members) > 0 {
		var who []string
		for _, m := range p.Members {
			if m.Pending {
				m.Email += " (has not signed in yet)"
			}
			who = append(who, m.Email)
		}
		p.note(NoteMembers, "%s: nothing changes for them", strings.Join(who, ", "))
	}
}

func (p *Plan) machines() []string {
	var out []string
	for _, pc := range p.PCs {
		if !slices.Contains(out, pc.MachineID) {
			out = append(out, pc.MachineID)
		}
	}
	return out
}

const newTenantPrefix = "tnt_MIG"

// newTenantID is the id of the tenant created for an account that has none. It
// follows from the account, so a second run finds what the first one started.
func newTenantID(accountID string) string {
	sum := sha256.Sum256([]byte("migrate:" + accountID))
	return newTenantPrefix + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:14])
}

func pcName(name, machineID string) string {
	if name == "" {
		return machineID
	}
	return fmt.Sprintf("%q", name)
}

func day(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format("2 Jan 2006")
}
