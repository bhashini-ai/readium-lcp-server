package postgrestest

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/readium/readium-lcp-server/index"
	"github.com/readium/readium-lcp-server/internal/database"
	"github.com/readium/readium-lcp-server/license"
	ls "github.com/readium/readium-lcp-server/license_statuses"
	"github.com/readium/readium-lcp-server/status"
	"github.com/readium/readium-lcp-server/transactions"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, service string) *sql.DB {
	dir := os.Getenv("READIUM_TEST_SOCKET")
	if dir == "" {
		t.Skip("run bash scripts/test-postgres.sh")
	}
	if !strings.HasPrefix(dir, "/tmp/readium-test.") {
		t.Fatal("expected private test socket")
	}
	secret := t.TempDir() + "/database"
	dsn := "postgres://" + service + "_app@/readium_" + service + "?host=" + url.QueryEscape(dir) + "&sslmode=disable"
	must(t, os.WriteFile(secret, []byte(dsn), 0600))
	t.Setenv("READIUM_"+strings.ToUpper(service)+"_DATABASE_FILE", secret)
	db, err := database.Open(service, "")
	must(t, err)
	t.Cleanup(func() { db.Close() })
	if db.Stats().MaxOpenConnections != 12 {
		t.Fatal("unexpected connection cap")
	}
	var bounded bool
	must(t, db.QueryRow(`SELECT current_setting('statement_timeout')::interval = interval '15 seconds'
		AND current_setting('lock_timeout')::interval = interval '3 seconds'
		AND current_setting('idle_in_transaction_session_timeout')::interval = interval '15 seconds'`).Scan(&bounded))
	if !bounded {
		t.Fatal("driver did not apply PostgreSQL timeouts")
	}
	return db
}

func concurrent(t *testing.T, f func(int) error) {
	t.Helper()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if err := f(n); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
}

func TestTwoInstances(t *testing.T) {
	lcp := [2]*sql.DB{open(t, "lcp"), open(t, "lcp")}
	lsd := [2]*sql.DB{open(t, "lsd"), open(t, "lsd")}
	var idx [2]index.Index
	var licenses [2]license.Store
	var docs [2]ls.LicenseStatuses
	var events [2]transactions.Transactions
	var err error
	for n := range lcp {
		idx[n], err = index.Open(lcp[n])
		must(t, err)
		licenses[n], err = license.Open(lcp[n])
		must(t, err)
		docs[n], err = ls.Open(lsd[n])
		must(t, err)
		events[n], err = transactions.Open(lsd[n])
		must(t, err)
	}
	book := index.Content{ID: "book", EncryptionKey: []byte{0, 255, 1}, Location: "book.epub", Length: 42, Type: "application/epub+zip", Sha256: "fixture"}
	concurrent(t, func(n int) error { return idx[n%2].Add(book) })
	changed := book
	changed.Location = "other"
	if idx[0].Update(changed) != database.ErrConflict {
		t.Fatal("allowed replacement")
	}
	now := time.Now().Truncate(time.Second).UTC().Add(time.Minute)
	end := now.Add(time.Hour)
	input := license.License{Issued: now, Provider: "provider", ContentID: book.ID, User: license.UserInfo{ID: "reader"}, Rights: &license.UserRights{End: &end}}
	var ids [16]string
	concurrent(t, func(n int) error {
		req := input
		req.ID = fmt.Sprint("candidate-", n)
		saved, err := license.Issue(licenses[n%2], req, "")
		ids[n] = saved.ID
		return err
	})
	id := ids[0]
	for _, v := range ids {
		if v == "" || v != id {
			t.Fatal("duplicate acquisition")
		}
	}
	changedRequest := input
	changedRequest.ID = "different"
	changedRequest.Rights = &license.UserRights{}
	if _, err = license.Issue(licenses[0], changedRequest, ""); err != database.ErrConflict {
		t.Fatal("changed rights accepted", err)
	}
	for n := range licenses {
		var next func() (license.LicenseReport, error)
		if n == 0 {
			next = licenses[0].ListAll(1, 0)
		} else {
			next = licenses[1].ListByContentID(book.ID, 1, 0)
		}
		row, err := next()
		must(t, err)
		if row.ID != id {
			t.Fatal("wrong license")
		}
		if _, err = next(); err != license.ErrNotFound {
			t.Fatal("unexpected row", err)
		}
	}
	if _, err = licenses[0].ListAll(0, 0)(); err != license.ErrNotFound {
		t.Fatal("nonempty readiness page", err)
	}
	var notification license.License
	found, err := license.DeliverOne(licenses[0], func(l license.License) int { notification = l; return 503 })
	if !found || err == nil || notification.ID != id {
		t.Fatal("lost notification")
	}
	_, err = lcp[0].Exec("UPDATE status_notification SET retry_at=now()")
	must(t, err)
	count := 0
	initial := ls.LicenseStatus{LicenseRef: id, Status: status.STATUS_READY, DeviceCount: &count, Updated: &ls.Updated{License: &now, Status: &now}, CurrentEndLicense: &end}
	found, err = license.DeliverOne(licenses[1], func(l license.License) int {
		if !l.Rights.End.Equal(end) || l.User.ID != "" {
			t.Error("invalid notification")
		}
		if err := docs[0].Add(initial); err != nil {
			t.Error(err)
		}
		return 201
	})
	must(t, err)
	if !found {
		t.Fatal("notification not recovered")
	}
	original, err := docs[0].GetByLicenseID(id)
	must(t, err)
	concurrent(t, func(n int) error {
		snapshot := *original
		return ls.Register(docs[n%2], &snapshot, transactions.Event{DeviceId: fmt.Sprint(n % 4), DeviceName: "fixture", Timestamp: now})
	})
	must(t, docs[1].Add(initial))
	active, err := docs[1].GetByID(original.ID)
	must(t, err)
	if active.Status != status.STATUS_ACTIVE || *active.DeviceCount != 4 {
		t.Fatal("lost or duplicated device registration")
	}
	if err := docs[0].Update(*original); err != database.ErrConflict {
		t.Fatal("stale update succeeded")
	}
	if d, err := events[1].CheckDeviceStatus(active.ID, "0"); err != nil || d != "register" {
		t.Fatal(d, err)
	}
	devices := events[0].ListRegisteredDevices(active.ID)
	for i := 0; i < 4; i++ {
		_, err = devices()
		must(t, err)
	}
	if _, err = devices(); err != transactions.ErrNotFound {
		t.Fatal("extra devices")
	}
	list := docs[1].List(4, 1, 0)
	_, err = list()
	must(t, err)
	if _, err = list(); err != ls.ErrNotFound {
		t.Fatal("unexpected status")
	}
	ev := transactions.Event{DeviceId: "0", DeviceName: "fixture", Timestamp: now}
	until := end.Add(time.Hour)
	var op string
	err = ls.Change(docs[0], active, ev, status.EVENT_RENEWED_INT, until, "renew", func(to time.Time, ref, key string) error {
		op = key
		must(t, license.PatchEnd(licenses[0], ref, key, to))
		return fmt.Errorf("lost response")
	})
	if err == nil {
		t.Fatal("accepted unconfirmed patch")
	}
	if _, err := docs[1].GetByID(active.ID); err != database.ErrUnavailable {
		t.Fatal("second host served a pending status by ID")
	}
	if _, err := docs[1].GetByLicenseID(id); err != database.ErrUnavailable {
		t.Fatal("second host served a pending status by reference")
	}
	if _, err := docs[1].List(4, 1, 0)(); err != database.ErrUnavailable {
		t.Fatal("status list served a pending status")
	}
	if err := ls.Register(docs[1], active, ev); err != database.ErrConflict {
		t.Fatal("pending operation not protected")
	}
	_, err = lsd[0].Exec("UPDATE rights_change SET retry_at=now()")
	must(t, err)
	patch := func(to time.Time, ref, key string) error { return license.PatchEnd(licenses[1], ref, key, to) }
	found, err = ls.RecoverOne(docs[1], patch)
	must(t, err)
	if !found {
		t.Fatal("missing recovery")
	}
	renewed, err := docs[1].GetByLicenseID(id)
	must(t, err)
	if !renewed.CurrentEndLicense.Equal(until) {
		t.Fatal("wrong renewed end")
	}
	must(t, ls.Change(docs[0], renewed, ev, status.EVENT_RENEWED_INT, until, "renew", patch))
	renewed.Status = status.STATUS_REVOKED
	must(t, ls.Change(docs[0], renewed, ev, status.STATUS_REVOKED_INT, now, "revoke", patch))
	must(t, license.PatchEnd(licenses[0], id, op, until))
	if license.PatchEnd(licenses[0], id, op, now) != database.ErrConflict {
		t.Fatal("accepted changed PATCH")
	}
	l, err := licenses[0].Get(id)
	must(t, err)
	if !l.Rights.End.Equal(now) {
		t.Fatal("delayed renewal undid revocation")
	}
	if latest, err := events[0].CheckDeviceStatus(active.ID, "0"); err != nil || latest != "revoke" {
		t.Fatal("same-time events must use the latest event ID", latest, err)
	}
	var prev int
	history := events[1].GetByLicenseStatusId(active.ID)
	for i := 0; i < 6; i++ {
		event, err := history()
		must(t, err)
		if event.ID <= prev {
			t.Fatal("same-time events out of order")
		}
		prev = event.ID
	}
	if _, err = history(); err != transactions.ErrNotFound {
		t.Fatal("duplicate history")
	}
}
