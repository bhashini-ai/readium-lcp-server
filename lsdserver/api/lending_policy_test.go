package apilsd

import (
	"testing"
	"time"

	"github.com/readium/readium-lcp-server/config"
	"github.com/readium/readium-lcp-server/license"
	ls "github.com/readium/readium-lcp-server/license_statuses"
)

func TestLendingPolicy(t *testing.T) {
	old := config.Config
	defer func() { config.Config = old }()
	policy := &config.Config.LicenseStatus
	policy.Register = false
	policy.Return = true
	policy.Renew = true
	policy.RentingDays = 7
	now := time.Now().UTC()
	end := now.Add(time.Hour)
	l := license.License{ID: "loan", Issued: now, Rights: &license.UserRights{End: &end}}
	var doc ls.LicenseStatus
	links := func() map[string]bool {
		makeLinks(&doc)
		result := map[string]bool{}
		for _, link := range doc.Links {
			result[link.Rel] = true
		}
		return result
	}
	makeLicenseStatus(l, &doc)
	if !links()["renew"] || !links()["return"] || !doc.PotentialRights.End.Equal(now.Add(7*24*time.Hour)) {
		t.Fatal("missing loan rights")
	}
	policy.Renew = false
	if links()["renew"] || doc.PotentialRights != nil {
		t.Fatal("disabled renewal disclosed old rights")
	}
	makeLicenseStatus(l, &doc)
	if doc.CurrentEndLicense == nil || doc.PotentialRights != nil || !links()["return"] {
		t.Fatal("return-only loan")
	}
	policy.Renew = true
	policy.RentingDays = 0
	makeLicenseStatus(l, &doc)
	if doc.PotentialRights != nil || links()["renew"] {
		t.Fatal("no renewal period")
	}
	policy.RentingDays = 7
	l.Rights.End = nil
	makeLicenseStatus(l, &doc)
	if doc.PotentialRights != nil || links()["renew"] || links()["return"] {
		t.Fatal("purchase advertised loan actions")
	}
}
