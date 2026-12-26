package migrate

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// section explains one kind of issue to the owner.
type section struct {
	code       IssueCode
	title, why string
	decide     string // what to put in the decisions file; only for blockers
}

var blockers = []section{
	{NeedPlace, "PCs to place by hand", "The tenant has several branches and the old system does not say which one the PC is in.",
		`"place": {"MACHINE ID": "BRANCH ID"}   (the branch ids are listed under each client)`},
	{NeedTenant, "Accounts with several tenants", "Licenses belong to the account, so one tenant has to get everything. The others must be empty.",
		`"tenant": "tnt_..."`},
	{NeedEndDate, "Paid licenses with an end date", "On the new system paid means for good. A date can only be kept as a trial, which is read-only afterwards.",
		`"treat_as": "paid"  (never stops)   or   "treat_as": "trial"  (keeps the date)`},
	{NeedStopped, "Only suspended or expired licenses", "These PCs are refused today. Left alone, the client stays on the old system and nothing changes.",
		`"treat_as": "paid"  (works again)   or   "treat_as": "trial"  (read-only until they buy)`},
	{NeedNoLicense, "Tenants without any license", "There is nothing to convert. Left alone, nothing changes.",
		`"treat_as": "paid"   or   "treat_as": "trial"  (read-only until they buy)`},
	{NeedSuspended, "Suspended tenants", "Suspending stops only cloud today. On the new system it stops the PCs too.",
		`reactivate the tenant in the admin panel, or   "keep_suspended": true`},
	{NeedBranch, "Tenants whose branches need fixing", "The slots have no working branch to go to.",
		`fix it in the admin panel, then make a new dry run`},
	{NeedUnderstanding, "Clients with data this tool does not understand", "They are not touched until the data is clear.",
		`look at the document, then make a new dry run`},
	{NeedSkip, "Left out by your decision", "They stay on the old system.", `remove "skip" to move them`},
}

var notes = []section{
	{code: NoteUnlimited, title: "Unlimited updates that become 12 months", why: "Agreed in the spec: counted from the day of the migration."},
	{code: NoteCount, title: "Number of licenses and PCs in use differ", why: "The client gets one slot per PC in use, and at least one. If they paid for more, add \"pc_slots\": {\"BRANCH ID or pending\": NUMBER}."},
	{code: NoteCloud, title: "Cloud", why: "The end date, the grace week and the sync state stay exactly as they are today. Trial cloud does not exist on the old system."},
	{code: NoteStopped, title: "Suspended or expired licenses that are not carried over", why: "The client has other licenses that work."},
	{code: NotePending, title: "Tenants whose slots wait for the first branch", why: "The first PC that registers its branch takes them."},
	{code: NoteMembers, title: "Invited members"},
	{code: NoteSharedPC, title: "Machine ids used by more than one account", why: "One PC with two accounts, or two PCs whose boards share a serial number."},
	{code: NoteTwoBranches, title: "PCs linked to two branches"},
	{code: NoteAribLink, title: "AribLink counts that are not carried over", why: "Agreed in the plan: 1 per branch for everyone."},
	{code: NoteTrial, title: "Trials"},
}

// WriteReport writes the plan for the owner to read. It holds customer data.
func WriteReport(w io.Writer, res *Result, database string, now time.Time) {
	f := func(format string, a ...any) { fmt.Fprintf(w, format+"\n", a...) }
	ready, blocked := split(res.Plans)
	f("LICENSE MIGRATION: DRY RUN. Nothing was changed.")
	f("Database %s, %s UTC", database, now.UTC().Format("2 Jan 2006 15:04"))
	f("This report holds customer data. Do not put it in a repository.")
	f("")
	f("SUMMARY")
	count := func(n int, what string) { f("  %5d  %s", n, what) }
	count(len(ready), "clients can move now")
	count(len(blocked), "clients need a decision and stay on the old system until then")
	count(res.Done, "clients are on the new system already")
	count(len(res.Staff), "accounts are only invited staff; nothing to move")
	count(res.Empty, "accounts have no license and no tenant; nothing to move")
	f("")
	var pcs, slots, paid, trials, created, cloud, bills int
	for _, p := range ready {
		pcs += len(p.machines())
		slots += p.PendingSlots
		for _, b := range p.Branches {
			slots += b.Slots
		}
		if p.Kind == KindPaid {
			paid++
		} else {
			trials++
		}
		if p.NewTenant {
			created++
		}
		if p.Cloud != nil {
			cloud++
		}
		bills += len(p.Bills)
	}
	f("  Of those that can move now:")
	count(paid, fmt.Sprintf("paid, %d on trial (running or ended)", trials))
	count(pcs, fmt.Sprintf("PCs in use, which get %d slots", slots))
	count(created, "tenants are created, for accounts that have none")
	count(cloud, fmt.Sprintf("have or had paid cloud; %d bills become invoices", bills))
	f("")

	n := 0
	head := func(s section, clients int) {
		n++
		f("")
		f("%d. %s (%s)", n, strings.ToUpper(s.title), plural(clients, "client"))
		if s.why != "" {
			f("   %s", s.why)
		}
	}
	list := func(plans []Plan, issues func(Plan) []Issue, s section, extra func(Plan)) {
		var with []Plan
		for _, p := range plans {
			if slices.ContainsFunc(issues(p), func(i Issue) bool { return i.Code == s.code }) {
				with = append(with, p)
			}
		}
		if len(with) == 0 {
			return
		}
		head(s, len(with))
		if s.decide != "" {
			f("   To decide: %s", s.decide)
		}
		for _, p := range with {
			f("")
			f("   %s", p.who())
			if s.decide != "" {
				f("     account %s", p.AccountID)
			}
			for _, i := range issues(p) {
				if i.Code == s.code {
					f("     - %s", i.Text)
				}
			}
			if extra != nil {
				extra(p)
			}
		}
	}

	f("NEEDS YOUR DECISION")
	if len(blocked) == 0 {
		f("  Nothing.")
	}
	for _, s := range blockers {
		var extra func(Plan)
		if s.code == NeedPlace {
			extra = func(p Plan) {
				for _, b := range p.Branches {
					f("       branch %s = %s", b.ID, b.Name)
				}
			}
		}
		list(res.Plans, func(p Plan) []Issue { return p.Blockers }, s, extra)
	}
	f("")
	f("")
	f("COULD NOT UNDERSTAND")
	if len(res.Problems) == 0 && len(res.UnknownFields) == 0 {
		f("  Nothing else.")
	}
	for _, p := range res.Problems {
		f("  - %s %s: %s", p.Collection, p.ID, p.Text)
	}
	for _, k := range slices.Sorted(maps.Keys(res.UnknownFields)) {
		f("  - field %s is not known to this version (%s); it was ignored and stays as it is", k, plural(res.UnknownFields[k], "document"))
	}
	f("")
	f("")
	f("WORTH A LOOK, NOTHING TO DECIDE")
	for _, s := range notes {
		list(res.Plans, func(p Plan) []Issue { return p.Notes }, s, nil)
	}
	f("")
	f("")
	f("EVERY CLIENT THAT CAN MOVE NOW")
	for _, p := range ready {
		f("")
		f("  %s", p.who())
		f("    tenant %s%s", p.TenantID, map[bool]string{true: " (created)"}[p.NewTenant])
		f("    %s, updates until %s", p.status(now), day(p.UpdatesUntil(now)))
		f("    modules: %s", strings.Join(p.Modules, ", "))
		if p.PendingSlots > 0 {
			f("    first branch, not registered yet: %s, 1 AribLink", plural(p.PendingSlots, "PC slot"))
		}
		for _, b := range p.Branches {
			line := fmt.Sprintf("    branch %s: %s, 1 AribLink", b.Name, plural(b.Slots, "PC slot"))
			if b.SeatsBefore != b.Slots {
				line += fmt.Sprintf(" (limit for cloud PCs today: %d)", b.SeatsBefore)
			}
			f("%s", line)
		}
		for _, pc := range p.PCs {
			f("    PC %s, last seen %s", pcName(pc.MachineName, pc.MachineID), day(pc.LastSeenAt))
		}
	}
	if len(res.Staff) > 0 {
		f("")
		f("")
		f("ONLY INVITED STAFF: %s", strings.Join(res.Staff, ", "))
	}
}

func split(plans []Plan) (ready, blocked []Plan) {
	for _, p := range plans {
		if p.Blocked() {
			blocked = append(blocked, p)
		} else {
			ready = append(ready, p)
		}
	}
	return ready, blocked
}

func (p *Plan) who() string {
	name := cmp.Or(p.Client, "(no name)")
	if p.TenantName != "" {
		name += ", " + p.TenantName
	}
	return name + " <" + p.Email + ">"
}

func (p *Plan) status(now time.Time) string {
	switch {
	case p.Kind == KindPaid:
		return "paid"
	case now.After(*p.TrialEndsAt):
		return "trial ended " + day(*p.TrialEndsAt)
	default:
		return "trial until " + day(*p.TrialEndsAt)
	}
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// File is what a dry run saves for the real run: what the owner saw, by which
// each plan is checked again before anything is written.
type File struct {
	Database  string          `json:"database"`
	MadeAt    time.Time       `json:"made_at"`
	Decisions Decisions       `json:"decisions"`
	Clients   []PlannedClient `json:"clients"`
}

// PlannedClient is one line of a File.
type PlannedClient struct {
	AccountID   string `json:"account_id"`
	TenantID    string `json:"tenant_id"`
	Email       string `json:"email"`
	Fingerprint string `json:"fingerprint"`
	Blocked     bool   `json:"blocked"`
}

// NewFile makes the file for a result.
func NewFile(res *Result, database string, decisions Decisions, now time.Time) *File {
	out := &File{Database: database, MadeAt: now.UTC(), Decisions: decisions}
	for _, p := range res.Plans {
		out.Clients = append(out.Clients, PlannedClient{p.AccountID, p.TenantID, p.Email, p.Fingerprint(), p.Blocked()})
	}
	return out
}

// Save writes the report and the plan file into dir, readable only by this user.
func Save(dir, report string, plan *File) (reportPath, planPath string, err error) {
	if err := refuseRepo(dir); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	name := "migration-" + plan.MadeAt.Format("20060102-150405")
	reportPath, planPath = filepath.Join(dir, name+".txt"), filepath.Join(dir, name+".json")
	raw, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return "", "", err
	}
	return reportPath, planPath, errors.Join(os.WriteFile(reportPath, []byte(report), 0o600), os.WriteFile(planPath, raw, 0o600))
}

// refuseRepo keeps customer data out of git.
func refuseRepo(dir string) error {
	at, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	for {
		if _, err := os.Stat(filepath.Join(at, ".git")); err == nil {
			return fmt.Errorf("%s is inside the git repository %s; the report holds customer data, choose another folder", dir, at)
		}
		if filepath.Dir(at) == at {
			return nil
		}
		at = filepath.Dir(at)
	}
}

// LoadFile reads a plan file.
func LoadFile(path string) (*File, error) {
	var f File
	return &f, loadJSON(path, &f)
}

// LoadDecisions reads a decisions file. A misspelled key is an error.
func LoadDecisions(path string) (Decisions, error) {
	d := Decisions{}
	return d, loadJSON(path, &d)
}

func loadJSON(path string, into any) error {
	r, err := os.Open(path)
	if err != nil {
		return err
	}
	defer r.Close()
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
