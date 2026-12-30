package licensestatuses

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/readium/readium-lcp-server/internal/database"
	"github.com/readium/readium-lcp-server/status"
	"github.com/readium/readium-lcp-server/transactions"
)

func PostgreSQL(s LicenseStatuses) bool {
	st, ok := s.(dbLicenseStatuses)
	return ok && st.db.Postgres
}

// Serialize changes for a license, not for the entire service. A stale handler
// must re-read the document and re-evaluate policy before trying again.
func (i dbLicenseStatuses) lock(ls LicenseStatus) (*sql.Tx, error) {
	tx, err := i.db.Begin()
	if err != nil {
		return nil, database.ErrUnavailable
	}
	var revision int64
	err = tx.QueryRow("SELECT revision FROM license_status WHERE id=$1 AND license_ref=$2 FOR UPDATE", ls.ID, ls.LicenseRef).Scan(&revision)
	if err != nil {
		tx.Rollback()
		return nil, database.ErrUnavailable
	}
	if revision != ls.Revision {
		tx.Rollback()
		return nil, database.ErrConflict
	}
	return tx, nil
}

func checkPending(tx *sql.Tx, id int) error {
	var pending bool
	if tx.QueryRow("SELECT EXISTS(SELECT 1 FROM rights_change WHERE license_status_fk=$1 AND NOT completed)", id).Scan(&pending) != nil {
		return database.ErrUnavailable
	}
	if pending {
		return database.ErrConflict
	}
	return nil
}

func Register(s LicenseStatuses, ls *LicenseStatus, e transactions.Event) error {
	st := s.(dbLicenseStatuses)
	tx, err := st.db.Begin()
	if err != nil {
		return database.ErrUnavailable
	}
	defer tx.Rollback()
	var allowed bool
	err = tx.QueryRow(`SELECT status IN (1,2) AND (rights_end IS NULL OR rights_end>=now())
 FROM license_status WHERE id=$1 AND license_ref=$2 FOR UPDATE`, ls.ID, ls.LicenseRef).Scan(&allowed)
	if err != nil {
		return database.ErrUnavailable
	}
	if !allowed {
		return database.ErrConflict
	}
	if err = checkPending(tx, ls.ID); err != nil {
		return err
	}
	res, err := tx.Exec(`INSERT INTO event(device_name,timestamp,type,device_id,license_status_fk)
 VALUES($1,$2,1,$3,$4) ON CONFLICT DO NOTHING`, e.DeviceName, e.Timestamp, e.DeviceId, ls.ID)
	if err != nil {
		return database.ErrUnavailable
	}
	if n, _ := res.RowsAffected(); n == 1 {
		_, err = tx.Exec(`UPDATE license_status SET status=2,status_updated=$1,device_count=device_count+1,revision=revision+1 WHERE id=$2`, e.Timestamp, ls.ID)
	}
	if err != nil || tx.Commit() != nil {
		return database.ErrUnavailable
	}
	return reload(st, ls)
}

func reload(st dbLicenseStatuses, ls *LicenseStatus) error {
	fresh, err := st.GetByID(ls.ID)
	if err != nil {
		return database.ErrUnavailable
	}
	*ls = *fresh
	return nil
}

type Patch func(time.Time, string, string) error

func operation(ref string, kind int, key string) string {
	identity, _ := json.Marshal([]interface{}{ref, kind, key})
	hash := sha256.Sum256(identity)
	return hex.EncodeToString(hash[:])
}

// A relative renewal is calculated once even if the caller missed the response.
func RenewalEnd(s LicenseStatuses, ls *LicenseStatus, key string, suggested time.Time) (time.Time, error) {
	st := s.(dbLicenseStatuses)
	var original time.Time
	err := st.db.QueryRow("SELECT target_end FROM rights_change WHERE license_status_fk=$1 AND operation=$2", ls.ID, operation(ls.LicenseRef, status.EVENT_RENEWED_INT, key)).Scan(&original)
	if err == sql.ErrNoRows {
		return suggested, nil
	}
	if err != nil {
		return time.Time{}, database.ErrUnavailable
	}
	return original, nil
}

// Change first commits an immutable intent. Both hosts can safely send the
// same absolute end and operation ID, even after a timeout or a process crash.
func Change(s LicenseStatuses, ls *LicenseStatus, e transactions.Event, kind int, end time.Time, key string, patch Patch) error {
	st := s.(dbLicenseStatuses)
	next, err := status.SetStatus(ls.Status)
	if err != nil {
		return err
	}
	requestEnd := ""
	if kind == status.EVENT_RENEWED_INT {
		if key == "" {
			key = "end:" + end.UTC().Format(time.RFC3339Nano)
		}
		requestEnd = end.UTC().Format(time.RFC3339Nano)
	}
	op := operation(ls.LicenseRef, kind, key)
	payload, _ := json.Marshal([]string{e.DeviceId, e.DeviceName, requestEnd})
	fingerprint := sha256.Sum256(payload)
	tx, err := st.lock(*ls)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done bool
	var stored []byte
	err = tx.QueryRow("SELECT request_hash,completed FROM rights_change WHERE license_status_fk=$1 AND operation=$2", ls.ID, op).Scan(&stored, &done)
	switch err {
	case nil:
		if !bytes.Equal(stored, fingerprint[:]) {
			return database.ErrConflict
		}
		if done {
			tx.Rollback()
			return reload(st, ls)
		}
	case sql.ErrNoRows:
		if err = checkPending(tx, ls.ID); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO rights_change(license_status_fk,operation,request_hash,event_type,target_status,device_id,device_name,target_end,event_time,retry_at)
  VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,now()+interval '30 seconds')`, ls.ID, op, fingerprint[:], kind, next, e.DeviceId, e.DeviceName, end, e.Timestamp)
		if err != nil {
			return database.ErrUnavailable
		}
	default:
		return database.ErrUnavailable
	}
	if tx.Commit() != nil {
		return database.ErrUnavailable
	}
	if err = st.finish(ls.ID, op, patch); err != nil {
		return err
	}
	return reload(st, ls)
}

func (i dbLicenseStatuses) finish(id int, op string, patch Patch) error {
	var end time.Time
	var ref string
	var done bool
	err := i.db.QueryRow(`SELECT c.target_end,l.license_ref,c.completed FROM rights_change c
 JOIN license_status l ON l.id=c.license_status_fk WHERE l.id=$1 AND c.operation=$2`, id, op).Scan(&end, &ref, &done)
	if err != nil {
		return database.ErrUnavailable
	}
	if done {
		return nil
	}
	if err = patch(end, ref, op); err != nil {
		return database.ErrUnavailable
	}
	tx, err := i.db.Begin()
	if err != nil {
		return database.ErrUnavailable
	}
	defer tx.Rollback()
	// PostgreSQL rechecks the predicate after waiting for a competing finisher.
	res, err := tx.Exec("UPDATE rights_change SET completed=true WHERE license_status_fk=$1 AND operation=$2 AND NOT completed", id, op)
	if err != nil {
		return database.ErrUnavailable
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	_, err = tx.Exec(`INSERT INTO event(device_name,timestamp,type,device_id,license_status_fk)
 SELECT device_name,event_time,event_type,device_id,license_status_fk FROM rights_change WHERE license_status_fk=$1 AND operation=$2`, id, op)
	if err != nil {
		return database.ErrUnavailable
	}
	_, err = tx.Exec(`UPDATE license_status l SET status=c.target_status,rights_end=c.target_end,
 status_updated=c.event_time,license_updated=c.event_time,revision=revision+1
 FROM rights_change c WHERE l.id=$1 AND c.license_status_fk=l.id AND c.operation=$2`, id, op)
	if err != nil || tx.Commit() != nil {
		return database.ErrUnavailable
	}
	return nil
}

func RecoverOne(s LicenseStatuses, patch Patch) (bool, error) {
	st := s.(dbLicenseStatuses)
	var id int
	var op string
	err := st.db.QueryRow(`UPDATE rights_change SET retry_at=now()+interval '30 seconds'
 WHERE (license_status_fk,operation)=(SELECT license_status_fk,operation FROM rights_change
 WHERE NOT completed AND retry_at<=now() ORDER BY retry_at LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING license_status_fk,operation`).Scan(&id, &op)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, database.ErrUnavailable
	}
	return true, st.finish(id, op, patch)
}
