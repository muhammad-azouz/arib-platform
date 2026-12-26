// Package migrate moves customers from the old license system (License, Device,
// Bill) to Tenant.Entitlement (tasks/spec-license-redesign.md, "Migration").
//
// Read and Build make a plan and write nothing. Migrator carries one out.
package migrate

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Snapshot is what the plan is made from, exactly as stored.
type Snapshot struct {
	Accounts      []model.Account
	Licenses      []model.License
	Devices       []model.Device
	Tenants       []model.Tenant
	Companies     []model.Company
	Branches      []model.Branch
	BranchDevices []model.BranchDevice
	Bills         []model.Bill
	Members       []model.TenantMember

	// Problems are documents that could not be read or make no sense.
	Problems []Problem
	// UnknownFields counts the documents with a field the code does not know, by
	// "collection.field". They are read without it.
	UnknownFields map[string]int
}

// Problem is a document the migration does not understand.
type Problem struct {
	Collection, ID string
	Text           string
	// AccountID and TenantID say whose it is, as far as that is known. That
	// customer is not migrated.
	AccountID, TenantID string
}

// Read loads everything.
func Read(ctx context.Context, st *mongostore.Store) (*Snapshot, error) {
	s := &Snapshot{UnknownFields: map[string]int{}}
	all := bson.D{}
	return s, s.load(ctx, st, all, all, all, all)
}

// ReadAccount loads what belongs to one account.
func ReadAccount(ctx context.Context, st *mongostore.Store, accountID string) (*Snapshot, error) {
	s := &Snapshot{UnknownFields: map[string]int{}}
	own := bson.D{{Key: "account_id", Value: accountID}}
	tenants, err := st.TenantsByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	ids := bson.A{newTenantID(accountID)} // may have parts of a migration that stopped
	for _, t := range tenants {
		ids = append(ids, t.ID)
	}
	return s, s.load(ctx, st, bson.D{{Key: "_id", Value: accountID}}, own, own,
		bson.D{{Key: "tenant_id", Value: bson.D{{Key: "$in", Value: ids}}}})
}

func (s *Snapshot) load(ctx context.Context, st *mongostore.Store, accounts, licenses, tenants, ofTenant bson.D) error {
	return firstError(
		func() error { return read(ctx, s, st.Accounts, accounts, &s.Accounts) },
		func() error { return read(ctx, s, st.Licenses, licenses, &s.Licenses) },
		func() error { return read(ctx, s, st.Devices, licenses, &s.Devices) },
		func() error { return read(ctx, s, st.Tenants, tenants, &s.Tenants) },
		func() error { return read(ctx, s, st.Companies, ofTenant, &s.Companies) },
		func() error { return read(ctx, s, st.Branches, ofTenant, &s.Branches) },
		func() error { return read(ctx, s, st.BranchDevices, ofTenant, &s.BranchDevices) },
		func() error { return read(ctx, s, st.Bills, ofTenant, &s.Bills) },
		func() error { return read(ctx, s, st.TenantMembers, ofTenant, &s.Members) },
	)
}

func firstError(steps ...func() error) error {
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// read decodes documents one by one, so that one bad document becomes a Problem
// and does not hide or stop the rest.
func read[T any](ctx context.Context, s *Snapshot, coll *mongo.Collection, filter bson.D, out *[]T) error {
	cur, err := coll.Find(ctx, filter)
	if err != nil {
		return fmt.Errorf("read %s: %w", coll.Name(), err)
	}
	defer cur.Close(ctx)
	known := fields(reflect.TypeFor[T]())
	for cur.Next(ctx) {
		var v T
		if err := bson.Unmarshal(cur.Current, &v); err != nil {
			s.Problems = append(s.Problems, Problem{
				Collection: coll.Name(), ID: text(cur.Current, "_id"), Text: "cannot be read: " + err.Error(),
				AccountID: text(cur.Current, "account_id"), TenantID: text(cur.Current, "tenant_id"),
			})
			continue
		}
		elements, err := cur.Current.Elements()
		if err != nil {
			return fmt.Errorf("read %s: %w", coll.Name(), err)
		}
		for _, e := range elements {
			if !slices.Contains(known, e.Key()) {
				s.UnknownFields[coll.Name()+"."+e.Key()]++
			}
		}
		*out = append(*out, v)
	}
	return cur.Err()
}

func fields(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("bson"), ",")
		out = append(out, name)
	}
	return out
}

func text(raw bson.Raw, key string) string {
	v := raw.Lookup(key)
	if s, ok := v.StringValueOK(); ok {
		return s
	}
	if v.IsZero() {
		return ""
	}
	return v.String()
}
