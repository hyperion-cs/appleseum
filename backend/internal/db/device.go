package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"sync"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/fault"
)

const (
	deviceSelectCols = `id,session_id,COALESCE(account_id,''),updated_at,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront`
)

type DeviceRow struct {
	Id        string
	SessionId string
	AccountId string
	UpdatedAt string
	Record    applekit.DeviceRecord
}

type Device struct {
	mu        sync.Mutex
	conn      *sql.DB
	id        string
	sessionId string
	// with is written in the transaction of the next saves; see SaveWith.
	with     *SessionWrite
	replaces bool
	saved    bool
	baseline *applekit.DeviceRecord
}

func (s *Device) Load() (applekit.DeviceRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := ReadDevice(context.Background(), s.conn, s.id)
	if err == nil {
		copy := cloneDevice(d)
		s.baseline = &copy
	}
	return d, err
}

func scanDeviceRecordFields(row scanner, prefix ...any) (applekit.DeviceRecord, error) {
	var d applekit.DeviceRecord
	var uuid []byte
	var routing string
	dest := append(prefix, &uuid, &d.LocalUser, &d.Settings.Model, &d.Settings.OsVersion, &d.Settings.Language, &d.Settings.Locale, &d.Settings.ComplianceId, &d.Settings.TimeZone, &d.IdmsGeneration, &d.Idms, &routing, &d.Amd, &d.Storefront)
	if err := row.Scan(dest...); err != nil {
		return d, err
	}
	if len(uuid) != len(d.Uuid) {
		return d, errors.New("invalid stored device UUID")
	}
	copy(d.Uuid[:], uuid)
	var err error
	d.Routing, err = strconv.ParseUint(routing, 10, 64)
	if err != nil {
		return d, err
	}
	if !applekit.ValidDeviceSettings(d.Settings) {
		return d, errors.New("invalid stored Apple device settings")
	}
	return d, nil
}

func scanDeviceRow(row scanner) (DeviceRow, error) {
	var item DeviceRow
	rec, err := scanDeviceRecordFields(row, &item.Id, &item.SessionId, &item.AccountId, &item.UpdatedAt)
	if err != nil {
		return DeviceRow{}, err
	}
	item.Record = rec
	return item, nil
}

func ReadDevice(ctx context.Context, q querier, id string) (applekit.DeviceRecord, error) {
	if id == "" {
		return applekit.DeviceRecord{}, os.ErrNotExist
	}
	d, err := scanDeviceRecordFields(q.QueryRowContext(ctx, `SELECT uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront FROM devices WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, os.ErrNotExist
	}
	return d, err
}

func (s *Device) Save(d applekit.DeviceRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	offered := cloneDevice(d)
	id := s.id
	if id == "" {
		id = NewId()
	}
	ctx := context.Background()
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.baseline != nil {
		current, err := ReadDevice(ctx, tx, id)
		if err != nil {
			return err
		}
		if current.Uuid != s.baseline.Uuid {
			return errors.New("Apple device identity changed during authentication")
		}
		if d.Uuid == s.baseline.Uuid {
			if bytes.Equal(d.Idms, s.baseline.Idms) {
				d.Idms, d.IdmsGeneration, d.Routing = current.Idms, current.IdmsGeneration, current.Routing
			}
			if bytes.Equal(d.Amd, s.baseline.Amd) {
				d.Amd = current.Amd
			}
			if d.Settings == s.baseline.Settings {
				d.Settings = current.Settings
			}
			if d.Storefront == s.baseline.Storefront {
				d.Storefront = current.Storefront
			}
		}
	}
	if err = writeDeviceTx(ctx, tx, id, s.sessionId, now(), d); err != nil {
		return err
	}
	if s.sessionId != "" {
		if _, err = tx.ExecContext(ctx, "UPDATE sessions SET device_id=? WHERE id=? AND (device_id IS NULL OR device_id=?)", id, s.sessionId, id); err != nil {
			return err
		}
	}
	if s.replaces {
		if err = invalidateDeviceSessions(ctx, tx, id); err != nil {
			return err
		}
	}
	if s.with != nil {
		if err = s.with.Apply(ctx, tx); err != nil {
			return err
		}
		s.saved = true
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.id = id
	s.baseline = &offered
	return nil
}

func cloneDevice(d applekit.DeviceRecord) applekit.DeviceRecord {
	d.Idms = bytes.Clone(d.Idms)
	d.Amd = bytes.Clone(d.Amd)
	return d
}

func WriteDevice(ctx context.Context, tx *sql.Tx, id string, d applekit.DeviceRecord) error {
	return writeDeviceTx(ctx, tx, id, "local", now(), d)
}

func writeDeviceTx(ctx context.Context, tx *sql.Tx, id, sessionId, updatedAt string, d applekit.DeviceRecord) error {
	if sessionId == "" {
		sessionId = "local"
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO devices(id,session_id,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront,updated_at)
	 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
	 uuid=excluded.uuid,local_user_id=excluded.local_user_id,model=excluded.model,os_version=excluded.os_version,
	 language=excluded.language,locale=excluded.locale,compliance_id=excluded.compliance_id,time_zone=excluded.time_zone,idms_generation=excluded.idms_generation,
	 idms=excluded.idms,routing=excluded.routing,amd=excluded.amd,storefront=excluded.storefront,updated_at=excluded.updated_at`,
		id, sessionId, d.Uuid[:], d.LocalUser, d.Settings.Model, d.Settings.OsVersion, d.Settings.Language, d.Settings.Locale, d.Settings.ComplianceId, d.Settings.TimeZone, d.IdmsGeneration, d.Idms, strconv.FormatUint(d.Routing, 10), d.Amd, d.Storefront, updatedAt)
	return err
}

func (d *Db) sessionDeviceId(ctx context.Context, q querier, sessionId string) (string, error) {
	id, err := value[string](q.QueryRowContext(ctx, "SELECT COALESCE(device_id,'') FROM sessions WHERE id=?", sessionId))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (d *Db) ListDevices(ctx context.Context, sessionId string) ([]DeviceRow, string, error) {
	currentId, err := d.sessionDeviceId(ctx, d.conn, sessionId)
	if err != nil {
		return nil, "", err
	}
	rows, err := collect(ctx, d.conn, scanDeviceRow,
		`SELECT `+deviceSelectCols+` FROM devices WHERE session_id=? ORDER BY (id=?) DESC, updated_at DESC, id DESC`,
		sessionId, currentId)
	return rows, currentId, err
}

func (d *Db) ReadSessionDevice(ctx context.Context, sessionId, id string) (DeviceRow, error) {
	row, err := scanDeviceRow(d.conn.QueryRowContext(ctx, `SELECT `+deviceSelectCols+` FROM devices WHERE session_id=? AND id=?`, sessionId, id))
	return row, found(err)
}

func (d *Db) CreateDevice(ctx context.Context, sessionId string, record applekit.DeviceRecord, activate bool) (DeviceRow, bool, error) {
	var out DeviceRow
	var activated bool
	err := d.tx(ctx, func(tx *sql.Tx) error {
		id := NewId()
		updatedAt := now()
		if err := writeDeviceTx(ctx, tx, id, sessionId, updatedAt, record); err != nil {
			return err
		}
		if activate {
			if _, err := tx.ExecContext(ctx, "UPDATE sessions SET device_id=? WHERE id=?", id, sessionId); err != nil {
				return err
			}
			activated = true
		} else {
			n, err := changed(ctx, tx, "UPDATE sessions SET device_id=? WHERE id=? AND device_id IS NULL", id, sessionId)
			if err != nil {
				return err
			}
			activated = n == 1
		}
		out = DeviceRow{Id: id, SessionId: sessionId, UpdatedAt: updatedAt, Record: record}
		return nil
	})
	return out, activated, err
}

func (d *Db) ImportDevices(ctx context.Context, sessionId string, records []applekit.DeviceRecord) ([]DeviceRow, error) {
	out := make([]DeviceRow, 0, len(records))
	err := d.tx(ctx, func(tx *sql.Tx) error {
		currentId, err := d.sessionDeviceId(ctx, tx, sessionId)
		if err != nil {
			return err
		}
		updatedAt := now()
		for _, rec := range records {
			var existingId string
			err := tx.QueryRowContext(ctx, "SELECT id FROM devices WHERE session_id=? AND uuid=?", sessionId, rec.Uuid[:]).Scan(&existingId)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			id := existingId
			if id == "" {
				id = NewId()
			}
			if err := writeDeviceTx(ctx, tx, id, sessionId, updatedAt, rec); err != nil {
				return err
			}
			if existingId != "" {
				if err := invalidateDeviceSessions(ctx, tx, existingId); err != nil {
					return err
				}
			}
			out = append(out, DeviceRow{Id: id, SessionId: sessionId, UpdatedAt: updatedAt, Record: rec})
		}
		if currentId == "" && len(out) > 0 {
			if _, err := tx.ExecContext(ctx, "UPDATE sessions SET device_id=? WHERE id=? AND device_id IS NULL", out[0].Id, sessionId); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func (d *Db) ActivateDevice(ctx context.Context, sessionId, id string, signOut bool) (DeviceRow, error) {
	var row DeviceRow
	err := d.tx(ctx, func(tx *sql.Tx) error {
		var err error
		row, err = scanDeviceRow(tx.QueryRowContext(ctx, `SELECT `+deviceSelectCols+` FROM devices WHERE session_id=? AND id=?`, sessionId, id))
		if err != nil {
			return found(err)
		}
		if signOut {
			if _, err = tx.ExecContext(ctx, "UPDATE sessions SET secrets=NULL,password_saved=0 WHERE id=?", sessionId); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "DELETE FROM drm_keys WHERE session_id IN (SELECT id FROM sessions WHERE id=? AND scope='public')", sessionId); err != nil {
				return err
			}
			if err = cancelSessionDownloads(ctx, tx, "?", sessionId); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE sessions SET device_id=? WHERE id=?", id, sessionId)
		return err
	})
	return row, err
}

func (d *Db) DeleteDevices(ctx context.Context, sessionId string, ids []string) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		currentId, err := d.sessionDeviceId(ctx, tx, sessionId)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if id == currentId {
				return fault.DeviceInUse
			}
		}
		n, err := changed(ctx, tx, "DELETE FROM devices WHERE session_id=? AND id IN (SELECT value FROM json_each(?))", sessionId, jsonArray[string](ids))
		if err != nil {
			return err
		}
		if n != int64(len(ids)) {
			return fault.NotFound
		}
		return nil
	})
}

// Device returns the Apple device store of a session; an empty id creates the device on first save.
func (d *Db) Device(id, sessionId string) *Device {
	return &Device{conn: d.conn, id: id, sessionId: sessionId}
}

func (s *Device) Id() string { s.mu.Lock(); defer s.mu.Unlock(); return s.id }

func (s *Device) SetId(id string) { s.mu.Lock(); defer s.mu.Unlock(); s.id = id }

// SaveWith makes the next saves also write the session, so a registration
// and the session it belongs to are stored together; nil stops it. It
// reports whether a save wrote the session since the last call.
func (s *Device) SaveWith(write *SessionWrite) (saved bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, s.with, s.saved = s.saved, write, false
	return saved
}

// ReplacingIdentity makes the next saves end every Apple session on this
// device, for a change that gives the device a new identity.
func (s *Device) ReplacingIdentity(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replaces = on
}

// FindLoginDevice returns the device most recently used to sign in with this login, or "".
func (d *Db) FindLoginDevice(ctx context.Context, login string) (string, error) {
	id, err := value[string](d.conn.QueryRowContext(ctx, "SELECT d.id FROM devices d JOIN account_logins l ON l.account_id=d.account_id LEFT JOIN sessions s ON s.device_id=d.id WHERE l.login=? AND d.session_id='local' GROUP BY d.id ORDER BY max(s.authenticated_at) DESC,d.id DESC LIMIT 1", login))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (d *Db) migrateUnsupportedDevicesTx(ctx context.Context, tx *sql.Tx) error {
	type storedDevice struct {
		id       string
		trusted  bool
		settings applekit.DeviceSettings
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,CASE WHEN COALESCE(account_id,'')!='' OR COALESCE(storefront,'')!='' OR length(COALESCE(amd,X''))>0 THEN 1 ELSE 0 END,model,os_version,language,locale,compliance_id,time_zone FROM devices`)
	if err != nil {
		return err
	}
	var unsupported []storedDevice
	for rows.Next() {
		var row storedDevice
		if err := rows.Scan(&row.id, &row.trusted, &row.settings.Model, &row.settings.OsVersion, &row.settings.Language, &row.settings.Locale, &row.settings.ComplianceId, &row.settings.TimeZone); err != nil {
			rows.Close()
			return err
		}
		if !applekit.ValidDeviceSettings(row.settings) {
			unsupported = append(unsupported, row)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	defOs := applekit.DefDeviceSettings().OsVersion
	updatedAt := now()
	for _, row := range unsupported {
		upgraded := row.settings
		upgraded.OsVersion = defOs
		if applekit.ValidDeviceSettings(upgraded) {
			if row.trusted {
				if _, err := tx.ExecContext(ctx, `UPDATE devices SET os_version=?,updated_at=? WHERE id=?`, defOs, updatedAt, row.id); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE devices SET os_version=?,idms_generation=0,idms=NULL,routing='0',amd=NULL,storefront='',updated_at=? WHERE id=?`, defOs, updatedAt, row.id); err != nil {
					return err
				}
			}
			continue
		}
		fresh, err := applekit.NewDeviceRecord()
		if err != nil {
			return err
		}
		candidate := applekit.DeviceSettings{
			Model:        fresh.Settings.Model,
			OsVersion:    fresh.Settings.OsVersion,
			Language:     row.settings.Language,
			Locale:       row.settings.Locale,
			ComplianceId: row.settings.ComplianceId,
			TimeZone:     row.settings.TimeZone,
		}
		if applekit.ValidDeviceSettings(candidate) {
			fresh.Settings = candidate
		}
		if _, err := tx.ExecContext(ctx, `UPDATE devices SET account_id=NULL,uuid=?,local_user_id=?,model=?,os_version=?,language=?,locale=?,compliance_id=?,time_zone=?,idms_generation=0,idms=NULL,routing='0',amd=NULL,storefront='',updated_at=? WHERE id=?`,
			fresh.Uuid[:], fresh.LocalUser, fresh.Settings.Model, fresh.Settings.OsVersion, fresh.Settings.Language, fresh.Settings.Locale, fresh.Settings.ComplianceId, fresh.Settings.TimeZone, updatedAt, row.id); err != nil {
			return err
		}
		if err := invalidateDeviceSessions(ctx, tx, row.id); err != nil {
			return err
		}
	}
	return nil
}
