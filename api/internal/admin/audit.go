package admin

import (
	"context"
	"slices"
	"strings"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

// AuditEntry is an audit record with the names of what it is about, so it can
// be read without looking up ids. They are empty for a record about no client
// (a price), or about something deleted since.
type AuditEntry struct {
	model.AuditLog
	ClientID    string // account
	ClientName  string // the company, or the person if there is none
	ClientEmail string
	Names       map[string]string // branches and tenants whose id is in Meta
}

// Meta fields that hold the id of a branch or of another tenant.
var (
	branchFields = []string{"branch_id", "from_branch", "to_branch"}
	tenantFields = []string{"tenant_id", "old_trial_tenant"}
)

// ListAudit returns recent audit entries, newest first: all of them, or those
// about one client when accountID is given.
func (s *Service) ListAudit(ctx context.Context, accountID string, limit int64) ([]AuditEntry, error) {
	q := mongostore.AuditQuery{Limit: limit}
	if accountID != "" {
		// Everything a record about this client can point at. Bills and invoices
		// carry the tenant in their meta.
		c, err := s.GetClient(ctx, accountID)
		if err != nil {
			return nil, err
		}
		q.Targets = []string{accountID}
		for _, t := range c.Tenants {
			q.Targets = append(q.Targets, t.ID)
		}
		for _, l := range c.Licenses {
			q.Targets = append(q.Targets, l.ID)
		}
		for _, d := range c.Devices {
			q.Targets = append(q.Targets, d.ID)
		}
	}
	logs, err := s.store.ListAudit(ctx, q)
	if err != nil {
		return nil, err
	}
	return s.nameAudit(ctx, logs)
}

func (s *Service) nameAudit(ctx context.Context, logs []model.AuditLog) ([]AuditEntry, error) {
	var targets, tenantIDs, branchIDs []string
	for _, l := range logs {
		targets = append(targets, l.Target)
		for _, f := range tenantFields {
			tenantIDs = append(tenantIDs, metaID(l, f))
		}
		for _, f := range branchFields {
			branchIDs = append(branchIDs, metaID(l, f))
		}
	}
	tenantList, err := s.store.TenantsByIDs(ctx, append(tenantIDs, targets...))
	if err != nil {
		return nil, err
	}
	branches, err := s.store.BranchesByIDs(ctx, branchIDs)
	if err != nil {
		return nil, err
	}
	owners, err := s.store.OwnersByIDs(ctx, targets)
	if err != nil {
		return nil, err
	}
	tenants := map[string]model.Tenant{}
	names := map[string]string{}
	for _, t := range tenantList {
		tenants[t.ID], names[t.ID] = t, t.Name
	}
	for _, b := range branches {
		names[b.ID] = b.Name
	}

	out := make([]AuditEntry, len(logs))
	accountIDs := make([]string, len(logs))
	for i, l := range logs {
		e := AuditEntry{AuditLog: l, Names: map[string]string{}}
		for _, f := range slices.Concat(tenantFields, branchFields) {
			if id := metaID(l, f); names[id] != "" {
				e.Names[id] = names[id]
			}
		}
		t, ok := tenants[metaID(l, "tenant_id")]
		if !ok {
			t, ok = tenants[l.Target]
		}
		switch {
		case ok:
			e.ClientID, e.ClientName = t.AccountID, t.Name
		case metaID(l, "account_id") != "": // a deleted tenant
			e.ClientID, e.ClientName = metaID(l, "account_id"), metaID(l, "name")
		case owners[l.Target] != "":
			e.ClientID = owners[l.Target]
		default:
			e.ClientID = l.Target // an account, or no client at all
		}
		out[i], accountIDs[i] = e, e.ClientID
	}

	accountList, err := s.store.AccountsByIDs(ctx, accountIDs)
	if err != nil {
		return nil, err
	}
	accounts := map[string]model.Account{}
	for _, a := range accountList {
		accounts[a.ID] = a
	}
	for i := range out {
		e := &out[i]
		a, ok := accounts[e.ClientID]
		if !ok {
			e.ClientID = "" // nothing to open
			continue
		}
		e.ClientEmail = a.Email
		if e.ClientName == "" {
			e.ClientName = strings.TrimSpace(a.FirstName + " " + a.LastName)
		}
	}
	return out, nil
}

// metaID returns a text field of a record's meta, or "".
func metaID(l model.AuditLog, field string) string {
	id, _ := l.Meta[field].(string)
	return id
}
