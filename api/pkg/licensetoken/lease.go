package licensetoken

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// leaseVersion is the "v" field of a lease. Adding a field does not change it:
// readers ignore fields they do not know.
const leaseVersion = 2

// LeaseKindPC is the only device kind that gets a lease.
const LeaseKindPC = "pc"

// Lease is the v2 token: what the tenant owns, bound to one PC. It uses the
// same key and envelope as Payload, with JSON inside instead of pipes. It has
// no expiry, so a paid PC keeps working offline.
type Lease struct {
	TenantID       string     `json:"tenantId"`
	BranchID       string     `json:"branchId"` // empty while the PC waits for its branch
	BindingID      string     `json:"bindingId"`
	Fingerprint    string     `json:"fingerprint"` // the PC's machine id
	Kind           string     `json:"kind"`
	Modules        []string   `json:"modules"`
	AribLinkSlots  int        `json:"aribLinkSlots"`
	UpdatesUntil   time.Time  `json:"updatesUntil"`
	GrantedVersion *string    `json:"grantedVersion"` // nil = none
	TrialEndsAt    *time.Time `json:"trialEndsAt"`    // nil = paid
	CloudPaidUntil *time.Time `json:"cloudPaidUntil"` // nil = no cloud
	IssuedAt       time.Time  `json:"issuedAt"`
}

type leasePayload struct {
	V int `json:"v"`
	Lease
}

// SignLease returns the encoded, signed v2 token for the lease.
func (s *Signer) SignLease(l Lease) (string, error) {
	if l.Modules == nil {
		l.Modules = []string{} // [] on the wire, never null
	}
	raw, err := json.Marshal(leasePayload{V: leaseVersion, Lease: l})
	if err != nil {
		return "", fmt.Errorf("encode lease: %w", err)
	}
	// Legacy tokens split on "|", and the fingerprint is whatever the client
	// sent. Escaping it means a lease can never be read as a legacy token.
	raw = bytes.ReplaceAll(raw, []byte("|"), []byte(`\u007c`))
	return s.seal(raw)
}

// VerifyLease checks the signature on a v2 token and decodes it. It does not
// check the machine binding or any date — callers decide policy.
func (s *Signer) VerifyLease(token string) (Lease, error) {
	raw, err := s.open(token)
	if err != nil {
		return Lease{}, err
	}
	var p leasePayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Lease{}, fmt.Errorf("decode lease: %w", err)
	}
	if p.V != leaseVersion {
		return Lease{}, fmt.Errorf("unsupported lease version: %d", p.V)
	}
	return p.Lease, nil
}
