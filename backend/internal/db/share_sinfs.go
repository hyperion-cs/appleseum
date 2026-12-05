package db

import (
	"context"
	"database/sql"
	"fmt"
	"path"
	"strings"
)

func validSinfPath(name string) bool {
	return strings.HasPrefix(name, "Payload/") && strings.HasSuffix(name, ".sinf") &&
		!strings.Contains(name, "\\") && path.Clean(name) == name
}

func saveShareSinfsTx(ctx context.Context, tx *sql.Tx, shareId, packageId string, sinfs map[string][]byte) error {
	for sinfPath, raw := range sinfs {
		if !validSinfPath(sinfPath) || len(raw) == 0 {
			return fmt.Errorf("invalid share SINF entry %q", sinfPath)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO share_package_sinfs(share_id,package_id,sinf_path,sinf)
 VALUES(?,?,?,?) ON CONFLICT(share_id,package_id,sinf_path) DO UPDATE SET sinf=excluded.sinf`,
			shareId, packageId, sinfPath, raw); err != nil {
			return err
		}
	}
	return nil
}

// SaveSharePackageSinfs stores synthesized .sinf blobs for one package inside an active share.
func (d *Db) SaveSharePackageSinfs(ctx context.Context, shareId, packageId string, sinfs map[string][]byte) error {
	if len(sinfs) == 0 {
		return nil
	}
	return d.tx(ctx, func(tx *sql.Tx) error {
		return saveShareSinfsTx(ctx, tx, shareId, packageId, sinfs)
	})
}

// SharePackageSinfs loads all synthesized .sinf blobs for one package inside a share.
func (d *Db) SharePackageSinfs(ctx context.Context, shareId, packageId string) (map[string][]byte, error) {
	type pair struct {
		path string
		sinf []byte
	}
	rows, err := collect(ctx, d.conn, func(row scanner) (pair, error) {
		var item pair
		err := row.Scan(&item.path, &item.sinf)
		return item, err
	}, `SELECT sinf_path,sinf FROM share_package_sinfs WHERE share_id=? AND package_id=? ORDER BY sinf_path`, shareId, packageId)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(rows))
	for _, row := range rows {
		out[row.path] = row.sinf
	}
	return out, nil
}

// HasSharePackageSinfs reports whether an active share already holds snapshot .sinf blobs for packageId.
func (d *Db) HasSharePackageSinfs(ctx context.Context, shareId, packageId string) (bool, error) {
	return exists(ctx, d.conn, `SELECT 1 FROM share_package_sinfs WHERE share_id=? AND package_id=? LIMIT 1`, shareId, packageId)
}

// DeleteSharePackageSinfs removes snapshot .sinf blobs for one package inside a share.
func (d *Db) DeleteSharePackageSinfs(ctx context.Context, shareId, packageId string) error {
	_, err := d.conn.ExecContext(ctx, `DELETE FROM share_package_sinfs WHERE share_id=? AND package_id=?`, shareId, packageId)
	return err
}

// ActiveSharesForPackage returns the IDs of all active shares referencing packageId.
func (d *Db) ActiveSharesForPackage(ctx context.Context, packageId string) ([]string, error) {
	return collect(ctx, d.conn, value[string], `SELECT share_id FROM share_packages WHERE package_id=? ORDER BY share_id`, packageId)
}
