package migrate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var now = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

func in(days int) *time.Time { t := now.AddDate(0, 0, days); return &t }

// world builds snapshots by hand. Every account is a client with a name.
type world struct{ Snapshot }

func (w *world) account(id string) string {
	w.Accounts = append(w.Accounts, model.Account{ID: id, Email: id + "@shop.test", FirstName: "Client", LastName: id})
	return id
}

func (w *world) license(account string, edit ...func(*model.License)) string {
	l := model.License{ID: fmt.Sprintf("lic_%d", len(w.Licenses)), AccountID: account, Type: model.LicensePaid, Status: model.LicenseActive,
		Modules: []string{"bills", "users", "customers"}, UpdatesUntil: in(100)}
	l.Key = "ARIB-" + l.ID
	for _, e := range edit {
		e(&l)
	}
	w.Licenses = append(w.Licenses, l)
	return l.ID
}

func trial(days int) func(*model.License) {
	return func(l *model.License) {
		l.Type, l.ExpiresAt, l.UpdatesUntil, l.Modules = model.LicenseTrial, in(days), in(days), model.AllModules
	}
}

func (w *world) device(account, license, machine string) {
	w.Devices = append(w.Devices, model.Device{ID: fmt.Sprintf("dev_%d", len(w.Devices)), AccountID: account, LicenseID: license, MachineID: machine,
		MachineName: "PC " + machine, Status: model.DeviceActive, LastSeenAt: now})
}

func (w *world) tenant(account string, branches ...string) string {
	id := fmt.Sprintf("tnt_%d", len(w.Tenants))
	w.Tenants = append(w.Tenants, model.Tenant{ID: id, AccountID: account, Name: "Shop " + account, Status: model.TenantActive, CreatedAt: now.Add(time.Duration(len(w.Tenants)))})
	if len(branches) > 0 {
		w.Companies = append(w.Companies, model.Company{ID: "cmp_" + id, TenantID: id})
	}
	for _, b := range branches {
		w.Branches = append(w.Branches, model.Branch{ID: b, TenantID: id, Name: "Branch " + b, Seats: 5, Status: model.BranchActive})
	}
	return id
}

func (w *world) bind(tenant, branch, machine string) {
	w.BranchDevices = append(w.BranchDevices, model.BranchDevice{ID: fmt.Sprintf("bdv_%d", len(w.BranchDevices)), TenantID: tenant, BranchID: branch, MachineID: machine, Status: model.DeviceActive})
}

func (w *world) bill(tenant string, from, to int, status model.BillStatus) {
	w.Bills = append(w.Bills, model.Bill{ID: fmt.Sprintf("bil_%d", len(w.Bills)), TenantID: tenant, Amount: 5000, Currency: "EGP", StartsAt: *in(from), EndsAt: *in(to), Status: status})
}

func (w *world) one(t *testing.T, d Decisions) Plan {
	t.Helper()
	res := Build(&w.Snapshot, d, now)
	if len(res.Plans) != 1 {
		t.Fatalf("%d plans, want 1: %+v", len(res.Plans), res)
	}
	return res.Plans[0]
}

func codes(issues []Issue) (out []IssueCode) {
	for _, i := range issues {
		if !slices.Contains(out, i.Code) {
			out = append(out, i.Code)
		}
	}
	return out
}

func (p *Plan) slotsOf(branch string) int {
	for _, b := range p.Branches {
		if b.ID == branch {
			return b.Slots
		}
	}
	return -1
}

func (p *Plan) branchOf(machine string) string {
	for _, pc := range p.PCs {
		if pc.MachineID == machine {
			return pc.BranchID
		}
	}
	return "missing"
}

func TestPlan_OneBranch(t *testing.T) {
	var w world
	a := w.account("a")
	w.device(a, w.license(a), "m1")
	w.device(a, w.license(a, func(l *model.License) {
		l.Modules = []string{"bills", "users", "inventory", "ariblink"}
		l.UpdatesUntil = in(500)
	}), "m2")
	w.device(a, w.license(a), "m3")
	tn := w.tenant(a, "b1")
	w.bind(tn, "b1", "m1") // linked for cloud too: still one PC
	p := w.one(t, nil)
	if p.Blocked() || p.TenantID != tn || p.NewTenant || p.Kind != KindPaid || p.PendingSlots != 0 {
		t.Fatalf("%+v", p)
	}
	if p.slotsOf("b1") != 3 || len(p.PCs) != 3 || p.branchOf("m2") != "b1" {
		t.Errorf("branches %+v, PCs %+v", p.Branches, p.PCs)
	}
	e := p.Entitlement(now)
	if want := []string{"bills", "customers", "inventory", "users"}; !slices.Equal(e.Modules, want) {
		t.Errorf("modules %v, want the union %v without AribLink", e.Modules, want)
	}
	if !e.UpdatesUntil.Equal(*in(500)) || e.TrialEndsAt != nil || e.Cloud != nil || e.PendingBranch != nil {
		t.Errorf("entitlement %+v", e)
	}
}

func TestPlan_UpdatesAndModules(t *testing.T) {
	var w world
	a := w.account("a")
	w.license(a, func(l *model.License) { l.UpdatesUntil = nil; l.Modules = nil }) // from before the catalogue
	w.license(a)
	p := w.one(t, nil)
	if got := p.UpdatesUntil(now); !got.Equal(now.AddDate(1, 0, 0)) {
		t.Errorf("updates until %v, want 12 months", got)
	}
	if !slices.Contains(codes(p.Notes), NoteUnlimited) || !slices.Contains(codes(p.Notes), NoteCount) {
		t.Errorf("notes %v", p.Notes)
	}
	if !slices.Contains(p.Modules, "accounting.banks") || slices.Contains(p.Modules, "ariblink") {
		t.Errorf("modules %v, want all but AribLink", p.Modules)
	}
	// No PC in use: still one slot, and a tenant for it.
	if !p.NewTenant || p.PendingSlots != 1 || !strings.HasPrefix(p.TenantID, "tnt_") || p.Entitlement(now).PendingBranch.AribLinkSlots != 1 {
		t.Errorf("%+v", p)
	}
}

func TestPlan_PlaceByHand(t *testing.T) {
	var w world
	a := w.account("a")
	for _, m := range []string{"m1", "m2", "m3"} {
		w.device(a, w.license(a), m)
	}
	tn := w.tenant(a, "b1", "b2")
	w.bind(tn, "b2", "m1")
	p := w.one(t, nil)
	if !slices.Equal(codes(p.Blockers), []IssueCode{NeedPlace}) || len(p.Blockers) != 2 || p.branchOf("m1") != "b2" {
		t.Fatalf("blockers %+v, PCs %+v", p.Blockers, p.PCs)
	}
	p = w.one(t, Decisions{a: {Place: map[string]string{"m2": "b1", "m3": "b2"}, PCSlots: map[string]int{"b1": 4}}})
	if p.Blocked() || p.slotsOf("b1") != 4 || p.slotsOf("b2") != 2 {
		t.Errorf("after deciding: %+v", p)
	}
	// Slots never go below the PCs in use.
	if p = w.one(t, Decisions{a: {Place: map[string]string{"m2": "b1", "m3": "b2"}, PCSlots: map[string]int{"b2": 1}}}); !p.Blocked() || p.slotsOf("b2") != 2 {
		t.Errorf("fewer slots than PCs: %+v", p)
	}
	// A branch that is switched off is no choice.
	w.Branches[1].Status = model.BranchDeactivated
	if p = w.one(t, nil); p.Blocked() || p.branchOf("m2") != "b1" || p.branchOf("m1") != "b2" {
		t.Errorf("one open branch: %+v", p)
	}
}

func TestPlan_LicensesThatStopped(t *testing.T) {
	expired := func(l *model.License) { l.ExpiresAt = in(-5) }
	suspended := func(l *model.License) { l.Status = model.LicenseSuspended }
	dated := func(l *model.License) { l.ExpiresAt = in(60) }
	heldTrial := func(days int) func(*model.License) {
		return func(l *model.License) { trial(days)(l); suspended(l) }
	}
	midnight := now.Truncate(24 * time.Hour)
	for _, tc := range []struct {
		name     string
		licenses []func(*model.License)
		decision Decision
		blockers []IssueCode
		kind     Kind
		ends     *time.Time
	}{
		{"suspended trial", []func(*model.License){heldTrial(5)}, Decision{}, []IssueCode{NeedStopped}, KindTrial, &midnight},
		{"suspended trial, kept read-only", []func(*model.License){heldTrial(5)}, Decision{TreatAs: KindTrial}, nil, KindTrial, &midnight},
		{"suspended trial, over anyway", []func(*model.License){heldTrial(-5)}, Decision{}, nil, KindTrial, in(-5)},
		{"suspended trial, then paid", []func(*model.License){heldTrial(5), func(*model.License) {}}, Decision{}, nil, KindPaid, nil},
		{"suspended paid license with time left, read-only", []func(*model.License){func(l *model.License) { suspended(l); l.ExpiresAt = in(60) }}, Decision{TreatAs: KindTrial}, nil, KindTrial, &midnight},
		{"running trial", []func(*model.License){trial(3)}, Decision{}, nil, KindTrial, in(3)},
		{"ended trial", []func(*model.License){trial(-40)}, Decision{}, nil, KindTrial, in(-40)},
		{"trial, then paid", []func(*model.License){trial(-40), func(*model.License) {}}, Decision{}, nil, KindPaid, nil},
		{"suspended", []func(*model.License){suspended}, Decision{}, []IssueCode{NeedStopped}, KindPaid, nil},
		{"expired paid", []func(*model.License){expired}, Decision{}, []IssueCode{NeedStopped}, KindPaid, nil},
		{"expired paid, decided", []func(*model.License){expired}, Decision{TreatAs: KindTrial}, nil, KindTrial, in(-5)},
		{"paid with an end", []func(*model.License){dated}, Decision{}, []IssueCode{NeedEndDate}, KindPaid, nil},
		{"paid with an end, for good", []func(*model.License){dated}, Decision{TreatAs: KindPaid}, nil, KindPaid, nil},
		{"paid with an end, kept", []func(*model.License){dated}, Decision{TreatAs: KindTrial}, nil, KindTrial, in(60)},
		{"one of them for good", []func(*model.License){dated, func(*model.License) {}}, Decision{}, nil, KindPaid, nil},
		{"left out", []func(*model.License){trial(3)}, Decision{Skip: true}, []IssueCode{NeedSkip}, KindTrial, in(3)},
		{"nonsense", []func(*model.License){trial(3)}, Decision{TreatAs: "x"}, []IssueCode{NeedUnderstanding}, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w world
			a := w.account("a")
			for i, l := range tc.licenses {
				w.device(a, w.license(a, l), fmt.Sprintf("m%d", i))
			}
			p := w.one(t, Decisions{a: tc.decision})
			if !slices.Equal(codes(p.Blockers), tc.blockers) || p.Kind != tc.kind || (p.TrialEndsAt == nil) != (tc.ends == nil) || (tc.ends != nil && !p.TrialEndsAt.Equal(*tc.ends)) {
				t.Errorf("kind %q until %v, blockers %+v", p.Kind, p.TrialEndsAt, p.Blockers)
			}
			if tc.kind == KindTrial && !p.Blocked() && !p.UpdatesUntil(now).Equal(*p.TrialEndsAt) && tc.decision.TreatAs == "" {
				t.Errorf("a trial has updates until %v", p.UpdatesUntil(now))
			}
		})
	}
}

// A PC whose license stopped is refused today. It keeps a slot only if it could
// sign in again on a license nobody uses.
func TestPlan_PCOfAStoppedLicense(t *testing.T) {
	var w world
	a := w.account("a")
	old := w.license(a, trial(-40))
	w.device(a, old, "m1") // the trial PC
	w.device(a, w.license(a), "m2")
	p := w.one(t, nil)
	if p.PendingSlots != 1 || p.branchOf("m1") != "missing" || !slices.Contains(codes(p.Notes), NoteStopped) {
		t.Errorf("no free license: %+v", p)
	}
	w.license(a) // now one is free
	if p = w.one(t, nil); p.PendingSlots != 2 || p.branchOf("m1") != "" {
		t.Errorf("a free license: %+v", p)
	}
}

func TestPlan_SeveralTenants(t *testing.T) {
	var w world
	a := w.account("a")
	w.device(a, w.license(a), "m1")
	t1, t2 := w.tenant(a, "b1"), w.tenant(a)
	if p := w.one(t, nil); !slices.Equal(codes(p.Blockers), []IssueCode{NeedTenant}) {
		t.Errorf("undecided: %+v", p.Blockers)
	}
	if p := w.one(t, Decisions{a: {Tenant: t1}}); p.Blocked() || p.TenantID != t1 {
		t.Errorf("decided: %+v", p)
	}
	w.bind(t1, "b1", "m1")
	if p := w.one(t, Decisions{a: {Tenant: t2}}); !slices.Contains(codes(p.Blockers), NeedTenant) {
		t.Errorf("the other tenant has a PC: %+v", p.Blockers)
	}
}

func TestPlan_TenantStates(t *testing.T) {
	var w world
	a := w.account("a")
	w.tenant(a, "b1")
	if p := w.one(t, nil); !slices.Equal(codes(p.Blockers), []IssueCode{NeedNoLicense}) {
		t.Errorf("no license: %+v", p.Blockers)
	}
	w.license(a)
	w.Tenants[0].Status = model.TenantSuspended
	if p := w.one(t, nil); !slices.Equal(codes(p.Blockers), []IssueCode{NeedSuspended}) {
		t.Errorf("suspended: %+v", p.Blockers)
	}
	if p := w.one(t, Decisions{a: {KeepSuspended: true}}); p.Blocked() {
		t.Errorf("suspended, accepted: %+v", p.Blockers)
	}
	w.Tenants[0].Status = model.TenantActive
	w.Branches[0].Status = model.BranchDeactivated
	if p := w.one(t, nil); !slices.Equal(codes(p.Blockers), []IssueCode{NeedBranch}) {
		t.Errorf("no open branch: %+v", p.Blockers)
	}
	w.Tenants[0].Entitlement = &model.Entitlement{}
	if res := Build(&w.Snapshot, nil, now); res.Done != 1 || len(res.Plans) != 0 {
		t.Errorf("already moved: %+v", res)
	}
}

func TestPlan_StaffAndSharedPCs(t *testing.T) {
	var w world
	a, staff, other := w.account("a"), w.account("staff"), w.account("other")
	w.account("empty")
	w.device(a, w.license(a), "m1")
	tn := w.tenant(a, "b1")
	w.Accounts[1].HasBeenMember = true
	w.license(staff, trial(-10))
	accepted := now
	w.Members = []model.TenantMember{{ID: "1", TenantID: tn, AccountID: a, Role: model.RoleOwner},
		{ID: "2", TenantID: tn, AccountID: staff, Role: model.RoleMember, AcceptedAt: &accepted}, {ID: "3", TenantID: tn, AccountID: "empty", Role: model.RoleMember}}
	w.device(other, w.license(other), "m1")
	res := Build(&w.Snapshot, nil, now)
	if len(res.Plans) != 2 || !slices.Equal(res.Staff, []string{"staff@shop.test"}) || res.Empty != 1 {
		t.Fatalf("%d plans, staff %v, empty %d", len(res.Plans), res.Staff, res.Empty)
	}
	p := res.Plans[0]
	if want := []Member{{"empty@shop.test", true}, {"staff@shop.test", false}}; !slices.Equal(p.Members, want) {
		t.Errorf("members %+v", p.Members)
	}
	if got := codes(p.Notes); !slices.Contains(got, NoteSharedPC) || !slices.Contains(got, NoteMembers) || !slices.Contains(codes(res.Plans[1].Notes), NoteSharedPC) {
		t.Errorf("notes %+v", p.Notes)
	}
}

// Cloud must not change by a single second: the same end, grace week and state
// at every moment, for any set of bills.
func TestPlan_CloudStaysTheSame(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bills [][3]int // from, to, paid
		want  model.CloudInterval
	}{
		{"never", nil, ""},
		{"only a void one", [][3]int{{0, 30, 0}}, ""},
		{"a month", [][3]int{{-10, 20, 1}}, model.CloudMonthly},
		{"a year", [][3]int{{-10, 355, 1}}, model.CloudYearly},
		{"long over", [][3]int{{-400, -370, 1}}, model.CloudMonthly},
		{"in the grace week", [][3]int{{-33, -3, 1}}, model.CloudMonthly},
		{"renewed early, a gap, and a longer one voided", [][3]int{{-300, -270, 1}, {-5, 25, 1}, {25, 390, 1}, {390, 800, 0}}, model.CloudYearly},
		{"entered out of order", [][3]int{{10, 40, 1}, {-20, 10, 1}}, model.CloudMonthly},
		{"starts later", [][3]int{{50, 80, 1}}, model.CloudMonthly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w world
			a := w.account("a")
			w.license(a)
			tn := w.tenant(a, "b1")
			for _, b := range tc.bills {
				w.bill(tn, b[0], b[1], map[int]model.BillStatus{0: model.BillVoid, 1: model.BillPaid}[b[2]])
			}
			p := w.one(t, nil)
			if (p.Cloud == nil) != (tc.want == "") || (p.Cloud != nil && p.Cloud.Interval != tc.want) || p.Blocked() {
				t.Fatalf("cloud %+v, blockers %v", p.Cloud, p.Blockers)
			}
			after := &model.Tenant{Entitlement: p.Entitlement(now)}
			for d := -500; d < 900; d++ {
				for _, off := range []time.Duration{-time.Second, 0, time.Second} {
					at := in(d).Add(off)
					if old, new := billing.Derive(w.Bills, at), billing.Summarize(after, nil, at); old != new {
						t.Fatalf("at %v: %+v, was %+v", at, new, old)
					}
				}
			}
		})
	}
}

func TestPlan_Fingerprint(t *testing.T) {
	var w world
	a := w.account("a")
	w.device(a, w.license(a), "m1")
	tn := w.tenant(a, "b1")
	before := w.one(t, nil)
	same := func(what string, want bool) {
		t.Helper()
		if p := w.one(t, nil); (p.Fingerprint() == before.Fingerprint()) != want {
			t.Errorf("%s: same plan = %v, want %v", what, !want, want)
		}
	}
	w.Devices[0].LastSeenAt = now.Add(time.Hour)
	w.Licenses[0].UpdatedAt = now
	w.Branches[0].Seats = 9
	w.bind(tn, "b1", "m1")
	same("a PC checked in and was linked", true)
	w.bill(tn, 0, 30, model.BillPaid)
	same("a bill", false)
	w.Bills = nil
	w.device(a, w.license(a), "m2")
	same("a new PC", false)
}

// A trial end that was only decided, and is therefore "today", must not make the
// plan differ from one day to the next.
func TestPlan_FingerprintLastsLongerThanADay(t *testing.T) {
	var w world
	a := w.account("a")
	w.tenant(a, "b1")
	d := Decisions{a: {TreatAs: KindTrial}}
	today, later := Build(&w.Snapshot, d, now).Plans[0], Build(&w.Snapshot, d, now.AddDate(0, 0, 3)).Plans[0]
	if today.Blocked() || today.Fingerprint() != later.Fingerprint() {
		t.Errorf("another plan three days later: %v %v", today.TrialEndsAt, later.TrialEndsAt)
	}
}

// --- against a database ---

func testStore(t *testing.T) (context.Context, *mongostore.Store, *mongo.Database) {
	t.Helper()
	uri := os.Getenv("TEST_MONGO_URI")
	if uri == "" {
		t.Skip("TEST_MONGO_URI not set; skipping Mongo integration tests")
	}
	ctx, name := context.Background(), fmt.Sprintf("arib_migrate_test_%d", time.Now().UnixNano())
	store, err := mongostore.Connect(ctx, uri, name)
	if err != nil {
		t.Fatal(err)
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.DropDatabase(ctx); _ = store.Close(ctx); _ = client.Disconnect(ctx) })
	return ctx, store, client.Database(name)
}

// dump is everything in the database: collections, indexes and documents.
func dump(t *testing.T, ctx context.Context, db *mongo.Database) string {
	t.Helper()
	names, err := db.ListCollectionNames(ctx, bson.D{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	var out strings.Builder
	for _, n := range names {
		fmt.Fprintln(&out, "#", n)
		for _, list := range []func() (*mongo.Cursor, error){
			func() (*mongo.Cursor, error) { return db.Collection(n).Indexes().List(ctx) },
			func() (*mongo.Cursor, error) {
				return db.Collection(n).Find(ctx, bson.D{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
			},
		} {
			cur, err := list()
			if err != nil {
				t.Fatal(err)
			}
			for cur.Next(ctx) {
				fmt.Fprintln(&out, cur.Current.String())
			}
		}
	}
	return out.String()
}

func TestDryRun_WritesNothingAndReportsWhatItCannotRead(t *testing.T) {
	ctx, store, db := testStore(t)
	var w world
	a, b := w.account("a"), w.account("b")
	w.device(a, w.license(a), "m1")
	w.bill(w.tenant(a, "b1"), -5, 25, model.BillPaid)
	w.device(b, w.license(b), "m2")
	insert(t, ctx, store, &w.Snapshot)
	for coll, doc := range map[string]bson.D{
		"licenses":       {{Key: "_id", Value: "lic_broken"}, {Key: "account_id", Value: b}, {Key: "expires_at", Value: "next year"}},
		"devices":        {{Key: "_id", Value: "dev_lost"}, {Key: "account_id", Value: "nobody"}, {Key: "status", Value: "active"}, {Key: "machine_id", Value: "m9"}},
		"bills":          {{Key: "_id", Value: "bil_odd"}, {Key: "tenant_id", Value: "tnt_gone"}, {Key: "status", Value: "refunded"}},
		"branch_devices": {{Key: "_id", Value: int64(7)}, {Key: "tenant_id", Value: "tnt_gone"}},
		"tenants":        {{Key: "_id", Value: "tnt_x"}, {Key: "account_id", Value: "nobody"}, {Key: "status", Value: "active"}, {Key: "colour", Value: "red"}},
	} {
		if _, err := db.Collection(coll).InsertOne(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}

	before := dump(t, ctx, db)
	snap, err := Read(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	res := Build(snap, nil, now)
	var report bytes.Buffer
	WriteReport(&report, res, db.Name(), now)
	if after := dump(t, ctx, db); after != before {
		t.Fatalf("the dry run changed the database:\n%s\nwas\n%s", after, before)
	}

	if len(res.Plans) != 2 || res.Plans[0].Blocked() || !slices.Equal(codes(res.Plans[1].Blockers), []IssueCode{NeedUnderstanding}) {
		t.Errorf("a is ready and b waits for its broken license: %+v", res.Plans)
	}
	for _, want := range []string{"lic_broken", "dev_lost", "bil_odd", "refunded", "tnt_x", "7", "field tenants.colour", "Client a, Shop a <a@shop.test>", "sync stops"} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("the report does not mention %q:\n%s", want, &report)
		}
	}
}

func insert(t *testing.T, ctx context.Context, st *mongostore.Store, s *Snapshot) {
	t.Helper()
	add := func(c *mongo.Collection, docs any) {
		t.Helper()
		raw, _ := json.Marshal(docs)
		if string(raw) == "null" {
			return
		}
		if _, err := c.InsertMany(ctx, docs); err != nil {
			t.Fatal(err)
		}
	}
	add(st.Accounts, s.Accounts)
	add(st.Licenses, s.Licenses)
	add(st.Devices, s.Devices)
	add(st.Tenants, s.Tenants)
	add(st.Companies, s.Companies)
	add(st.Branches, s.Branches)
	add(st.BranchDevices, s.BranchDevices)
	add(st.Bills, s.Bills)
	add(st.TenantMembers, s.Members)
}

func TestSave_RefusesARepository(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "repo", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := NewFile(&Result{}, "db", nil, now)
	if _, _, err := Save(filepath.Join(dir, "repo", "tasks", "out"), "x", f); err == nil {
		t.Error("saved customer data into a repository")
	}
	report, plan, err := Save(filepath.Join(dir, "out"), "x", f)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{report, plan} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v, want readable only by its owner", p, st, err)
		}
	}
	if back, err := LoadFile(plan); err != nil || back.Database != "db" {
		t.Errorf("%+v %v", back, err)
	}
	if err := os.WriteFile(plan, []byte(`{"acc_1": {"plase": {}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDecisions(plan); err == nil {
		t.Error("a misspelled decision was accepted")
	}
}
