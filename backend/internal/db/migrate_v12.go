package db

import (
	"context"
	"database/sql"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/wire"
)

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
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET secrets=NULL,password_saved=0 WHERE device_id=?", row.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM drm_keys WHERE session_id IN (SELECT id FROM sessions WHERE device_id=? AND scope='public')", row.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET status=?,speed=0,error='' WHERE status IN (?,?,?,?) AND session_id IN (SELECT id FROM sessions WHERE device_id=?)", wire.Canceled, wire.Queued, wire.Downloading, wire.Preparing, wire.Canceling, row.id); err != nil {
			return err
		}
	}
	return nil
}
