package billing

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
	"github.com/google/uuid"
)

// Reasons an invoice cannot be issued.
var (
	ErrNotMigrated = entitlement.ErrNotMigrated
	ErrInvalidLine = errors.New("invalid invoice line")
	ErrNoPrice     = errors.New("item has no price yet")
	ErrNoCompany   = errors.New("tenant has no company yet; a new branch needs one")
)

// maxQty bounds a line's quantity, against typing mistakes.
const maxQty = 100

// OrderLine is one requested item, before pricing.
type OrderLine struct {
	Code       string
	Qty        int    // cloud: months or years, for every branch of the tenant
	BranchID   string // extra_pc and extra_ariblink: the branch that gets them
	BranchName string // extra_branch: the name of the branch to create
}

// Buyer is what pricing needs to know about the tenant.
type Buyer struct {
	Tenant   *model.Tenant
	Company  *model.Company // nil = not registered yet
	Branches []model.Branch
}

// billedBranch is a branch as it appears on a cloud line. id is empty for a
// paid first branch that is not registered yet.
type billedBranch struct{ id, name string }

// BuildInvoice prices an order into a pending invoice without storing it. It
// adds the lines the order implies: cloud is billed per branch, and a
// branch added while a paid cloud period runs is charged for the days left in it.
func BuildInvoice(order []OrderLine, prices []model.CatalogItem, b Buyer, now time.Time) (*model.Invoice, error) {
	if b.Tenant.Entitlement == nil {
		return nil, ErrNotMigrated
	}
	if len(order) == 0 {
		return nil, fmt.Errorf("%w: the invoice is empty", ErrInvalidLine)
	}
	ent := *b.Tenant.Entitlement
	inv := &model.Invoice{
		ID: idgen.New("inv"), TenantID: b.Tenant.ID, Status: model.InvoicePending,
		CreatedAt: now, UpdatedAt: now,
	}
	add := func(l model.InvoiceLine) {
		inv.Lines = append(inv.Lines, l)
		inv.Total += int64(l.Qty) * l.UnitAmount
	}

	open := map[string]string{} // id -> name
	var billed []billedBranch
	for _, br := range b.Branches {
		if br.Status == model.BranchActive {
			open[br.ID] = br.Name
		}
		// Also one that is switched off: the merchant can switch it on again at
		// any time, and cloud then works in it.
		billed = append(billed, billedBranch{br.ID, br.Name})
	}
	if ent.PendingBranch != nil {
		billed = append(billed, billedBranch{})
	}

	var added []billedBranch
	var cloud *model.InvoiceLine
	seen := map[string]bool{}
	for _, o := range order {
		if err := checkLine(o, ent, seen[o.Code], now); err != nil {
			return nil, err
		}
		seen[o.Code] = true
		price, err := priceOf(prices, o.Code)
		if err != nil {
			return nil, err
		}
		inv.Currency = price.Currency
		line := model.InvoiceLine{Code: o.Code, Qty: o.Qty, UnitAmount: *price.Amount}

		switch o.Code {
		case model.ItemExtraBranch:
			if b.Company == nil {
				return nil, ErrNoCompany
			}
			line.BranchID = newBranchID(inv.ID, len(inv.Lines))
			line.BranchName = strings.TrimSpace(o.BranchName)
			added = append(added, billedBranch{line.BranchID, line.BranchName})
		case model.ItemExtraPC, model.ItemExtraAribLink:
			name, ok := open[o.BranchID]
			if !ok {
				return nil, fmt.Errorf("%w: %s needs an open branch of this tenant", ErrInvalidLine, o.Code)
			}
			line.BranchID, line.BranchName = o.BranchID, name
		case model.ItemCloudBranchMonth, model.ItemCloudBranchYear:
			if cloud != nil {
				return nil, fmt.Errorf("%w: choose monthly or yearly cloud, not both", ErrInvalidLine)
			}
			cloud = &line // added below, once every branch is known
			continue
		}
		add(line)
	}

	if entitlement.PaidCloudActive(ent, now) {
		for _, br := range added {
			line, err := remainingDaysLine(*ent.Cloud, prices, br, now)
			if err != nil {
				return nil, err
			}
			add(line)
		}
	}
	if cloud != nil {
		billed = append(billed, added...)
		if len(billed) == 0 {
			return nil, fmt.Errorf("%w: cloud needs at least one branch", ErrInvalidLine)
		}
		for _, br := range billed {
			line := *cloud
			line.BranchID, line.BranchName = br.id, br.name
			add(line)
		}
	}
	return inv, nil
}

// coversEveryBranch reports whether an invoice, if it is paid now, leaves no
// branch with cloud that nobody paid for. It was priced when it was issued, and
// branches or cloud may have been added since.
func coversEveryBranch(inv *model.Invoice, t *model.Tenant, branches []model.Branch, now time.Time) bool {
	ent := *t.Entitlement
	need, cloud := len(branches), 0
	if ent.PendingBranch != nil {
		need++
	}
	joins := map[string]time.Time{} // new branch -> cloud paid until
	for _, l := range inv.Lines {
		switch {
		case l.Code == model.ItemExtraBranch:
			need++
		case !isCloud(l):
		case l.PeriodEnd != nil:
			joins[l.BranchID] = *l.PeriodEnd
		default:
			cloud++
		}
	}
	// Counted, not compared by id: the first branch gets its id when it registers.
	if cloud > 0 && cloud < need {
		return false
	}
	if !entitlement.PaidCloudActive(ent, now) {
		return true
	}
	return !slices.ContainsFunc(inv.Lines, func(l model.InvoiceLine) bool {
		return l.Code == model.ItemExtraBranch && joins[l.BranchID].Before(ent.Cloud.PaidUntil)
	})
}

func isCloud(l model.InvoiceLine) bool {
	return l.Code == model.ItemCloudBranchMonth || l.Code == model.ItemCloudBranchYear
}

// checkLine refuses what would be a mistake or would charge for nothing.
func checkLine(o OrderLine, ent model.Entitlement, repeated bool, now time.Time) error {
	refuse := func(why string) error { return fmt.Errorf("%w: %s: %s", ErrInvalidLine, o.Code, why) }
	if o.Qty < 1 || o.Qty > maxQty {
		return refuse(fmt.Sprintf("quantity must be 1 to %d", maxQty))
	}
	switch o.Code {
	case model.ItemBasePackage:
		switch {
		case ent.TrialEndsAt == nil:
			return refuse("this tenant already paid for it")
		case repeated || o.Qty > 1:
			return refuse("it is sold once")
		}
	case model.ItemExtraBranch:
		switch {
		case strings.TrimSpace(o.BranchName) == "":
			return refuse("the new branch needs a name")
		case o.Qty > 1:
			return refuse("add one line per branch, each with its name")
		}
	case model.ItemUpdatesYear:
		switch {
		case ent.TrialEndsAt != nil:
			return refuse("the base package already includes a year of updates")
		case entitlement.PaidCloudActive(ent, now):
			return refuse("the active cloud subscription already includes updates")
		case repeated:
			return refuse("use one line and raise its quantity")
		}
	case model.ItemCloudBranchMonth, model.ItemCloudBranchYear, model.ItemExtraPC, model.ItemExtraAribLink:
	default:
		return refuse("unknown item")
	}
	return nil
}

func priceOf(prices []model.CatalogItem, code string) (model.CatalogItem, error) {
	for _, it := range prices {
		if it.Code == code && it.Amount != nil {
			return it, nil
		}
	}
	return model.CatalogItem{}, fmt.Errorf("%w: %s", ErrNoPrice, code)
}

// newBranchID derives the id of the branch an invoice line will create, so
// applying that line again can only find the same branch.
func newBranchID(invoiceID string, line int) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(invoiceID+":"+strconv.Itoa(line))).String()
}

// remainingDaysLine charges a new branch for the rest of the running cloud
// period, at the current price of the tenant's own interval.
func remainingDaysLine(c model.CloudSubscription, prices []model.CatalogItem, br billedBranch, now time.Time) (model.InvoiceLine, error) {
	code := model.ItemCloudBranchMonth
	if c.Interval == model.CloudYearly {
		code = model.ItemCloudBranchYear
	}
	price, err := priceOf(prices, code)
	if err != nil {
		return model.InvoiceLine{}, err
	}
	until := c.PaidUntil
	return model.InvoiceLine{
		Code: code, Qty: 1, UnitAmount: remainingDaysCharge(*price.Amount, c.Interval, now, until),
		BranchID: br.id, BranchName: br.name, PeriodStart: &now, PeriodEnd: &until,
	}, nil
}

// remainingDaysCharge is the cloud price of one branch from now until the date
// the tenant's cloud is paid to:
//
//	charge = price × whole periods left
//	       + price × days left over / 30 (monthly) or 365 (yearly)
//
// Periods are counted forward from today; what does not fill one is the days
// left over. Both dates are UTC calendar dates, so the time of day does not
// matter, and the last day counts as one day even if only hours are left. The
// result is rounded to the nearest piaster, half up.
//
// Example: price 300 EGP a month, today 10 January, cloud paid to 20 March.
// Two whole months (to 10 March) and 10 days are left:
// 300 × 2 + 300 × 10 / 30 = 600 + 100 = 700 EGP.
//
// The days left over are always fewer than the period has, so that part never
// costs more than one full price, and on the first day of a period the charge
// is exactly the full price.
func remainingDaysCharge(price int64, interval model.CloudInterval, now, paidUntil time.Time) int64 {
	months, periodDays := 1, int64(30)
	if interval == model.CloudYearly {
		months, periodDays = 12, 365
	}
	from, to := utcDate(now), utcDate(paidUntil)
	periods := 0
	for !entitlement.AddMonths(from, (periods+1)*months).After(to) {
		periods++
	}
	days := int64(to.Sub(entitlement.AddMonths(from, periods*months)) / (24 * time.Hour))
	if periods == 0 && days == 0 {
		days = 1
	}
	return int64(periods)*price + (price*days*2+periodDays)/(periodDays*2)
}

func utcDate(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
