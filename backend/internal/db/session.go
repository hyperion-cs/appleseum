package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/gob"
	"errors"
	"io"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/wire"
)

const (
	maxBagBytes = 8_388_608
)

// Identity is who an Apple session belongs to; it stays readable without the session key.
type Identity struct {
	Owner      string
	Account    applekit.Account
	Parameters applekit.SessionParameters
}

// SessionRecord is a saved Apple session; Sealed holds its encrypted secrets.
type SessionRecord struct {
	Identity
	Sealed []byte
}

// SessionWrite replaces a session's parameters and sealed secrets inside a transaction.
type SessionWrite struct {
	Id            string
	Parameters    applekit.SessionParameters
	Sealed        []byte
	PasswordSaved bool
}

func parseTime(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339Nano, value)
	return parsed
}

func timeText(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// ReadSession returns the saved Apple session, or not_found when nobody is signed in.
func (d *Db) ReadSession(ctx context.Context, sessionId string) (SessionRecord, error) {
	return scanSessionRecord(d.conn.QueryRowContext(ctx, `SELECT d.account_id,a.name,
 COALESCE((SELECT login FROM account_logins WHERE account_id=a.id ORDER BY login LIMIT 1),''),
 s.storefront,s.pod,s.authenticated_at,s.last_success_at,s.bag,s.secrets
 FROM sessions s JOIN devices d ON d.id=s.device_id JOIN accounts a ON a.id=d.account_id
	WHERE s.id=? AND s.secrets IS NOT NULL`, sessionId))
}

func scanSessionRecord(row scanner) (SessionRecord, error) {
	var record SessionRecord
	var bag []byte
	var authenticated, lastSuccess string
	err := row.Scan(&record.Owner, &record.Account.Name, &record.Account.Email,
		&record.Parameters.Storefront, &record.Parameters.Pod, &authenticated, &lastSuccess, &bag, &record.Sealed)
	if err != nil {
		return record, found(err)
	}
	record.Account.StoreFront = record.Parameters.Storefront
	record.Account.Country = applekit.CountryFromStorefront(record.Parameters.Storefront)
	record.Parameters.AuthenticatedAt, record.Parameters.LastSuccessAt = parseTime(authenticated), parseTime(lastSuccess)
	if len(bag) > 0 {
		err = decodeBag(bag, &record.Parameters.Bag)
	}
	return record, err
}

// SavedAccountIdentities returns the inactive Apple accounts remembered by a workspace.
func (d *Db) SavedAccountIdentities(ctx context.Context, sessionId string) ([]Identity, error) {
	return collect(ctx, d.conn, func(row scanner) (Identity, error) {
		var identity Identity
		var authenticated, lastSuccess string
		err := row.Scan(&identity.Owner, &identity.Account.Name, &identity.Account.Email,
			&identity.Parameters.Storefront, &authenticated, &lastSuccess)
		if err != nil {
			return identity, err
		}
		identity.Account.StoreFront = identity.Parameters.Storefront
		identity.Account.Country = applekit.CountryFromStorefront(identity.Parameters.Storefront)
		identity.Parameters.AuthenticatedAt, identity.Parameters.LastSuccessAt = parseTime(authenticated), parseTime(lastSuccess)
		return identity, nil
	}, `SELECT ss.account_id,a.name,
 COALESCE((SELECT login FROM account_logins WHERE account_id=a.id ORDER BY login LIMIT 1),''),
 ss.storefront,ss.authenticated_at,ss.last_success_at
 FROM saved_account_sessions ss JOIN accounts a ON a.id=ss.account_id
 WHERE ss.session_id=? ORDER BY lower(a.name),ss.account_id`, sessionId)
}

func encodeBag(bag applekit.ServiceBag) ([]byte, error) {
	var out bytes.Buffer
	err := gob.NewEncoder(&out).Encode(bag)
	return out.Bytes(), err
}

func decodeBag(raw []byte, bag *applekit.ServiceBag) error {
	if len(raw) > maxBagBytes {
		return errors.New("stored service bag exceeds size limit")
	}
	decoder := gob.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(bag); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("unexpected trailing service bag data")
	}
	return nil
}

// Apply writes the session inside a transaction that also saves its device.
func (w SessionWrite) Apply(ctx context.Context, tx *sql.Tx) error {
	bag, err := encodeBag(w.Parameters.Bag)
	if err != nil {
		return err
	}
	n, err := changed(ctx, tx, "UPDATE sessions SET authenticated_at=?,last_success_at=?,storefront=?,pod=?,bag=?,secrets=?,password_saved=? WHERE id=? AND (scope='local' OR expires_at>?)",
		timeText(w.Parameters.AuthenticatedAt), timeText(w.Parameters.LastSuccessAt), w.Parameters.Storefront, w.Parameters.Pod, bag, w.Sealed, w.PasswordSaved, w.Id, time.Now().Unix())
	if err == nil && n != 1 {
		return errors.New("session no longer exists")
	}
	return err
}

// Commit writes the session on its own.
func (w SessionWrite) Commit(ctx context.Context, s *Db) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return w.Apply(ctx, tx) })
}

// SealedSession returns the session's encrypted secrets, or nil when it has none.
func (d *Db) SealedSession(ctx context.Context, id string) ([]byte, error) {
	sealed, err := value[[]byte](d.conn.QueryRowContext(ctx, "SELECT secrets FROM sessions WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return sealed, err
}

// SavedSealedSession returns one inactive Apple session's encrypted secrets.
// All account sessions in a workspace share the same encryption key.
func (d *Db) SavedSealedSession(ctx context.Context, id string) ([]byte, error) {
	sealed, err := value[[]byte](d.conn.QueryRowContext(ctx, `SELECT secrets FROM saved_account_sessions
 WHERE session_id=? ORDER BY account_id LIMIT 1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return sealed, err
}

// SessionPasswordSaved reports whether the session was saved with a remembered password.
func (d *Db) SessionPasswordSaved(ctx context.Context, id string) (bool, error) {
	saved, err := value[bool](d.conn.QueryRowContext(ctx, "SELECT password_saved FROM sessions WHERE id=? AND secrets IS NOT NULL", id))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return saved, err
}

func (d *Db) HasLocalSecrets(ctx context.Context) (bool, error) {
	return exists(ctx, d.conn, "SELECT 1 FROM sessions WHERE scope='local' AND secrets IS NOT NULL UNION ALL SELECT 1 FROM drm_keys WHERE session_id='local' AND secrets IS NOT NULL")
}

// ForgetSecrets ends the Apple session; its device and browser session remain.
func (d *Db) ForgetSecrets(ctx context.Context, id string) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET secrets=NULL,password_saved=0 WHERE id=?", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM drm_keys WHERE session_id IN (SELECT id FROM sessions WHERE id=? AND scope='public')", id)
		return err
	})
}

func (d *Db) ExpireSession(ctx context.Context, id string) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET expires_at=0 WHERE id=?", id); err != nil {
			return err
		}
		return deleteSessionDrmKeysTx(ctx, tx, id)
	})
}

func (d *Db) LoginService(ctx context.Context, id string) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM saved_account_sessions WHERE session_id=?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET secrets=NULL,password_saved=0,device_id=NULL WHERE id=? AND scope='public'", id); err != nil {
			return err
		}
		return deleteSessionDrmKeysTx(ctx, tx, id)
	})
}

func cancelSessionDownloads(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	_, err := tx.ExecContext(ctx, "UPDATE downloads SET status=?,speed=0,error='' WHERE status IN "+activeStatuses+" AND session_id IN ("+where+")", append([]any{wire.Canceled}, args...)...)
	return err
}

// Logout forgets the session's secrets and cancels its downloads.
func (d *Db) Logout(ctx context.Context, id string) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM saved_account_sessions WHERE session_id=?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET secrets=NULL,password_saved=0 WHERE id=?", id); err != nil {
			return err
		}
		return cancelSessionDownloads(ctx, tx, "?", id)
	})
}

type Login struct {
	Owner, Name, DeviceId, SessionId string
	Logins                           []string
	// CancelDownloads stops in-flight transfers for the account left while keeping queued work.
	CancelDownloads bool
	Session         SessionWrite
}

// InstallLogin binds the account, device and browser session and saves the session secrets.
func (d *Db) InstallLogin(ctx context.Context, input Login) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		var previousOwner string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(d.account_id,'') FROM sessions s
 LEFT JOIN devices d ON d.id=s.device_id WHERE s.id=?`, input.SessionId).Scan(&previousOwner)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if previousOwner != "" && previousOwner != input.Owner {
			if err := saveActiveAccountSession(ctx, tx, input.SessionId); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO accounts(id,name) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name", input.Owner, input.Name); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM saved_account_sessions WHERE session_id=? AND account_id=?", input.SessionId, input.Owner); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE devices SET account_id=? WHERE id=?", input.Owner, input.DeviceId); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET device_id=? WHERE id=?", input.DeviceId, input.SessionId); err != nil {
			return err
		}
		if input.CancelDownloads {
			if err := cancelAccountTransfers(ctx, tx, input.SessionId, previousOwner); err != nil {
				return err
			}
		}
		for _, login := range input.Logins {
			if login == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO account_logins(login,account_id) VALUES(?,?) ON CONFLICT(login) DO UPDATE SET account_id=excluded.account_id", login, input.Owner); err != nil {
				return err
			}
		}
		return input.Session.Apply(ctx, tx)
	})
}

// SwitchAccount activates an inactive Apple session and retains the current one.
func (d *Db) SwitchAccount(ctx context.Context, sessionId, owner string) (record SessionRecord, deviceId string, err error) {
	err = d.tx(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions WHERE id=?)`, sessionId).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fault.NotFound
		}
		var target string
		if err := tx.QueryRowContext(ctx, `SELECT account_id FROM saved_account_sessions WHERE session_id=? AND account_id=?`, sessionId, owner).Scan(&target); err != nil {
			return found(err)
		}
		record, err = scanSessionRecord(tx.QueryRowContext(ctx, `SELECT ss.account_id,a.name,
 COALESCE((SELECT login FROM account_logins WHERE account_id=a.id ORDER BY login LIMIT 1),''),
 ss.storefront,ss.pod,ss.authenticated_at,ss.last_success_at,ss.bag,ss.secrets
 FROM saved_account_sessions ss JOIN accounts a ON a.id=ss.account_id
 WHERE ss.session_id=? AND ss.account_id=?`, sessionId, owner))
		if err != nil {
			return err
		}
		deviceId, err = value[string](tx.QueryRowContext(ctx, `SELECT device_id FROM saved_account_sessions WHERE session_id=? AND account_id=?`, sessionId, owner))
		if err != nil {
			return err
		}
		var currentOwner string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(d.account_id,'') FROM sessions s
 LEFT JOIN devices d ON d.id=s.device_id WHERE s.id=?`, sessionId).Scan(&currentOwner); err != nil {
			return err
		}
		if currentOwner != "" {
			if err := saveActiveAccountSession(ctx, tx, sessionId); err != nil {
				return err
			}
			if err := cancelAccountTransfers(ctx, tx, sessionId, currentOwner); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, `UPDATE sessions SET
 device_id=(SELECT device_id FROM saved_account_sessions WHERE session_id=? AND account_id=?),
 authenticated_at=(SELECT authenticated_at FROM saved_account_sessions WHERE session_id=? AND account_id=?),
 last_success_at=(SELECT last_success_at FROM saved_account_sessions WHERE session_id=? AND account_id=?),
 storefront=(SELECT storefront FROM saved_account_sessions WHERE session_id=? AND account_id=?),
 pod=(SELECT pod FROM saved_account_sessions WHERE session_id=? AND account_id=?),
 bag=(SELECT bag FROM saved_account_sessions WHERE session_id=? AND account_id=?),
 secrets=(SELECT secrets FROM saved_account_sessions WHERE session_id=? AND account_id=?),
 password_saved=(SELECT password_saved FROM saved_account_sessions WHERE session_id=? AND account_id=?)
 WHERE id=?`,
			sessionId, owner, sessionId, owner, sessionId, owner, sessionId, owner,
			sessionId, owner, sessionId, owner, sessionId, owner, sessionId, owner, sessionId)
		if err != nil {
			return err
		}
		if n, e := result.RowsAffected(); e != nil || n != 1 {
			if e != nil {
				return e
			}
			return fault.NotFound
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM saved_account_sessions WHERE session_id=? AND account_id=?`, sessionId, owner); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return SessionRecord{}, "", err
	}
	return record, deviceId, nil
}

func saveActiveAccountSession(ctx context.Context, tx *sql.Tx, sessionId string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO saved_account_sessions
 (session_id,account_id,device_id,authenticated_at,last_success_at,storefront,pod,bag,secrets,password_saved)
 SELECT s.id,d.account_id,s.device_id,s.authenticated_at,s.last_success_at,s.storefront,s.pod,s.bag,s.secrets,s.password_saved
 FROM sessions s JOIN devices d ON d.id=s.device_id
 WHERE s.id=? AND s.secrets IS NOT NULL AND d.account_id IS NOT NULL
 ON CONFLICT(session_id,account_id) DO UPDATE SET
 device_id=excluded.device_id,authenticated_at=excluded.authenticated_at,last_success_at=excluded.last_success_at,
 storefront=excluded.storefront,pod=excluded.pod,bag=excluded.bag,secrets=excluded.secrets,password_saved=excluded.password_saved`, sessionId)
	return err
}

// Switching stops only transfers for the account being left. Queued work remains
// attached to the workspace and resumes when that account becomes active again.
func cancelAccountTransfers(ctx context.Context, tx *sql.Tx, sessionId, owner string) error {
	if owner == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE downloads SET status=?,speed=0,error=''
 WHERE session_id=? AND status IN (?, ?, ?) AND package_id IN (SELECT id FROM packages WHERE account_id=?)`,
		wire.Canceled, sessionId, wire.Downloading, wire.Preparing, wire.Canceling, owner)
	return err
}

// invalidateDeviceSessions ends every Apple session on a device whose identity changes.
func invalidateDeviceSessions(ctx context.Context, tx *sql.Tx, deviceId string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM saved_account_sessions WHERE device_id=?", deviceId); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE sessions SET secrets=NULL,password_saved=0 WHERE device_id=?", deviceId); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM drm_keys WHERE session_id IN (SELECT id FROM sessions WHERE device_id=? AND scope='public')", deviceId); err != nil {
		return err
	}
	return cancelSessionDownloads(ctx, tx, "SELECT id FROM sessions WHERE device_id=?", deviceId)
}

func (d *Db) SessionDevice(ctx context.Context, id string) (string, error) {
	return value[string](d.conn.QueryRowContext(ctx, "SELECT device_id FROM sessions WHERE id=? AND secrets IS NOT NULL", id))
}

func (d *Db) EnsureLocalSession(ctx context.Context, csrf string) error {
	_, err := d.conn.ExecContext(ctx, "INSERT OR IGNORE INTO sessions(id,scope,csrf) VALUES('local','local',?)", csrf)
	return err
}

type Workspace struct {
	Csrf   string
	Device string
}

// Workspace reads a browser session that has not expired, or the local session.
func (d *Db) Workspace(ctx context.Context, id string) (Workspace, error) {
	var w Workspace
	var device sql.NullString
	err := d.conn.QueryRowContext(ctx, "SELECT csrf,device_id FROM sessions WHERE id=? AND (scope='local' OR expires_at>?)", id, time.Now().Unix()).Scan(&w.Csrf, &device)
	w.Device = device.String
	return w, err
}

func (d *Db) RefreshBrowserSession(ctx context.Context, id string, now, expires time.Time) (bool, error) {
	n, err := changed(ctx, d.conn, "UPDATE sessions SET expires_at=? WHERE id=? AND scope='public' AND expires_at>?", expires.Unix(), id, now.Unix())
	return n == 1, err
}

func (d *Db) CreateBrowserSession(ctx context.Context, id, csrf string, expires time.Time) error {
	_, err := d.conn.ExecContext(ctx, "INSERT INTO sessions(id,scope,csrf,expires_at) VALUES(?,'public',?,?)", id, csrf, expires.Unix())
	return err
}

func (d *Db) ExpiredSessions(ctx context.Context, now time.Time) ([]string, error) {
	return collect(ctx, d.conn, value[string], "SELECT id FROM sessions WHERE scope='public' AND expires_at>0 AND expires_at<=?", now.Unix())
}

// RevokeSession ends a browser session unless it was renewed after the given moment.
func (d *Db) RevokeSession(ctx context.Context, id string, before time.Time) (bool, error) {
	var revoked bool
	err := d.tx(ctx, func(tx *sql.Tx) error {
		n, err := changed(ctx, tx, "UPDATE sessions SET secrets=NULL,password_saved=0,expires_at=0 WHERE id=? AND scope='public' AND expires_at<=?", id, before.Unix())
		if err != nil {
			return err
		}
		if n != 1 {
			return nil
		}
		revoked = true
		return deleteSessionDrmKeysTx(ctx, tx, id)
	})
	return revoked, err
}

// EnsurePreferences gives a new browser session its defaults: the catalog shows
// only delisted apps, newest purchases first, and the library the user's own files.
func (d *Db) EnsurePreferences(ctx context.Context, id string) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO preferences(session_id) VALUES(?)", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO table_preferences(session_id,resource,sort,direction,delisted,mine) VALUES
 (?1,'catalog','purchasedAt','desc',1,0),(?1,'store','name','asc',0,0),(?1,'library','createdAt','desc',0,1),(?1,'shares','createdAt','desc',0,0)
 ON CONFLICT(session_id,resource) DO NOTHING`, id)
		return err
	})
}
