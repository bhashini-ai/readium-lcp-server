package license

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/readium/readium-lcp-server/internal/database"
)

// PostgreSQL adds durable, cross-process replay protection to the SQL store.
func PostgreSQL(s Store) bool {
	st, ok := s.(*sqlStore)
	return ok && st.db.Postgres
}

func digest(v interface{}) []byte {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return h[:]
}

// Issue records the signed candidate only once. A retry uses the existing ID
// and current rights, not the candidate's ID or the originally requested rights.
func Issue(s Store, input License, key string) (License, error) {
	if !PostgreSQL(s) {
		return input, s.Add(input)
	}
	st := s.(*sqlStore)
	db := st.db
	if key == "" { // Books has one acquisition identity per provider, reader and publication.
		key = "books"
	} else {
		key = "request:" + key
	}
	request := digest([]string{input.Provider, input.User.ID, input.ContentID, key})
	fingerprint := digest([]interface{}{input.User, input.Rights, input.Encryption.UserKey.Value, input.Encryption.UserKey.Hint, input.Links})
	tx, err := db.Begin()
	if err != nil {
		return License{}, database.ErrUnavailable
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRow(`INSERT INTO license(id,user_id,provider,issued,rights_print,rights_copy,rights_start,rights_end,content_fk,request_key,request_hash)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
 ON CONFLICT (request_key) DO NOTHING RETURNING id`,
		input.ID, input.User.ID, input.Provider, input.Issued, input.Rights.Print, input.Rights.Copy, input.Rights.Start, input.Rights.End, input.ContentID, request, fingerprint).Scan(&id)
	if err == sql.ErrNoRows {
		var stored []byte
		err = tx.QueryRow("SELECT id,request_hash FROM license WHERE request_key=$1", request).Scan(&id, &stored)
		if err != nil {
			return License{}, database.ErrUnavailable
		}
		if !bytes.Equal(stored, fingerprint) {
			return License{}, database.ErrConflict
		}
		// Release the connection before requesting another from a bounded pool.
		tx.Rollback()
		existing, err := s.Get(id)
		if err != nil {
			return License{}, database.ErrUnavailable
		}
		if existing.User.ID != input.User.ID || existing.ContentID != input.ContentID || existing.Provider != input.Provider {
			return License{}, database.ErrConflict
		}
		return existing, nil
	}
	if err != nil {
		return License{}, database.ErrUnavailable
	}
	_, err = tx.Exec("INSERT INTO status_notification(license_id,original_end) VALUES ($1,$2)", id, input.Rights.End)
	if err != nil || tx.Commit() != nil {
		return License{}, database.ErrUnavailable
	}
	// Coalesce local wakeups. The durable queue remains authoritative on both hosts.
	select {
	case st.wake <- struct{}{}:
	default:
	}
	return input, nil
}

// NotificationWake signals committed work to this store's local dispatcher.
func NotificationWake(s Store) <-chan struct{} {
	return s.(*sqlStore).wake
}

// PatchEnd records the operation in the same transaction as the rights change.
// A delayed duplicate must not undo a subsequent return or revocation.
func PatchEnd(s Store, id, operation string, end time.Time) error {
	db := s.(*sqlStore).db
	tx, err := db.Begin()
	if err != nil {
		return database.ErrUnavailable
	}
	defer tx.Rollback()
	var existing time.Time
	err = tx.QueryRow(`INSERT INTO applied_patch(license_id,operation,rights_end)
 VALUES($1,$2,$3) ON CONFLICT DO NOTHING RETURNING rights_end`, id, operation, end).Scan(&existing)
	if err == sql.ErrNoRows {
		if tx.QueryRow("SELECT rights_end FROM applied_patch WHERE license_id=$1 AND operation=$2", id, operation).Scan(&existing) != nil {
			return database.ErrUnavailable
		}
		if !existing.Equal(end) {
			return database.ErrConflict
		}
		return nil
	}
	if err != nil {
		return database.ErrUnavailable
	}
	_, err = tx.Exec("UPDATE license SET rights_end=$1,updated=now(),revision=revision+1 WHERE id=$2", end, id)
	if err != nil || tx.Commit() != nil {
		return database.ErrUnavailable
	}
	return nil
}

// DeliverOne leases a notification without keeping a transaction open over HTTP.
// A crashed sender leaves the notification available to either instance.
func DeliverOne(s Store, send func(License) int) (bool, error) {
	db := s.(*sqlStore).db
	l := License{Rights: new(UserRights)}
	err := db.QueryRow(`WITH claimed AS (
 UPDATE status_notification SET retry_at=now()+interval '30 seconds'
 WHERE license_id=(SELECT license_id FROM status_notification
 WHERE retry_at<=now() ORDER BY retry_at LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING license_id,original_end)
 SELECT l.id,l.issued,c.original_end FROM claimed c JOIN license l ON l.id=c.license_id`).Scan(&l.ID, &l.Issued, &l.Rights.End)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, database.ErrUnavailable
	}
	code := send(l)
	if code < 200 || code >= 300 {
		return true, database.ErrUnavailable
	}
	_, err = db.Exec(`WITH sent AS (DELETE FROM status_notification WHERE license_id=$1 RETURNING license_id)
 UPDATE license SET lsd_status=$2 WHERE id IN (SELECT license_id FROM sent)`, l.ID, code)
	return true, err
}
