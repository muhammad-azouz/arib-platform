// Command migrate-licenses moves clients from the old license system (License,
// Device, Bill) to entitlements, and back. Without --apply or --rollback it only
// reads and reports.
//
// It takes MONGO_URI and MONGO_DB from the environment, as the API does. It does
// not read a .env file, so it can never pick a database by accident.
package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aribpos/license-api/internal/migrate"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

const usage = `Moves clients from the old license system to the new one, and back.

Dry run: reads, reports, changes nothing.
  migrate-licenses [--out DIR] [--decisions FILE]

Move clients, as a saved dry run (--out) planned them:
  migrate-licenses --apply=DATABASE --plan FILE --tenant ID_OR_EMAIL[,...]
  migrate-licenses --apply=DATABASE --plan FILE --all [--limit N]

Put one client back:
  migrate-licenses --rollback=DATABASE --tenant TENANT_ID [--accept-loss=TENANT_ID]

DATABASE must be the name of the database in MONGO_DB. Running a command again is
safe: it continues where it stopped.

`

type options struct {
	out, decisions, apply, plan, tenant, rollback, acceptLoss string
	all                                                       bool
	limit                                                     int
	settle                                                    time.Duration
}

func main() {
	// Ctrl-C stops after the client that is being moved.
	stop, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(stop, os.Args[1:], os.Getenv, os.Stdout); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		os.Exit(1)
	}
}

func run(stop context.Context, args []string, env func(string) string, w io.Writer) error {
	var o options
	fs := flag.NewFlagSet("migrate-licenses", flag.ContinueOnError)
	fs.SetOutput(w)
	fs.Usage = func() { fmt.Fprint(w, usage); fs.PrintDefaults() }
	fs.StringVar(&o.out, "out", "", "folder for the report and the plan file; not inside a git repository")
	fs.StringVar(&o.decisions, "decisions", "", "JSON file with your decisions, by account id")
	fs.StringVar(&o.apply, "apply", "", "move clients in this database")
	fs.StringVar(&o.plan, "plan", "", "the plan file of the dry run")
	fs.StringVar(&o.tenant, "tenant", "", "tenant ids or client emails, separated by commas")
	fs.BoolVar(&o.all, "all", false, "every client of the plan that needs no decision")
	fs.IntVar(&o.limit, "limit", 0, "with --all: stop after moving this many clients")
	fs.StringVar(&o.rollback, "rollback", "", "put a client of this database back on the old system")
	fs.StringVar(&o.acceptLoss, "accept-loss", "", "the tenant id again: roll back although the client loses something")
	fs.DurationVar(&o.settle, "settle", 2*time.Second, "how long to wait per client for calls that were under way")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := o.check(fs); err != nil {
		return err
	}
	uri := env("MONGO_URI")
	if uri == "" {
		return errors.New("MONGO_URI is not set")
	}
	database := cmp.Or(env("MONGO_DB"), "arib_license") // the API's default
	if want := cmp.Or(o.apply, o.rollback); want != "" && want != database {
		return fmt.Errorf("you named database %q, but MONGO_DB is %q; nothing was changed", want, database)
	}
	ctx := context.WithoutCancel(stop)
	store, err := mongostore.Connect(ctx, uri, database)
	if err != nil {
		return err
	}
	defer store.Close(ctx)
	if o.apply == "" && o.rollback == "" {
		return dryRun(ctx, store, database, o, w)
	}
	if ok, err := store.ReadyForMigration(ctx); err != nil {
		return err
	} else if !ok {
		return errors.New("the new version of the API has not started on this database yet; start it first")
	}
	m := &migrate.Migrator{Store: store, By: "migrate-licenses", Settle: o.settle}
	if o.rollback != "" {
		return rollback(ctx, m, o, w)
	}
	return apply(ctx, stop, m, database, o, w)
}

func (o options) check(fs *flag.FlagSet) error {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	allowed := []string{"out", "decisions"}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected %q", fs.Arg(0))
	case set["apply"] && set["rollback"]:
		return errors.New("--apply or --rollback, not both")
	case set["apply"]:
		allowed = []string{"apply", "plan", "tenant", "all", "limit", "settle"}
		if o.apply == "" || o.plan == "" || (o.tenant != "") == o.all {
			return errors.New("--apply=DATABASE needs --plan FILE, and either --tenant or --all")
		}
		if set["limit"] && (!o.all || o.limit < 1) {
			return errors.New("--limit is a number above 0 and goes with --all")
		}
	case set["rollback"]:
		allowed = []string{"rollback", "tenant", "accept-loss"}
		if o.rollback == "" || o.tenant == "" || strings.Contains(o.tenant, ",") {
			return errors.New("--rollback=DATABASE needs --tenant with one tenant id")
		}
		if set["accept-loss"] && o.acceptLoss != o.tenant {
			return errors.New("--accept-loss must repeat the tenant id")
		}
	}
	for name := range set {
		if !slices.Contains(allowed, name) {
			return fmt.Errorf("--%s has no meaning here", name)
		}
	}
	return nil
}

func dryRun(ctx context.Context, store *mongostore.Store, database string, o options, w io.Writer) error {
	var decisions migrate.Decisions
	if o.decisions != "" {
		var err error
		if decisions, err = migrate.LoadDecisions(o.decisions); err != nil {
			return err
		}
	}
	snap, err := migrate.Read(ctx, store)
	if err != nil {
		return err
	}
	for id := range decisions {
		if !slices.ContainsFunc(snap.Accounts, func(a model.Account) bool { return a.ID == id }) {
			return fmt.Errorf("%s: there is no account %q", o.decisions, id)
		}
	}
	now := time.Now().UTC()
	res := migrate.Build(snap, decisions, now)
	var report bytes.Buffer
	migrate.WriteReport(&report, res, database, now)
	if o.out == "" {
		_, err := w.Write(report.Bytes())
		return err
	}
	reportPath, planPath, err := migrate.Save(o.out, report.String(), migrate.NewFile(res, database, decisions, now))
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "Dry run of database %s. Nothing was changed.\nReport: %s\nPlan:   %s\n", database, reportPath, planPath)
	return nil
}

func apply(ctx, stop context.Context, m *migrate.Migrator, database string, o options, w io.Writer) error {
	file, err := migrate.LoadFile(o.plan)
	if err != nil {
		return err
	}
	if file.Database != database {
		return fmt.Errorf("the plan is for database %q, not %q; nothing was changed", file.Database, database)
	}
	clients := file.Clients
	if !o.all {
		clients = nil
		for name := range strings.SplitSeq(o.tenant, ",") {
			name = strings.TrimSpace(name)
			i := slices.IndexFunc(file.Clients, func(c migrate.PlannedClient) bool { return c.TenantID == name || strings.EqualFold(c.Email, name) })
			if i < 0 {
				return fmt.Errorf("%q is not in the plan; nothing was changed", name)
			}
			clients = append(clients, file.Clients[i])
		}
	}
	var moved, already, refused int
	fmt.Fprintf(w, "Changing database %s\n", database)
	for _, c := range clients {
		if stop.Err() != nil {
			fmt.Fprintln(w, "Stopped, between two clients.")
			break
		}
		if o.limit > 0 && moved == o.limit {
			break
		}
		who := c.TenantID + " <" + c.Email + ">"
		if c.Blocked {
			refused++
			fmt.Fprintf(w, "  NOT MOVED  %s: %v\n", who, migrate.ErrBlocked)
			continue
		}
		warnings, err := m.Migrate(ctx, c, file.Decisions)
		for range 2 {
			if errors.Is(err, migrate.ErrBusy) {
				warnings, err = m.Migrate(ctx, c, file.Decisions)
			}
		}
		switch {
		case err == nil:
			moved++
			fmt.Fprintf(w, "  moved      %s\n", who)
			for _, text := range warnings {
				fmt.Fprintf(w, "             LOOK AT THIS: %s\n", text)
			}
		case errors.Is(err, migrate.ErrAlready):
			already++
			fmt.Fprintf(w, "  before     %s: %v\n", who, err)
		case errors.Is(err, migrate.ErrChanged), errors.Is(err, migrate.ErrBlocked), errors.Is(err, migrate.ErrBusy):
			refused++
			fmt.Fprintf(w, "  NOT MOVED  %s: %v\n", who, err)
		default:
			return fmt.Errorf("%s: %w (%d moved before it; run the same command again to continue)", who, err, moved)
		}
	}
	fmt.Fprintf(w, "%d moved, %d were on the new system already, %d not moved\n", moved, already, refused)
	if refused > 0 && !o.all {
		return errors.New("not every client was moved")
	}
	return nil
}

func rollback(ctx context.Context, m *migrate.Migrator, o options, w io.Writer) error {
	losses, err := m.Rollback(ctx, o.tenant, o.acceptLoss != "")
	var loss *migrate.LossError
	if errors.As(err, &loss) {
		fmt.Fprintf(w, "Nothing was changed yet. The client %s would lose:\n", o.tenant)
		for _, text := range losses {
			fmt.Fprintf(w, "  - %s\n", text)
		}
		return fmt.Errorf("to roll back all the same, add --accept-loss=%s", o.tenant)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%s is on the old system again.\n", o.tenant)
	for _, text := range losses {
		fmt.Fprintf(w, "  lost: %s\n", text)
	}
	return nil
}
