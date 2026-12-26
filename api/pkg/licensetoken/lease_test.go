package licensetoken

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// testdata/lease_v2.token is a fixed lease for the desktop's tests (T176),
// signed with testdata/lease_v2_test_key.xml, a key that signs nothing else.
func readTestdata(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

func leaseSigner(t *testing.T) *Signer {
	t.Helper()
	s, err := NewSigner(readTestdata(t, "lease_v2_test_key.xml"))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	return s
}

func fullLease() Lease {
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	granted, trial, cloud := "2.20.1", day(2026, 12, 27), day(2027, 6, 20)
	return Lease{
		TenantID:       "tnt_SAMPLE",
		BranchID:       "1d5f0c33-9d3a-7b21-a000-000000000001",
		BindingID:      "bdv_SAMPLE",
		Fingerprint:    "sample-machine-1",
		Kind:           LeaseKindPC,
		Modules:        []string{"bills", "customers", "inventory"},
		AribLinkSlots:  2,
		UpdatesUntil:   day(2027, 12, 20),
		GrantedVersion: &granted,
		TrialEndsAt:    &trial,
		CloudPaidUntil: &cloud,
		IssuedAt:       day(2026, 12, 20),
	}
}

func TestLeaseRoundTrip(t *testing.T) {
	s := leaseSigner(t)
	paid := fullLease()
	paid.BranchID, paid.GrantedVersion, paid.TrialEndsAt, paid.CloudPaidUntil = "", nil, nil, nil

	for name, in := range map[string]Lease{"every field": fullLease(), "paid, no cloud, no branch yet": paid} {
		t.Run(name, func(t *testing.T) {
			tok, err := s.SignLease(in)
			if err != nil {
				t.Fatalf("SignLease: %v", err)
			}
			out, err := s.VerifyLease(tok)
			if err != nil {
				t.Fatalf("VerifyLease: %v", err)
			}
			if !reflect.DeepEqual(out, in) {
				t.Fatalf("lease changed:\nin  %+v\nout %+v", in, out)
			}
		})
	}
}

// A new struct field that is left out of fullLease would make the round trip
// above pass without testing it.
func TestFullLeaseSetsEveryField(t *testing.T) {
	v := reflect.ValueOf(fullLease())
	for i := range v.NumField() {
		if v.Field(i).IsZero() {
			t.Errorf("fullLease leaves %s empty", v.Type().Field(i).Name)
		}
	}
}

// The committed sample must stay exactly what SignLease produces: if this
// fails, the wire format changed and released desktops may not read it.
func TestLeaseSample(t *testing.T) {
	s := leaseSigner(t)
	sample := readTestdata(t, "lease_v2.token")

	out, err := s.VerifyLease(sample)
	if err != nil {
		t.Fatalf("VerifyLease: %v", err)
	}
	if !reflect.DeepEqual(out, fullLease()) {
		t.Fatalf("sample = %+v, want %+v", out, fullLease())
	}
	tok, err := s.SignLease(fullLease())
	if err != nil {
		t.Fatal(err)
	}
	if tok != sample {
		t.Fatalf("wire format changed:\nsample %s\nnow    %s", sample, tok)
	}
}

func TestLeaseJSONShape(t *testing.T) {
	tok, err := leaseSigner(t).SignLease(Lease{TenantID: "tnt_1", Kind: LeaseKindPC})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Split(tok, ".")[0])
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	const zero = "0001-01-01T00:00:00Z"
	want := map[string]any{
		"v": 2.0, "tenantId": "tnt_1", "branchId": "", "bindingId": "", "fingerprint": "",
		"kind": "pc", "modules": []any{}, "aribLinkSlots": 0.0, "updatesUntil": zero,
		"grantedVersion": nil, "trialEndsAt": nil, "cloudPaidUntil": nil, "issuedAt": zero,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload = %v, want %v", got, want)
	}
}

func TestVerifyLeaseRejects(t *testing.T) {
	s := leaseSigner(t)
	good, err := s.SignLease(fullLease())
	if err != nil {
		t.Fatal(err)
	}
	payload, sig, _ := strings.Cut(good, ".")
	raw, _ := base64.StdEncoding.DecodeString(payload)
	edited := strings.Replace(string(raw), `"aribLinkSlots":2`, `"aribLinkSlots":9`, 1)
	if edited == string(raw) {
		t.Fatal("test did not change the payload")
	}
	seal := func(raw string) string {
		t.Helper()
		tok, err := s.seal([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	legacy, err := s.Sign(Payload{MachineID: "m", Features: "v1:sales", LicenseID: "lic_1"})
	if err != nil {
		t.Fatal(err)
	}

	for name, tok := range map[string]string{
		"changed payload":    base64.StdEncoding.EncodeToString([]byte(edited)) + "." + sig,
		"no signature":       payload,
		"legacy pipe token":  legacy,
		"missing version":    seal(`{"tenantId":"tnt_1"}`),
		"unknown version":    seal(`{"v":3,"tenantId":"tnt_1"}`),
		"data after payload": seal(`{"v":2}|v1:sales`),
	} {
		if out, err := s.VerifyLease(tok); err == nil {
			t.Errorf("%s: accepted as %+v", name, out)
		}
	}
}

func TestVerifyLeaseIgnoresUnknownFields(t *testing.T) {
	s := leaseSigner(t)
	tok, err := s.seal([]byte(`{"v":2,"tenantId":"tnt_1","addedLater":{"x":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.VerifyLease(tok)
	if err != nil || out.TenantID != "tnt_1" {
		t.Fatalf("lease = %+v, err = %v", out, err)
	}
}

// The machine id comes from the client. One written to look like the pipe
// format must not turn a lease into a valid legacy token.
func TestLeaseIsNeverALegacyToken(t *testing.T) {
	s := leaseSigner(t)
	l := fullLease()
	l.Fingerprint = "m|v1:sales|2099-01-01T00:00:00Z|2099-01-01T00:00:00Z|lic_1"
	tok, err := s.SignLease(l)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := s.Verify(tok); err == nil {
		t.Fatalf("legacy Verify accepted a lease: %+v", p)
	}
	if out, err := s.VerifyLease(tok); err != nil || out.Fingerprint != l.Fingerprint {
		t.Fatalf("fingerprint = %q, err = %v", out.Fingerprint, err)
	}
}
