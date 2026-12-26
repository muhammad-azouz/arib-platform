package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// The console and the admin see what became of central data, and an admin
// deletes it through the real tenant service on a fake gateway.
func TestCloudData_ConsoleAndAdmin(t *testing.T) {
	s := newStack(t, true, "")
	var drops atomic.Int32
	status := atomic.Int32{}
	status.Store(500)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodDelete || r.URL.Path != "/admin/db" || string(body) != `{"db_name":"arib_x"}` {
			t.Errorf("gateway got %s %s %s", r.Method, r.URL.Path, body)
		}
		drops.Add(1)
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, `{"ok": true}`)
	}))
	t.Cleanup(gateway.Close)
	if err := s.store.UpsertShard(s.ctx, &model.Shard{ID: "shd_1", GatewayURL: gateway.URL, Status: model.ShardActive}); err != nil {
		t.Fatal(err)
	}

	id := s.want(201, "", "acc_1", "POST", "/v1/tenants", obj{"name": "متجر"})["ID"].(string)
	now := time.Now().UTC().Truncate(time.Millisecond)
	paid := now.AddDate(0, 0, -40)
	stopped := paid.AddDate(0, 0, 7)
	path := "/v2/admin/tenants/" + id + "/cloud-data/delete"
	cloud := func() obj {
		return s.want(200, "", "acc_1", "GET", "/v2/tenants/"+id+"/entitlement", nil)["cloud"].(obj)
	}

	s.admin(409, "", "POST", path, obj{})
	s.set(id, bson.D{{Key: "db_name", Value: "arib_x"}, {Key: "shard_id", Value: "shd_1"},
		{Key: "entitlement.cloud", Value: model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: paid}}})
	if c := cloud(); c["data_kept_until"] == nil || c["data_deleted"] != nil {
		t.Errorf("after sync stopped: %v", c)
	}
	s.admin(409, "", "POST", path, obj{}) // no warnings yet
	s.set(id, bson.D{{Key: "cloud_data", Value: model.CloudData{StoppedAt: stopped,
		Week: &model.CloudWarning{ClaimedAt: stopped.AddDate(0, 0, 23), SentAt: &now}, Day: &model.CloudWarning{ClaimedAt: stopped.AddDate(0, 0, 29), SentAt: &now}}}})
	list := s.admin(200, "", "GET", "/v2/admin/cloud-data", nil)["tenants"].([]any)
	if len(list) != 1 || list[0].(obj)["deletable"] != true {
		t.Fatalf("list %v", list)
	}
	s.want(403, "", "acc_1", "POST", path, obj{}) // only an admin
	if drops.Load() != 0 {
		t.Fatal("deleted too early")
	}
	// Nothing reached the gateway: nothing may look deleted afterwards.
	untouched := func(when string) {
		t.Helper()
		if tn, _ := s.store.TenantByID(s.ctx, id); tn.CloudData.DeletingAt != nil || tn.CloudData.DeletedStop != nil {
			t.Errorf("%s: %+v", when, tn.CloudData)
		}
		if l := s.admin(200, "", "GET", "/v2/admin/cloud-data", nil)["tenants"].([]any); l[0].(obj)["unfinished"] != false {
			t.Errorf("%s: listed as unfinished", when)
		}
	}
	s.set(id, bson.D{{Key: "shard_id", Value: ""}})
	s.admin(409, "", "POST", path, obj{})
	untouched("no shard")
	off := httptest.NewServer(http.NotFoundHandler())
	off.Close()
	if err := s.store.UpsertShard(s.ctx, &model.Shard{ID: "shd_off", GatewayURL: off.URL, Status: model.ShardActive}); err != nil {
		t.Fatal(err)
	}
	s.set(id, bson.D{{Key: "shard_id", Value: "shd_off"}})
	s.admin(502, "", "POST", path, obj{})
	untouched("gateway is off")
	s.set(id, bson.D{{Key: "shard_id", Value: "shd_1"}})
	s.admin(502, "", "POST", path, obj{}) // it answers, with an error
	status.Store(200)
	s.admin(200, "", "POST", path, obj{})
	s.admin(409, "", "POST", path, obj{})
	if drops.Load() != 2 {
		t.Errorf("%d calls to the gateway", drops.Load())
	}
	if c := cloud(); c["data_deleted"] != true || c["data_kept_until"] != nil || c["resync_since"] != nil {
		t.Errorf("after deleting: %v", c)
	}
	s.set(id, bson.D{{Key: "entitlement.cloud.paid_until", Value: now.AddDate(0, 1, 0)}})
	if c := cloud(); c["resync_since"] == nil || c["data_deleted"] != nil {
		t.Errorf("after renewing: %v", c)
	}
}

// noMail fails the test if anything is sent.
type noMail struct{ t *testing.T }

func (m noMail) SendCloudDataWarning(context.Context, string, string, time.Time, time.Time, int) error {
	m.t.Error("an email was sent")
	return nil
}
