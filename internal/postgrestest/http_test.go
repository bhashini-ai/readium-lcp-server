package postgrestest

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/readium/readium-lcp-server/config"
	"github.com/readium/readium-lcp-server/index"
	lcp "github.com/readium/readium-lcp-server/lcpserver/api"
	"github.com/readium/readium-lcp-server/license"
	ls "github.com/readium/readium-lcp-server/license_statuses"
	lsd "github.com/readium/readium-lcp-server/lsdserver/api"
	"github.com/readium/readium-lcp-server/transactions"
)

type gateway struct {
	lcp.Server
	idx      index.Index
	licenses license.Store
	cert     *tls.Certificate
}

func (g gateway) Index() index.Index            { return g.idx }
func (g gateway) Licenses() license.Store       { return g.licenses }
func (g gateway) Certificate() *tls.Certificate { return g.cert }

type statusServer struct {
	docs   ls.LicenseStatuses
	events transactions.Transactions
}

func (s statusServer) LicenseStatuses() ls.LicenseStatuses     { return s.docs }
func (s statusServer) Transactions() transactions.Transactions { return s.events }
func (s statusServer) GoofyMode() bool                         { return false }

func TestHTTPReplay(t *testing.T) {
	db := open(t, "lcp")
	other := open(t, "lsd")
	old := config.Config
	defer func() { config.Config = old }()
	config.Config.Profile = "basic"
	config.Config.LicenseStatus.Renew = true
	config.Config.LicenseStatus.RenewDays = 1
	config.Config.LicenseStatus.RentingDays = 10
	config.Config.LicenseStatus.Register = false
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	idx, err := index.Open(db)
	must(t, err)
	licenses, err := license.Open(db)
	must(t, err)
	docs, err := ls.Open(other)
	must(t, err)
	events, err := transactions.Open(other)
	must(t, err)
	g := gateway{idx: idx, licenses: licenses, cert: &fixture.TLS.Certificates[0]}
	s := statusServer{docs, events}
	call := func(method string, body interface{}) *http.Request {
		data, err := json.Marshal(body)
		must(t, err)
		return mux.SetURLVars(httptest.NewRequest(method, "/", bytes.NewReader(data)), map[string]string{"content_id": "http-book"})
	}
	reg := lcp.Encrypted{ContentID: "http-book", StorageMode: lcp.Storage_fs, Output: "fixture.epub", Size: 42, Checksum: "fixture", ContentKey: make([]byte, 32), ContentType: "application/epub+zip"}
	for _, expected := range []int{201, 200, 409} {
		if expected == 409 {
			reg.Output = "replacement"
		}
		w := httptest.NewRecorder()
		lcp.AddContent(w, call("PUT", reg), g)
		if w.Code != expected {
			t.Fatalf("registration %d, want %d", w.Code, expected)
		}
	}
	end := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	data := license.License{Provider: "fixture", User: license.UserInfo{ID: "reader"}, Rights: &license.UserRights{End: &end}}
	data.Encryption.UserKey.HexValue = strings.Repeat("ab", 32)
	data.Encryption.UserKey.Hint = "test"
	var id string
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		lcp.GenerateLicense(w, call("POST", data), g)
		if w.Code != 201 {
			t.Fatalf("issuance %d", w.Code)
		}
		var signed license.License
		must(t, json.Unmarshal(w.Body.Bytes(), &signed))
		if signed.ID == "" || (id != "" && id != signed.ID) || signed.Signature == nil {
			t.Fatal("missing or different license")
		}
		id = signed.ID
		select {
		case <-license.NotificationWake(licenses):
			if i != 0 {
				t.Fatal("duplicate acquisition woke dispatcher")
			}
		default:
			if i == 0 {
				t.Fatal("no wakeup after issuance")
			}
		}
	}
	found, err := license.DeliverOne(licenses, func(l license.License) int {
		w := httptest.NewRecorder()
		lsd.CreateLicenseStatusDocument(w, call("PUT", l), s)
		return w.Code
	})
	must(t, err)
	if !found {
		t.Fatal("expected notification")
	}
	unkeyed := mux.SetURLVars(call("PATCH", license.License{Rights: data.Rights}), map[string]string{"license_id": id})
	rejected := httptest.NewRecorder()
	lcp.UpdateLicense(rejected, unkeyed, g)
	if rejected.Code != http.StatusBadRequest {
		t.Fatal("accepted an unkeyed rights change")
	}
	config.Config.LicenseStatus.Renew = false
	config.Config.LicenseStatus.Return = false
	request := func(key string) *http.Request {
		return mux.SetURLVars(httptest.NewRequest("GET", "/", nil), map[string]string{"key": key, "license_id": key})
	}
	for _, handler := range []func(http.ResponseWriter, *http.Request, lsd.Server){lsd.LendingRenewal, lsd.LendingReturn} {
		w := httptest.NewRecorder()
		handler(w, request(id), s)
		if w.Code != 403 {
			t.Fatalf("disabled action returned %d", w.Code)
		}
	}
	config.Config.LicenseStatus.Renew = true
	var patches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PATCH" || r.URL.Path != "/licenses/"+id || r.Header.Get("Idempotency-Key") == "" {
			t.Error("invalid PATCH")
		}
		rec := httptest.NewRecorder()
		lcp.UpdateLicense(rec, mux.SetURLVars(r, map[string]string{"license_id": id}), g)
		if patches.Add(1) == 1 {
			w.WriteHeader(503) // The PATCH committed but LSD did not receive its success response.
			return
		}
		w.WriteHeader(rec.Code)
	}))
	defer server.Close()
	config.Config.LcpServer.PublicBaseUrl = server.URL
	for _, code := range []int{400, 503, 200, 200} {
		w := httptest.NewRecorder()
		r := mux.SetURLVars(httptest.NewRequest("PUT", "/renew?id=test&name=test", nil), map[string]string{"key": id})
		if code != 400 {
			r.Header.Set("Idempotency-Key", "same-renewal")
		}
		lsd.LendingRenewal(w, r, s)
		if code == 503 {
			checkStatusReads(t, s, id, 503)
		}
		if w.Code != code {
			t.Fatalf("renewal %d, want %d", w.Code, code)
		}
	}
	if patches.Load() != 2 {
		t.Fatalf("unexpected patch attempts %d", patches.Load())
	}
	checkStatusReads(t, s, "unknown", 404)
	w := httptest.NewRecorder()
	lsd.GetLicenseStatusDocument(w, request(id), s)
	if w.Code != 200 {
		t.Fatalf("status not restored: %d", w.Code)
	}
	saved, err := licenses.Get(id)
	must(t, err)
	ready := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		lcp.ListLicenses(w, httptest.NewRequest("GET", "/licenses?per_page=0", nil), g)
		return w
	}
	if w := ready(); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatal("expected empty readiness page")
	}
	must(t, other.Close())
	checkStatusReads(t, s, id, 503)
	must(t, db.Close())
	w = httptest.NewRecorder()
	lcp.GetLicense(w, request(id), g)
	if w.Code != 503 || strings.Contains(w.Body.String(), "database is closed") {
		t.Fatal("closed license store must return a sanitized 503")
	}
	w = httptest.NewRecorder()
	lcp.GetContent(w, call("GET", nil), g)
	if w.Code != 503 || strings.Contains(w.Body.String(), "database is closed") {
		t.Fatal("closed publication index must return a sanitized 503")
	}
	if ready().Code != 503 {
		t.Fatal("readiness accepted a closed database")
	}
	if !saved.Rights.End.Equal(end.Add(24 * time.Hour)) {
		t.Fatal("duplicate extension")
	}
}

func checkStatusReads(t *testing.T, s statusServer, id string, want int) {
	t.Helper()
	for _, handler := range []func(http.ResponseWriter, *http.Request, lsd.Server){lsd.GetLicenseStatusDocument, lsd.GetFreshLicense, lsd.ListRegisteredDevices} {
		w := httptest.NewRecorder()
		r := mux.SetURLVars(httptest.NewRequest("GET", "/", nil), map[string]string{"key": id})
		handler(w, r, s)
		if w.Code != want || strings.Contains(w.Body.String(), "database is closed") || strings.Contains(w.Body.String(), "\"active\"") {
			t.Fatalf("unsafe status response: got %d, want %d", w.Code, want)
		}
	}
}
