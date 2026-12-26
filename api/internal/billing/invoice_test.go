package billing

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
)

// Prices used by the pricing tests, in minor units.
const (
	priceBase       = 4000_00
	priceBranch     = 2000_00
	pricePC         = 2000_00
	priceAribLink   = 500_00
	priceUpdates    = 1000_00
	priceCloudMonth = 300_00
	priceCloudYear  = 3000_00
)

func testPrices() []model.CatalogItem {
	item := func(code string, amount int64) model.CatalogItem {
		return model.CatalogItem{Code: code, Amount: &amount, Currency: "EGP"}
	}
	return []model.CatalogItem{
		item(model.ItemBasePackage, priceBase),
		item(model.ItemExtraBranch, priceBranch),
		item(model.ItemExtraPC, pricePC),
		item(model.ItemExtraAribLink, priceAribLink),
		item(model.ItemUpdatesYear, priceUpdates),
		item(model.ItemCloudBranchMonth, priceCloudMonth),
		item(model.ItemCloudBranchYear, priceCloudYear),
	}
}

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 10, 30, 0, 0, time.UTC) }

var issuedAt = day(2027, 1, 10)

// buyer is a paid tenant with a company, two open branches and a closed one.
func buyer(change func(*model.Entitlement)) Buyer {
	e := &model.Entitlement{UpdatesUntil: issuedAt.AddDate(0, 6, 0)}
	if change != nil {
		change(e)
	}
	return Buyer{
		Tenant:  &model.Tenant{ID: "tnt_1", Entitlement: e},
		Company: &model.Company{ID: "company-1", TenantID: "tnt_1"},
		Branches: []model.Branch{
			{ID: "branch-1", Name: "المعادي", Status: model.BranchActive},
			{ID: "branch-2", Name: "الدقي", Status: model.BranchActive},
			{ID: "branch-3", Name: "مغلق", Status: model.BranchDeactivated},
		},
	}
}

func onTrial(e *model.Entitlement) {
	ends := issuedAt.AddDate(0, 0, 5)
	e.TrialEndsAt = &ends
}

func withCloud(interval model.CloudInterval, until time.Time) func(*model.Entitlement) {
	return func(e *model.Entitlement) {
		e.Cloud = &model.CloudSubscription{Interval: interval, PaidUntil: until}
	}
}

func lineSummary(l model.InvoiceLine) string {
	s := l.Code + "@" + l.BranchName
	if l.PeriodEnd != nil {
		s += "/period"
	}
	return s
}

func TestBuildInvoice_LinesAndTotal(t *testing.T) {
	cases := []struct {
		name  string
		buyer Buyer
		req   []OrderLine
		want  []string
		total int64
	}{
		{"base package on trial", buyer(onTrial),
			[]OrderLine{{Code: model.ItemBasePackage, Qty: 1}}, []string{"base_package@"}, priceBase},
		{"two extra PCs", buyer(nil),
			[]OrderLine{{Code: model.ItemExtraPC, Qty: 2, BranchID: "branch-2"}}, []string{"extra_pc@الدقي"}, 2 * pricePC},
		{"ariblink and two update years", buyer(nil),
			[]OrderLine{{Code: model.ItemExtraAribLink, Qty: 1, BranchID: "branch-1"}, {Code: model.ItemUpdatesYear, Qty: 2}},
			[]string{"extra_ariblink@المعادي", "updates_year@"}, priceAribLink + 2*priceUpdates},
		{"cloud is billed per branch, also a closed one", buyer(nil),
			[]OrderLine{{Code: model.ItemCloudBranchMonth, Qty: 3}},
			[]string{"cloud_branch_month@المعادي", "cloud_branch_month@الدقي", "cloud_branch_month@مغلق"}, 3 * 3 * priceCloudMonth},
		{"new branch without cloud", buyer(nil),
			[]OrderLine{{Code: model.ItemExtraBranch, Qty: 1, BranchName: "  المنصورة "}},
			[]string{"extra_branch@المنصورة"}, priceBranch},
		{"cloud covers a branch bought on the same invoice", buyer(nil),
			[]OrderLine{{Code: model.ItemCloudBranchYear, Qty: 1}, {Code: model.ItemExtraBranch, Qty: 1, BranchName: "المنصورة"}},
			[]string{"extra_branch@المنصورة", "cloud_branch_year@المعادي", "cloud_branch_year@الدقي", "cloud_branch_year@مغلق", "cloud_branch_year@المنصورة"},
			priceBranch + 4*priceCloudYear},
		{"new branch while cloud runs pays the remaining days", buyer(withCloud(model.CloudMonthly, day(2027, 1, 25))),
			[]OrderLine{{Code: model.ItemExtraBranch, Qty: 1, BranchName: "المنصورة"}},
			[]string{"extra_branch@المنصورة", "cloud_branch_month@المنصورة/period"}, priceBranch + priceCloudMonth/2},
		{"remaining days are priced by the current interval", buyer(withCloud(model.CloudYearly, day(2027, 3, 24))), // 73 days = 1/5 year
			[]OrderLine{{Code: model.ItemExtraBranch, Qty: 1, BranchName: "المنصورة"}},
			[]string{"extra_branch@المنصورة", "cloud_branch_year@المنصورة/period"}, priceBranch + priceCloudYear/5},
		{"lapsed cloud charges no remaining days", buyer(withCloud(model.CloudMonthly, day(2027, 1, 9))),
			[]OrderLine{{Code: model.ItemExtraBranch, Qty: 1, BranchName: "المنصورة"}},
			[]string{"extra_branch@المنصورة"}, priceBranch},
		{"free trial cloud charges no remaining days", buyer(func(e *model.Entitlement) {
			onTrial(e)
			withCloud(model.CloudTrial, *e.TrialEndsAt)(e)
		}), []OrderLine{{Code: model.ItemExtraBranch, Qty: 1, BranchName: "المنصورة"}},
			[]string{"extra_branch@المنصورة"}, priceBranch},
		{"free cloud left after paying the base package charges nothing", buyer(withCloud(model.CloudTrial, issuedAt.AddDate(0, 0, 5))),
			[]OrderLine{{Code: model.ItemExtraBranch, Qty: 1, BranchName: "المنصورة"}},
			[]string{"extra_branch@المنصورة"}, priceBranch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv, err := BuildInvoice(tc.req, testPrices(), tc.buyer, issuedAt)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, l := range inv.Lines {
				got = append(got, lineSummary(l))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("lines = %v, want %v", got, tc.want)
			}
			if inv.Total != tc.total {
				t.Errorf("total = %d, want %d", inv.Total, tc.total)
			}
			if inv.Status != model.InvoicePending || inv.PaidAt != nil || inv.AppliedAt != nil || inv.TenantID != "tnt_1" || inv.Currency != "EGP" {
				t.Errorf("invoice = %+v", inv)
			}
		})
	}
}

// A paid first branch that is not registered yet is still a branch to bill.
func TestBuildInvoice_CloudCountsPendingBranch(t *testing.T) {
	b := buyer(func(e *model.Entitlement) { e.PendingBranch = &model.PendingBranch{PCSlots: 1, AribLinkSlots: 1} })
	b.Company, b.Branches = nil, nil
	inv, err := BuildInvoice([]OrderLine{{Code: model.ItemCloudBranchMonth, Qty: 2}}, testPrices(), b, issuedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Lines) != 1 || inv.Total != 2*priceCloudMonth {
		t.Fatalf("lines = %+v, total = %d", inv.Lines, inv.Total)
	}
}

// The branch id is fixed when the invoice is built, so paying it twice can
// only ever create one branch.
func TestBuildInvoice_NewBranchesGetTheirOwnID(t *testing.T) {
	inv, err := BuildInvoice([]OrderLine{
		{Code: model.ItemExtraBranch, Qty: 1, BranchName: "فرع"},
		{Code: model.ItemExtraBranch, Qty: 1, BranchName: "فرع"},
	}, testPrices(), buyer(nil), issuedAt)
	if err != nil {
		t.Fatal(err)
	}
	a, b := inv.Lines[0].BranchID, inv.Lines[1].BranchID
	if a == "" || b == "" || a == b {
		t.Fatalf("branch ids = %q, %q", a, b)
	}
}

func TestBuildInvoice_Refused(t *testing.T) {
	noPrice := testPrices()
	for i := range noPrice {
		noPrice[i].Amount = nil
	}
	one := func(l OrderLine) []OrderLine { return []OrderLine{l} }
	newBranch := OrderLine{Code: model.ItemExtraBranch, Qty: 1, BranchName: "فرع"}
	cloudActive := withCloud(model.CloudMonthly, issuedAt.AddDate(0, 0, 3))
	noCompany := buyer(nil)
	noCompany.Company = nil
	noBranches := buyer(nil)
	noBranches.Branches = nil
	notMigrated := buyer(nil)
	notMigrated.Tenant.Entitlement = nil

	cases := []struct {
		name   string
		buyer  Buyer
		prices []model.CatalogItem
		req    []OrderLine
		want   error
	}{
		{"tenant without an entitlement", notMigrated, nil, one(OrderLine{Code: model.ItemUpdatesYear, Qty: 1}), ErrNotMigrated},
		{"no lines", buyer(nil), nil, nil, ErrInvalidLine},
		{"unknown code", buyer(nil), nil, one(OrderLine{Code: "gift", Qty: 1}), ErrInvalidLine},
		{"no price", buyer(nil), noPrice, one(OrderLine{Code: model.ItemUpdatesYear, Qty: 1}), ErrNoPrice},
		{"item missing from the price list", buyer(nil), []model.CatalogItem{}, one(OrderLine{Code: model.ItemUpdatesYear, Qty: 1}), ErrNoPrice},
		{"zero quantity", buyer(nil), nil, one(OrderLine{Code: model.ItemUpdatesYear}), ErrInvalidLine},
		{"negative quantity", buyer(nil), nil, one(OrderLine{Code: model.ItemUpdatesYear, Qty: -1}), ErrInvalidLine},
		{"huge quantity", buyer(nil), nil, one(OrderLine{Code: model.ItemUpdatesYear, Qty: 101}), ErrInvalidLine},
		{"new branch without a name", buyer(nil), nil, one(OrderLine{Code: model.ItemExtraBranch, Qty: 1, BranchName: "  "}), ErrInvalidLine},
		{"two branches under one name", buyer(nil), nil, one(OrderLine{Code: model.ItemExtraBranch, Qty: 2, BranchName: "فرع"}), ErrInvalidLine},
		{"new branch without a company", noCompany, nil, one(newBranch), ErrNoCompany},
		{"PC without a branch", buyer(nil), nil, one(OrderLine{Code: model.ItemExtraPC, Qty: 1}), ErrInvalidLine},
		{"PC on another tenant's branch", buyer(nil), nil, one(OrderLine{Code: model.ItemExtraPC, Qty: 1, BranchID: "other"}), ErrInvalidLine},
		{"PC on a closed branch", buyer(nil), nil, one(OrderLine{Code: model.ItemExtraPC, Qty: 1, BranchID: "branch-3"}), ErrInvalidLine},
		{"base package twice", buyer(onTrial), nil, []OrderLine{{Code: model.ItemBasePackage, Qty: 1}, {Code: model.ItemBasePackage, Qty: 1}}, ErrInvalidLine},
		{"base package already paid", buyer(nil), nil, one(OrderLine{Code: model.ItemBasePackage, Qty: 1}), ErrInvalidLine},
		{"update year on trial", buyer(onTrial), nil, one(OrderLine{Code: model.ItemUpdatesYear, Qty: 1}), ErrInvalidLine},
		{"update year while cloud is active", buyer(cloudActive), nil, one(OrderLine{Code: model.ItemUpdatesYear, Qty: 1}), ErrInvalidLine},
		{"monthly and yearly cloud together", buyer(nil), nil, []OrderLine{{Code: model.ItemCloudBranchMonth, Qty: 1}, {Code: model.ItemCloudBranchYear, Qty: 1}}, ErrInvalidLine},
		{"cloud with no branch at all", noBranches, nil, one(OrderLine{Code: model.ItemCloudBranchMonth, Qty: 1}), ErrInvalidLine},
		{"remaining days without a cloud price", buyer(cloudActive), slices.DeleteFunc(testPrices(), func(i model.CatalogItem) bool { return i.Code == model.ItemCloudBranchMonth }), one(newBranch), ErrNoPrice},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prices := tc.prices
			if prices == nil {
				prices = testPrices()
			}
			inv, err := BuildInvoice(tc.req, prices, tc.buyer, issuedAt)
			if !errors.Is(err, tc.want) || inv != nil {
				t.Fatalf("invoice = %+v, err = %v, want %v", inv, err, tc.want)
			}
		})
	}
}

func TestRemainingDaysCharge(t *testing.T) {
	const month, year = 300_00, 3650_00
	cases := []struct {
		name       string
		interval   model.CloudInterval
		price      int64
		now, until time.Time
		want       int64
	}{
		{"first day of a 31-day month is one full month", model.CloudMonthly, month, day(2027, 1, 10), day(2027, 2, 10), month},
		{"first day of a 28-day month is one full month", model.CloudMonthly, month, day(2027, 2, 10), day(2027, 3, 10), month},
		{"first day, hours after the renewal", model.CloudMonthly, month, day(2027, 1, 10).Add(9 * time.Hour), day(2027, 2, 10), month},
		{"second day of a 31-day month", model.CloudMonthly, month, day(2027, 1, 11), day(2027, 2, 10), month},
		{"half a month", model.CloudMonthly, month, day(2027, 1, 26), day(2027, 2, 10), 150_00},
		{"last day", model.CloudMonthly, month, day(2027, 2, 9), day(2027, 2, 10), 10_00},
		{"last hours count as one day", model.CloudMonthly, month, day(2027, 2, 10).Add(-time.Hour), day(2027, 2, 10), 10_00},
		{"three months paid ahead, on the first day", model.CloudMonthly, month, day(2027, 1, 10), day(2027, 4, 10), 3 * month},
		{"two months and 10 days left", model.CloudMonthly, month, day(2027, 1, 10), day(2027, 3, 20), 2*month + 100_00},
		{"month end: 31 Jan to 28 Feb is one month", model.CloudMonthly, month, day(2027, 1, 31), day(2027, 2, 28), month},
		{"rounds half up", model.CloudMonthly, 1_01, day(2027, 1, 26), day(2027, 2, 10), 51}, // 50.5
		{"rounds down", model.CloudMonthly, 1_00, day(2027, 1, 31), day(2027, 2, 10), 33},    // 33.33
		{"rounds up", model.CloudMonthly, 1_00, day(2027, 1, 21), day(2027, 2, 10), 67},      // 66.67
		{"first day of a year", model.CloudYearly, year, day(2027, 1, 10), day(2028, 1, 10), year},
		{"first day of a leap year", model.CloudYearly, year, day(2028, 1, 10), day(2029, 1, 10), year},
		{"last day of a year", model.CloudYearly, year, day(2028, 1, 9), day(2028, 1, 10), 10_00},
		{"100 days of a year", model.CloudYearly, year, day(2027, 1, 10), day(2027, 4, 20), 1000_00},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := remainingDaysCharge(tc.price, tc.interval, tc.now, tc.until); got != tc.want {
				t.Fatalf("charge = %d, want %d", got, tc.want)
			}
		})
	}
}
