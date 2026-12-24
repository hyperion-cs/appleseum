package db

import (
	"context"
	"database/sql"
	"time"

	"appleseum/backend/internal/wire"
)

const (
	LocalSessionId     = "local"
	LocalOwnerId       = "local"
	ServiceOwnerId     = "service"
	AccountOwnerPrefix = "account:"
)

const (
	localSessionSql   = "'" + LocalSessionId + "'"
	liveSessionSql    = "(id=" + localSessionSql + " OR expires_at>?)"
	browserSessionSql = "id!=" + localSessionSql
)

// AccountOwner returns the canonical owner_anch key for an Apple account anchor.
func AccountOwner(anch string) string { return AccountOwnerPrefix + anch }

func parseTime(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339Nano, value)
	return parsed
}

func (d *Db) HasLocalSecrets(ctx context.Context) (bool, error) {
	return exists(ctx, d.conn, "SELECT 1 FROM sessions WHERE id="+localSessionSql+" AND vault IS NOT NULL UNION ALL SELECT 1 FROM accounts WHERE length(vault)>0 LIMIT 1")
}

// ExpirePublicSession wipes a public session's vault, expires it, and cancels its active downloads atomically.
func (d *Db) ExpirePublicSession(ctx context.Context, id string) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET vault=NULL,expires_at=0 WHERE id=? AND "+browserSessionSql, id); err != nil {
			return err
		}
		return cancelSessionDownloads(ctx, tx, "?", id)
	})
}

func (d *Db) LoginService(ctx context.Context, id string) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET vault=NULL WHERE id=? AND "+browserSessionSql, id); err != nil {
			return err
		}
		return cancelSessionDownloads(ctx, tx, "?", id)
	})
}

func cancelSessionDownloads(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	_, err := tx.ExecContext(ctx, "UPDATE downloads SET status=?,speed=0,error='' WHERE status IN "+activeStatuses+" AND session_id IN ("+where+")", append([]any{wire.Canceled}, args...)...)
	return err
}

func (d *Db) EnsureLocalSession(ctx context.Context, csrf string) error {
	_, err := d.conn.ExecContext(ctx, "INSERT OR IGNORE INTO sessions(id,csrf,expires_at) VALUES("+localSessionSql+",?,0)", csrf)
	return err
}

type Workspace struct {
	Csrf string
}

// Workspace reads a browser session that has not expired, or the local session.
func (d *Db) Workspace(ctx context.Context, id string) (Workspace, error) {
	var w Workspace
	err := d.conn.QueryRowContext(ctx, "SELECT csrf FROM sessions WHERE id=? AND "+liveSessionSql, id, time.Now().Unix()).Scan(&w.Csrf)
	return w, err
}

func (d *Db) RefreshBrowserSession(ctx context.Context, id string, now, expires time.Time) (bool, error) {
	n, err := changed(ctx, d.conn, "UPDATE sessions SET expires_at=? WHERE id=? AND "+browserSessionSql+" AND expires_at>?", expires.Unix(), id, now.Unix())
	return n == 1, err
}

func (d *Db) CreateBrowserSession(ctx context.Context, id, csrf string, expires time.Time) error {
	_, err := d.conn.ExecContext(ctx, "INSERT INTO sessions(id,csrf,expires_at) VALUES(?,?,?)", id, csrf, expires.Unix())
	return err
}

func (d *Db) ExpiredSessions(ctx context.Context, now time.Time) ([]string, error) {
	return collect(ctx, d.conn, value[string], "SELECT id FROM sessions WHERE "+browserSessionSql+" AND expires_at>0 AND expires_at<=?", now.Unix())
}

// RevokeSession ends a browser session unless it was renewed after the given moment.
func (d *Db) RevokeSession(ctx context.Context, id string, before time.Time) (bool, error) {
	n, err := changed(ctx, d.conn, "UPDATE sessions SET vault=NULL,expires_at=0 WHERE id=? AND "+browserSessionSql+" AND expires_at<=?", id, before.Unix())
	return n == 1, err
}

// EnsurePreferences gives a new browser session its defaults: the catalog shows
// only delisted apps, newest purchases first, and the library the user's own files.
func (d *Db) EnsurePreferences(ctx context.Context, id string) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO preferences(session_id) VALUES(?)", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO table_preferences(session_id,resource,sort,direction,delisted,mine) VALUES
 (?1,'catalog','purchasedAt','desc',1,0),(?1,'store','name','asc',0,0),(?1,'library','createdAt','desc',0,1),(?1,'hosting','createdAt','desc',0,0)
 ON CONFLICT(session_id,resource) DO NOTHING`, id)
		return err
	})
}
