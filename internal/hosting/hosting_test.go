package hosting

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	auth "github.com/abbot/go-http-auth"
	"golang.org/x/crypto/bcrypt"
)

func TestServiceIsolation(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("database.url", "fixture")
	write("callback", "notification:synthetic:password\n")
	hashed, err := bcrypt.GenerateFromPassword([]byte("synthetic:password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	write("htpasswd", "notification:"+string(hashed)+"\n")
	status, err := settings("lsd", dir, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if status.Certificate.PrivateKey != "" || status.Storage.FileSystem.Directory != "" ||
		status.LsdServer.PublicBaseUrl != public || status.LcpServer.PublicBaseUrl != lcp ||
		status.LsdServer.LicenseLinkUrl != public+"/api/v1/licenses/{license_id}" ||
		!status.LicenseStatus.Register || status.LicenseStatus.Renew || status.LicenseStatus.Return {
		t.Fatal("LSD secrets, links or policy changed")
	}
	if _, err := settings("lcp", dir, "basic-test", false); err == nil {
		t.Fatal("missing key accepted")
	}
	write("signing.key", "fixture")
	for _, profile := range []string{"", "1.0", "basic"} {
		if _, err := settings("lcp", dir, profile, false); err == nil {
			t.Fatal("implicit or unsupported profile", profile)
		}
	}
	issuer, err := settings("lcp", dir, "basic-test", false)
	if err != nil {
		t.Fatal(err)
	}
	if issuer.LsdServer.PublicBaseUrl != lsd || issuer.Profile != "basic" || issuer.Storage.FileSystem.Directory != publications ||
		!strings.HasPrefix(issuer.License.Links["status"], public+"/licenses/") ||
		!strings.HasPrefix(issuer.License.Links["publication"], public+"/contents/") {
		t.Fatal("issuer endpoints changed")
	}
	if !validCallback(issuer.LcpServer.AuthFile, issuer.LsdNotifyAuth) {
		t.Fatal("callback rejected")
	}
	wrong := issuer.LsdNotifyAuth
	wrong.Password = "different"
	if validCallback(issuer.LcpServer.AuthFile, wrong) {
		t.Fatal("wrong callback accepted")
	}
	write("htpasswd", "invalid")
	if validCallback(issuer.LcpServer.AuthFile, issuer.LsdNotifyAuth) {
		t.Fatal("malformed record accepted")
	}
	if err := os.Chmod(filepath.Join(dir, "callback"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := settings("lsd", dir, "", false); err == nil {
		t.Fatal("world-readable secret accepted")
	}
}

func TestApprovedSigner(t *testing.T) {
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	cert := &s.TLS.Certificates[0]
	expected := fmt.Sprintf("%x", sha256.Sum256(cert.Certificate[0]))
	now := s.Certificate().NotBefore.Add(time.Hour)
	if err := CheckSigner(cert, expected, now); err != nil {
		t.Fatal(err)
	}
	if CheckSigner(cert, "", now) == nil || CheckSigner(cert, expected, s.Certificate().NotAfter) == nil ||
		CheckSigner(cert, expected, s.Certificate().NotBefore.Add(-time.Second)) == nil {
		t.Fatal("unapproved or out-of-date identity accepted")
	}
}

func TestReadiness(t *testing.T) {
	hashed, err := bcrypt.GenerateFromPassword([]byte("test"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	basic := auth.NewBasicAuthenticator("test", func(user, realm string) string { return string(hashed) })
	var failure error
	calls := 0
	handler := WithReadiness(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(202) }), basic, func(ctx context.Context) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded check")
		}
		return failure
	})
	probe := func(addr, path, password string, want int) {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.RemoteAddr = addr
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		if password != "" {
			req.SetBasicAuth("callback", password)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want || w.Body.Len() != 0 && want != 404 {
			t.Fatalf("got %d; want %d", w.Code, want)
		}
	}
	probe("192.0.2.1:12", "/licenses", "", 202)
	probe("192.0.2.1:12", ready, "", 404)
	probe("192.0.2.1:12", ready, "wrong", 404)
	probe("192.0.2.1:12", ready, "test", 204)
	probe("127.0.0.1:12", ready, "", 204)
	failure = errors.New("private error")
	probe("127.0.0.1:12", ready, "", 503)
	if calls != 3 {
		t.Fatal("unexpected readiness query count")
	}
}
