package postgrestest

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PATCH" || r.URL.Path != "/licenses/"+id || r.Header.Get("Idempotency-Key") == "" {
			t.Error("invalid PATCH")
		}
		lcp.UpdateLicense(w, mux.SetURLVars(r, map[string]string{"license_id": id}), g)
	}))
	defer server.Close()
	config.Config.LcpServer.PublicBaseUrl = server.URL
	for _, code := range []int{400, 200, 200} {
		w := httptest.NewRecorder()
		r := mux.SetURLVars(httptest.NewRequest("PUT", "/renew?id=test&name=test", nil), map[string]string{"key": id})
		if code == 200 {
			r.Header.Set("Idempotency-Key", "same-renewal")
		}
		lsd.LendingRenewal(w, r, s)
		if w.Code != code {
			t.Fatalf("renewal %d, want %d", w.Code, code)
		}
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
	must(t, db.Close())
	if ready().Code != 503 {
		t.Fatal("readiness accepted a closed database")
	}
	if !saved.Rights.End.Equal(end.Add(24 * time.Hour)) {
		t.Fatal("duplicate extension")
	}
}
