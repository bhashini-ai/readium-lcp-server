// Package hosting is the container contract for the two Books services.
// Standalone and upstream development commands still use their own YAML.
package hosting

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	auth "github.com/abbot/go-http-auth"
	"github.com/readium/readium-lcp-server/config"
	"github.com/readium/readium-lcp-server/internal/database"
	"github.com/readium/readium-lcp-server/sign"
)

// Configure returns before opening a pool for health and peer probes.
func Configure(service, configFile string, productionLib bool) (managed, exit bool) {
	if os.Getenv("READIUM_MANAGED") != "1" {
		config.ReadConfig(configFile)
		log.Println("Config from " + configFile)
		return false, false
	}
	if len(os.Args) != 2 {
		log.Fatal("expected a managed service command")
	}
	if err := Load(service, productionLib); err != nil {
		log.Fatal(err)
	}
	switch os.Args[1] {
	case "health", "peer":
		if err := Probe(service, os.Args[1] == "peer"); err != nil {
			log.Fatal(err)
		}
		return true, true
	case "check":
		credential := config.Config.LsdNotifyAuth
		if service == "lsd" {
			credential = config.Config.LcpUpdateAuth
		}
		if !validCallback("/run/peer-htpasswd", credential) {
			log.Fatal("callback does not match peer htpasswd")
		}
		return true, false
	case "serve":
		return true, false
	default:
		log.Fatal("invalid managed service command")
		return true, true
	}
}

func validCallback(path string, credential config.Auth) (ok bool) {
	// The upstream file provider panics on malformed records. Never print a record.
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	if privateFile(path) != nil {
		return false
	}
	req, _ := http.NewRequest(http.MethodGet, "http://localhost", nil)
	req.SetBasicAuth(credential.Username, credential.Password)
	basic := auth.NewBasicAuthenticator("Readium", auth.HtpasswdFileProvider(path))
	return credential.Username != "" && basic.CheckAuth(req) == credential.Username
}

const (
	secrets      = "/run/readium"
	publications = "/data2/books/publications"
	public       = "https://jnanavahini.bhashini.ai"
	lcp          = "http://lcp:8989"
	lsd          = "http://lsd:8990"
	ready        = "/internal/ready"
)

// Load configures only the service being started. In particular the private
// notification URL seen by LCP must never become an LSD reader link.
func Load(service string, productionLib bool) error {
	cfg, err := settings(service, secrets, os.Getenv("READIUM_PROFILE"), productionLib)
	if err != nil {
		return err
	}
	if os.Getenv("READIUM_WRITER") == "" || os.Getenv("READIUM_DEVELOPMENT") != "" ||
		os.Getenv("READIUM_"+strings.ToUpper(service)+"_DATABASE_FILE") != secrets+"/database.url" {
		return errors.New("expected a managed PostgreSQL writer and database file")
	}
	config.Config = cfg
	return nil
}

func settings(service, dir, profile string, productionLib bool) (config.Configuration, error) {
	var c config.Configuration
	if service != "lcp" && service != "lsd" {
		return c, errors.New("invalid Readium service")
	}
	for _, name := range []string{"database.url", "htpasswd", "callback"} {
		if err := privateFile(filepath.Join(dir, name)); err != nil {
			return c, err
		}
	}
	credentials, err := os.ReadFile(filepath.Join(dir, "callback"))
	pair := strings.SplitN(strings.TrimSuffix(strings.TrimSuffix(string(credentials), "\n"), "\r"), ":", 2)
	if err != nil || len(pair) != 2 || pair[0] == "" || pair[1] == "" || strings.ContainsAny(strings.Join(pair, ""), "\r\n\x00") {
		return c, errors.New("invalid callback credential")
	}
	callback := config.Auth{Username: pair[0], Password: pair[1]}
	c.LcpServer.Port = 8989
	c.LsdServer.Port = 8990
	c.LcpServer.PublicBaseUrl = lcp
	c.LsdServer.PublicBaseUrl = public
	if service == "lsd" {
		c.LcpUpdateAuth = callback
		c.LsdServer.AuthFile = filepath.Join(dir, "htpasswd")
		c.LsdServer.LicenseLinkUrl = public + "/api/v1/licenses/{license_id}"
		c.LicenseStatus = config.LicenseStatus{Register: true, RentingDays: 60, RenewDays: 7}
		return c, nil
	}
	switch {
	case profile == "basic-test" && !productionLib:
		c.Profile = "basic"
	case profile == "1.0" && productionLib:
		c.Profile = profile
	default:
		return c, errors.New("profile does not match compiled LCP library; basic-test is for testing only")
	}
	c.LsdServer.PublicBaseUrl = lsd
	c.LsdNotifyAuth = callback
	c.LcpServer.AuthFile = filepath.Join(dir, "htpasswd")
	c.LcpServer.Resources = "/disabled-resources"
	c.Certificate.Cert = filepath.Join(dir, "signing.crt")
	c.Certificate.PrivateKey = filepath.Join(dir, "signing.key")
	c.Storage.FileSystem.Directory = publications
	c.License.Links = map[string]string{
		"status":      public + "/licenses/{license_id}/status",
		"publication": public + "/contents/{publication_id}",
		"hint":        public + "/static/hint.html",
	}
	return c, privateFile(c.Certificate.PrivateKey)
}

func privateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Mode().Perm()&0037 != 0 {
		return fmt.Errorf("expected a nonempty private file: %s", filepath.Base(path))
	}
	return nil
}

func CheckSigner(cert *tls.Certificate, expected string, now time.Time) error {
	if len(cert.Certificate) == 0 {
		return errors.New("missing signing certificate")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) ||
		fmt.Sprintf("%x", sha256.Sum256(cert.Certificate[0])) != expected {
		return errors.New("signing certificate expired, not yet valid or different from the approved identity")
	}
	if _, err = sign.NewSigner(cert); err != nil {
		return errors.New("unsupported signing identity")
	}
	return nil
}

func CheckStorage() error {
	f, err := os.Open(publications)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.IsDir() {
		return errors.New("publication store unavailable")
	}
	return nil
}

// The container health check uses loopback. A peer must authenticate, so
// verification exercises the same credentials as notification and PATCH.
func WithReadiness(next http.Handler, basic *auth.BasicAuth, check func(context.Context) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ready {
			next.ServeHTTP(w, r)
			return
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if r.Method != http.MethodGet || (!net.ParseIP(host).IsLoopback() && basic.CheckAuth(r) == "") {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if check(ctx) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func Attach(s *http.Server, basic *auth.BasicAuth, db *sql.DB, service string, signer *tls.Certificate) {
	s.Handler = WithReadiness(s.Handler, basic, func(ctx context.Context) error {
		if signer != nil {
			if err := CheckSigner(signer, os.Getenv("READIUM_SIGNER_SHA256"), time.Now()); err != nil {
				return err
			}
			if err := CheckStorage(); err != nil {
				return err
			}
		}
		return database.CheckWriter(ctx, db, service)
	})
	s.ReadHeaderTimeout = 10 * time.Second
}

// Probe is run as a short-lived process, never as another background worker.
func Probe(service string, peer bool) error {
	url := "http://127.0.0.1:8989"
	if service == "lsd" {
		url = "http://127.0.0.1:8990"
	}
	var credential config.Auth
	if peer {
		url, credential = lsd, config.Config.LsdNotifyAuth
		if service == "lsd" {
			url, credential = lcp, config.Config.LcpUpdateAuth
		}
	}
	req, err := http.NewRequest(http.MethodGet, url+ready, nil)
	if err != nil {
		return err
	}
	if peer {
		req.SetBasicAuth(credential.Username, credential.Password)
	}
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("Readium readiness endpoint unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("readiness check failed: HTTP %d", res.StatusCode)
	}
	return nil
}
