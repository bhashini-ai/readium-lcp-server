// Copyright 2020 Readium Foundation. All rights reserved.
// Use of this source code is governed by a BSD-style license
// that can be found in the LICENSE file exposed on Github (readium) in the project repository.

package licensestatuses

import (
	"database/sql"
	"errors"
	"github.com/readium/readium-lcp-server/internal/database"
	"log"
	"time"

	"github.com/readium/readium-lcp-server/config"
	"github.com/readium/readium-lcp-server/status"
)

// ErrNotFound is license status not found
var ErrNotFound = errors.New("license Status not found")

// LicenseStatuses is an interface
type LicenseStatuses interface {
	GetByID(id int) (*LicenseStatus, error)
	Add(ls LicenseStatus) error
	List(deviceLimit int64, limit int64, offset int64) func() (LicenseStatus, error)
	GetByLicenseID(id string) (*LicenseStatus, error)
	Update(ls LicenseStatus) error
}

type dbLicenseStatuses struct {
	db               database.DB
	dbGet            *sql.Stmt
	dbList           *sql.Stmt
	dbGetByLicenseID *sql.Stmt
}

// Get retrieves a license status by id
func (i dbLicenseStatuses) GetByID(id int) (*LicenseStatus, error) {
	var statusDB int64
	ls := LicenseStatus{}

	var potentialRightsEnd *time.Time
	var licenseUpdate *time.Time
	var statusUpdate *time.Time

	row := i.dbGet.QueryRow(id)
	dest := []interface{}{&ls.ID, &statusDB, &licenseUpdate, &statusUpdate, &ls.DeviceCount, &potentialRightsEnd, &ls.LicenseRef, &ls.CurrentEndLicense}
	if i.db.Postgres {
		dest = append(dest, &ls.Revision)
	}
	err := row.Scan(dest...)

	if err == nil {
		status.GetStatus(statusDB, &ls.Status)

		ls.Updated = new(Updated)

		if (potentialRightsEnd != nil) && (!(*potentialRightsEnd).IsZero()) {
			ls.PotentialRights = new(PotentialRights)
			ls.PotentialRights.End = potentialRightsEnd
		}

		ls.Updated.Status = statusUpdate
		ls.Updated.License = licenseUpdate
		// fix an issue with clients which test that the date of last update of the license
		// is after the date of creation of the X509 certificate.
		// Associated with a fix to the license server.
		if config.Config.LcpServer.CertDate != "" {
			certDate, err := time.Parse("2006-01-02", config.Config.LcpServer.CertDate)
			if err == nil {
				if ls.Updated.License == nil || ls.Updated.License.Before(certDate) {
					ls.Updated.License = &certDate
				}
			}
		}
	} else {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
	}

	return &ls, err
}

// Add adds license status to database
func (i dbLicenseStatuses) Add(ls LicenseStatus) error {

	statusDB, err := status.SetStatus(ls.Status)
	if err == nil {
		var end *time.Time
		end = nil
		if ls.PotentialRights != nil && ls.PotentialRights.End != nil && !(*ls.PotentialRights.End).IsZero() {
			end = ls.PotentialRights.End
		}
		if i.db.Postgres {
			if ls.LicenseRef == "" || ls.Updated.License == nil || ls.Updated.License.IsZero() {
				return database.ErrConflict
			}
			var id int
			err = i.db.QueryRow(`INSERT INTO license_status(status,license_updated,status_updated,device_count,potential_rights_end,license_ref,rights_end,original_issued,original_end)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$2,$7)
 ON CONFLICT (license_ref) DO UPDATE SET license_ref=excluded.license_ref
 WHERE license_status.original_issued=excluded.original_issued
 AND license_status.original_end IS NOT DISTINCT FROM excluded.original_end RETURNING id`,
				statusDB, ls.Updated.License, ls.Updated.Status, ls.DeviceCount, end, ls.LicenseRef, ls.CurrentEndLicense).Scan(&id)
			if err == sql.ErrNoRows {
				return database.ErrConflict
			}
			if err != nil {
				return database.ErrUnavailable
			}
			return nil
		}
		_, err = i.db.Exec(`INSERT INTO license_status
		(status, license_updated, status_updated, device_count, potential_rights_end, license_ref,  rights_end)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			statusDB, ls.Updated.License, ls.Updated.Status, ls.DeviceCount, end, ls.LicenseRef, ls.CurrentEndLicense)
	}

	return err
}

// List gets license statuses which have devices count more than devices limit
// input parameters: limit - how many license statuses need to get, offset - from what position need to start
func (i dbLicenseStatuses) List(deviceLimit int64, limit int64, offset int64) func() (LicenseStatus, error) {

	var rows *sql.Rows
	var err error
	driver := i.db.Driver(config.Config.LsdServer.Database)
	if driver == "mssql" {
		rows, err = i.dbList.Query(deviceLimit, offset, limit)
	} else {
		rows, err = i.dbList.Query(deviceLimit, limit, offset)
	}
	if err != nil {
		return func() (LicenseStatus, error) { return LicenseStatus{}, err }
	}

	return func() (LicenseStatus, error) {
		var statusDB int64
		var err error

		ls := LicenseStatus{}
		ls.Updated = new(Updated)
		if rows.Next() {
			err = rows.Scan(&ls.ID, &statusDB, &ls.Updated.License, &ls.Updated.Status, &ls.DeviceCount, &ls.LicenseRef)

			if err == nil {
				status.GetStatus(statusDB, &ls.Status)
			}
		} else {
			err = rows.Err()
			rows.Close()
			if err == nil {
				err = ErrNotFound
			}
		}
		return ls, err
	}
}

// GetByLicenseID gets license status by license id (uuid)
func (i dbLicenseStatuses) GetByLicenseID(licenseID string) (*LicenseStatus, error) {
	var statusDB int64
	ls := LicenseStatus{}

	var potentialRightsEnd *time.Time
	var licenseUpdate *time.Time
	var statusUpdate *time.Time

	row := i.dbGetByLicenseID.QueryRow(licenseID)
	dest := []interface{}{&ls.ID, &statusDB, &licenseUpdate, &statusUpdate, &ls.DeviceCount, &potentialRightsEnd, &ls.LicenseRef, &ls.CurrentEndLicense}
	if i.db.Postgres {
		dest = append(dest, &ls.Revision)
	}
	err := row.Scan(dest...)

	if err == nil {
		status.GetStatus(statusDB, &ls.Status)

		ls.Updated = new(Updated)

		if (potentialRightsEnd != nil) && (!(*potentialRightsEnd).IsZero()) {
			ls.PotentialRights = new(PotentialRights)
			ls.PotentialRights.End = potentialRightsEnd
		}

		ls.Updated.Status = statusUpdate
		ls.Updated.License = licenseUpdate
		// fix an issue with clients which test that the date of last update of the license
		// is after the date of creation of the X509 certificate.
		// Associated with a fix to the license server.
		if config.Config.LcpServer.CertDate != "" {
			certDate, err := time.Parse("2006-01-02", config.Config.LcpServer.CertDate)
			if err == nil {
				if ls.Updated.License == nil || ls.Updated.License.Before(certDate) {
					ls.Updated.License = &certDate
				}
			}
		}
	} else {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
	}

	return &ls, err
}

// Update updates a license status
func (i dbLicenseStatuses) Update(ls LicenseStatus) error {

	statusInt, err := status.SetStatus(ls.Status)
	if err != nil {
		return err
	}

	var potentialRightsEnd *time.Time

	if ls.PotentialRights != nil && ls.PotentialRights.End != nil && !(*ls.PotentialRights.End).IsZero() {
		potentialRightsEnd = ls.PotentialRights.End
	}

	if i.db.Postgres {
		tx, err := i.lock(ls)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err = checkPending(tx, ls.ID); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE license_status SET status=$1,license_updated=$2,status_updated=$3,device_count=$4,potential_rights_end=$5,rights_end=$6,revision=revision+1 WHERE id=$7", statusInt, ls.Updated.License, ls.Updated.Status, ls.DeviceCount, potentialRightsEnd, ls.CurrentEndLicense, ls.ID)
		if err != nil || tx.Commit() != nil {
			return database.ErrUnavailable
		}
		return nil
	}
	var result sql.Result
	result, err = i.db.Exec(`UPDATE license_status SET status=?, license_updated=?, status_updated=?, 
	device_count=?,potential_rights_end=?, rights_end=?  WHERE id=?`,
		statusInt, ls.Updated.License, ls.Updated.Status, ls.DeviceCount, potentialRightsEnd, ls.CurrentEndLicense, ls.ID)

	if err == nil {
		if r, _ := result.RowsAffected(); r == 0 {
			return ErrNotFound
		}
	}
	return err
}

// Open defines scripts for queries & create table license_status if it does not exist
func Open(raw *sql.DB) (l LicenseStatuses, err error) {
	db := database.Wrap(raw)

	driver := db.Driver(config.Config.LsdServer.Database)

	// if sqlite, create the license table if it does not exist
	if driver == "sqlite3" {
		_, err = db.Exec(tableDef)
		if err != nil {
			log.Println("Error creating license_status table")
			return
		}
	}

	fields := "id,status,license_updated,status_updated,device_count,potential_rights_end,license_ref,rights_end"
	if db.Postgres {
		fields += ",revision"
	}
	dbGet, err := db.Prepare("SELECT " + fields + " FROM license_status WHERE id = ?")
	if err != nil {
		return
	}

	var dbList *sql.Stmt
	if driver == "mssql" {
		dbList, err = db.Prepare(`SELECT id, status, license_updated, status_updated, device_count, license_ref FROM license_status WHERE device_count >= ?
		ORDER BY id DESC OFFSET ? ROWS FETCH NEXT ? ROWS ONLY`)
	} else {
		dbList, err = db.Prepare(`SELECT id, status, license_updated, status_updated, device_count, license_ref FROM license_status WHERE device_count >= ?
		ORDER BY id DESC LIMIT ? OFFSET ?`)

	}
	if err != nil {
		return
	}

	dbGetByLicenseID, err := db.Prepare("SELECT " + fields + " FROM license_status where license_ref = ?")
	if err != nil {
		return
	}

	l = dbLicenseStatuses{db, dbGet, dbList, dbGetByLicenseID}
	return
}

const tableDef = "CREATE TABLE IF NOT EXISTS license_status (" +
	"id INTEGER PRIMARY KEY," +
	"status int(11) NOT NULL," +
	"license_updated datetime NOT NULL," +
	"status_updated datetime NOT NULL," +
	"device_count int(11) DEFAULT NULL," +
	"potential_rights_end datetime DEFAULT NULL," +
	"license_ref varchar(255) NOT NULL," +
	"rights_end datetime DEFAULT NULL  " +
	");" +
	"CREATE INDEX IF NOT EXISTS license_ref_index on license_status (license_ref);"
