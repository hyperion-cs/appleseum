package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"appleseum/backend/internal/wire"
)

const (
	metaKdfSaltKey   = "kdf_salt"
	metaKdfParamsKey = "kdf_params"
)

// AccountRow holds an account's opaque anchor and sealed accountVault blob.
type AccountRow struct {
	Anch  string
	Vault []byte
}

// LoginEnvelope stores one hashed login or DSID lookup row and its sealed avInnerKey.
type LoginEnvelope struct {
	Hash               []byte
	Anch               string
	SealedAvInnerKey   []byte
}

// LoginCommit writes the account vault, login envelopes, and session vault atomically on login.
type LoginCommit struct {
	AccountAnch     string
	AccountVault    []byte
	Envelopes       []LoginEnvelope
	SessionId       string
	SessionVault    []byte
	CancelDownloads bool
}

// LookupLoginKey finds the accountAnch and sealed_av_inner_key for a derived loginHash.
func (d *Db) LookupLoginKey(ctx context.Context, hash []byte) (anch string, sealedInnerKey []byte, err error) {
	err = d.conn.QueryRowContext(ctx, "SELECT anch,sealed_av_inner_key FROM account_logins WHERE hash=?", hash).Scan(&anch, &sealedInnerKey)
	return anch, sealedInnerKey, found(err)
}

// ReadAccountVault returns the sealed accountVault blob for anch.
func (d *Db) ReadAccountVault(ctx context.Context, anch string) ([]byte, error) {
	raw, err := value[[]byte](d.conn.QueryRowContext(ctx, "SELECT vault FROM accounts WHERE anch=?", anch))
	return raw, found(err)
}

// ListAccounts returns all account rows (used in local mode where local.key opens every vault).
func (d *Db) ListAccounts(ctx context.Context) ([]AccountRow, error) {
	return collect(ctx, d.conn, func(r scanner) (AccountRow, error) {
		var row AccountRow
		return row, r.Scan(&row.Anch, &row.Vault)
	}, "SELECT anch,vault FROM accounts ORDER BY anch")
}

// WriteAccountVault replaces the sealed accountVault blob for anch.
func (d *Db) WriteAccountVault(ctx context.Context, anch string, sealed []byte) error {
	n, err := changed(ctx, d.conn, "UPDATE accounts SET vault=? WHERE anch=?", sealed, anch)
	if err == nil && n != 1 {
		return errors.New("account no longer exists")
	}
	return err
}

// CommitLogin atomically persists the account vault, login/DSID envelopes, and session vault.
func (d *Db) CommitLogin(ctx context.Context, input LoginCommit) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO accounts(anch,vault) VALUES(?,?)
 ON CONFLICT(anch) DO UPDATE SET vault=excluded.vault`, input.AccountAnch, input.AccountVault); err != nil {
			return err
		}
		for _, env := range input.Envelopes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO account_logins(hash,anch,sealed_av_inner_key) VALUES(?,?,?)
 ON CONFLICT(hash) DO UPDATE SET anch=excluded.anch,sealed_av_inner_key=excluded.sealed_av_inner_key`,
				env.Hash, env.Anch, env.SealedAvInnerKey); err != nil {
				return err
			}
		}
		if input.CancelDownloads {
			if err := cancelSessionDownloads(ctx, tx, input.SessionId); err != nil {
				return err
			}
		}
		var total, delisted int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*),COALESCE(sum(delisted),0) FROM catalog WHERE account_anch=?", input.AccountAnch).Scan(&total, &delisted); err != nil {
			return err
		}
		if total > 0 && delisted == 0 {
			if _, err := tx.ExecContext(ctx, "UPDATE table_preferences SET delisted=0,revision=revision+1 WHERE session_id=? AND resource=? AND delisted=1", input.SessionId, wire.CatalogTable); err != nil {
				return err
			}
		}
		n, err := changed(ctx, tx, "UPDATE sessions SET vault=? WHERE id=? AND (id=? OR expires_at>?)",
			input.SessionVault, input.SessionId, LocalSessionId, time.Now().Unix())
		if err == nil && n != 1 {
			return errors.New("session no longer exists")
		}
		return err
	})
}

// CommitAppleSave persists the updated accountVault and sessionVault together in one transaction.
func (d *Db) CommitAppleSave(ctx context.Context, anch string, accountVault []byte, sessionId string, sessionVault []byte, cancelDownloads bool) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE accounts SET vault=? WHERE anch=?", accountVault, anch); err != nil {
			return err
		}
		if cancelDownloads {
			if err := cancelSessionDownloads(ctx, tx, sessionId); err != nil {
				return err
			}
		}
		n, err := changed(ctx, tx, "UPDATE sessions SET vault=? WHERE id=? AND (id=? OR expires_at>?)",
			sessionVault, sessionId, LocalSessionId, time.Now().Unix())
		if err == nil && n != 1 {
			return errors.New("session no longer exists")
		}
		return err
	})
}

// CommitLocalVaults updates affected accountVault rows and the local sessionVault atomically.
func (d *Db) CommitLocalVaults(ctx context.Context, accounts []AccountRow, sessionVault []byte) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		for _, row := range accounts {
			n, err := changed(ctx, tx, "UPDATE accounts SET vault=? WHERE anch=?", row.Vault, row.Anch)
			if err != nil {
				return err
			}
			if n != 1 {
				return errors.New("account no longer exists")
			}
		}
		n, err := changed(ctx, tx, "UPDATE sessions SET vault=? WHERE id=?",
			sessionVault, LocalSessionId)
		if err == nil && n != 1 {
			return errors.New("session no longer exists")
		}
		return err
	})
}

// ReadSessionVault returns the session's sealed vault blob (nil if empty/signed out).
func (d *Db) ReadSessionVault(ctx context.Context, sessionId string) ([]byte, error) {
	var sealed []byte
	err := d.conn.QueryRowContext(ctx, "SELECT vault FROM sessions WHERE id=? AND (id=? OR expires_at>?)",
		sessionId, LocalSessionId, time.Now().Unix()).Scan(&sealed)
	if err != nil {
		return nil, found(err)
	}
	return sealed, nil
}

// HasSessionVault reports whether a live session currently stores a non-null vault blob.
func (d *Db) HasSessionVault(ctx context.Context, sessionId string) (bool, error) {
	return exists(ctx, d.conn, "SELECT 1 FROM sessions WHERE id=? AND vault IS NOT NULL AND (id=? OR expires_at>?)", sessionId, LocalSessionId, time.Now().Unix())
}

// WriteSessionVault updates the sealed vault blob of a live session.
func (d *Db) WriteSessionVault(ctx context.Context, sessionId string, sealed []byte) error {
	n, err := changed(ctx, d.conn, "UPDATE sessions SET vault=? WHERE id=? AND (id=? OR expires_at>?)",
		sealed, sessionId, LocalSessionId, time.Now().Unix())
	if err == nil && n != 1 {
		return errors.New("session no longer exists")
	}
	return err
}

// ReplaceAccountLogins atomically replaces account_logins rows for anch with envelopes.
func (d *Db) ReplaceAccountLogins(ctx context.Context, anch string, envelopes []LoginEnvelope) error {
	if anch == "" || len(envelopes) == 0 {
		return errors.New("account anchor and login envelopes required")
	}
	for _, env := range envelopes {
		if len(env.Hash) == 0 || len(env.SealedAvInnerKey) == 0 {
			return errors.New("invalid login envelope")
		}
		if env.Anch != "" && env.Anch != anch {
			return errors.New("login envelope anchor mismatch")
		}
	}
	return d.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM account_logins WHERE anch=?", anch); err != nil {
			return err
		}
		for _, env := range envelopes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO account_logins(hash,anch,sealed_av_inner_key) VALUES(?,?,?)
 ON CONFLICT(hash) DO UPDATE SET anch=excluded.anch,sealed_av_inner_key=excluded.sealed_av_inner_key`,
				env.Hash, anch, env.SealedAvInnerKey); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateSessionVaultAndCancel updates sessions.vault and cancels active downloads atomically.
func (d *Db) UpdateSessionVaultAndCancel(ctx context.Context, sessionId string, sealed []byte) error {
	return d.tx(ctx, func(tx *sql.Tx) error {
		n, err := changed(ctx, tx, "UPDATE sessions SET vault=? WHERE id=? AND (id=? OR expires_at>?)",
			sealed, sessionId, LocalSessionId, time.Now().Unix())
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("session no longer exists")
		}
		return cancelSessionDownloads(ctx, tx, sessionId)
	})
}
