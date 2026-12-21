package db

import (
	"context"
	"database/sql"
	"errors"
)

// StoredInspection holds persisted read-only IPA inspection metadata validated by file size and mtime.
type StoredInspection struct {
	FileSize     int64
	MtimeNs      int64
	VerifyStatus string
	VerifyFull   bool
	DetailsJson  string
}

// LoadPackageInspection loads persisted inspection metadata for packageId, falling back
// to any package sharing blobSha256 when packageId has no cached row yet.
func (d *Db) LoadPackageInspection(ctx context.Context, packageId, blobSha256 string) (StoredInspection, bool, error) {
	if packageId != "" {
		rec, ok, err := d.scanStoredInspection(ctx,
			"SELECT file_size,mtime_ns,verify_status,verify_full,details_json FROM package_inspections WHERE package_id=?",
			packageId)
		if err != nil || ok {
			return rec, ok, err
		}
	}
	if ValidBlobSha256(blobSha256) {
		return d.scanStoredInspection(ctx,
			"SELECT i.file_size,i.mtime_ns,i.verify_status,i.verify_full,i.details_json FROM package_inspections i JOIN packages p ON p.id=i.package_id WHERE p.blob_sha256=? ORDER BY i.verify_full DESC LIMIT 1",
			blobSha256)
	}
	return StoredInspection{}, false, nil
}

func (d *Db) scanStoredInspection(ctx context.Context, query string, arg any) (StoredInspection, bool, error) {
	var rec StoredInspection
	var verifyFull int
	err := d.conn.QueryRowContext(ctx, query, arg).Scan(&rec.FileSize, &rec.MtimeNs, &rec.VerifyStatus, &verifyFull, &rec.DetailsJson)
	if errors.Is(err, sql.ErrNoRows) {
		return StoredInspection{}, false, nil
	}
	if err != nil {
		return StoredInspection{}, false, err
	}
	rec.VerifyFull = verifyFull == 1
	return rec, true, nil
}

// SavePackageInspection persists inspection metadata for packageId if the package still exists.
// Partial checks never downgrade an already-verified entry matching the same file size and mtime.
func (d *Db) SavePackageInspection(ctx context.Context, packageId string, rec StoredInspection) error {
	if packageId == "" || rec.DetailsJson == "" {
		return nil
	}
	_, err := d.conn.ExecContext(ctx, `INSERT INTO package_inspections(package_id,file_size,mtime_ns,verify_status,verify_full,details_json)
 SELECT ?,?,?,?,?,? WHERE EXISTS(SELECT 1 FROM packages WHERE id=?)
 ON CONFLICT(package_id) DO UPDATE SET
  file_size=excluded.file_size,
  mtime_ns=excluded.mtime_ns,
  verify_status=CASE WHEN excluded.verify_full=0 AND package_inspections.verify_full=1 AND package_inspections.file_size=excluded.file_size AND package_inspections.mtime_ns=excluded.mtime_ns THEN package_inspections.verify_status ELSE excluded.verify_status END,
  verify_full=CASE WHEN excluded.verify_full=0 AND package_inspections.verify_full=1 AND package_inspections.file_size=excluded.file_size AND package_inspections.mtime_ns=excluded.mtime_ns THEN 1 ELSE excluded.verify_full END,
  details_json=excluded.details_json`,
		packageId, rec.FileSize, rec.MtimeNs, rec.VerifyStatus, boolInt(rec.VerifyFull), rec.DetailsJson, packageId)
	return err
}
