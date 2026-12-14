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

func saveHostingSinfsTx(ctx context.Context, tx *sql.Tx, hostingId, packageId string, sinfs map[string][]byte) error {
	for sinfPath, raw := range sinfs {
		if !validSinfPath(sinfPath) || len(raw) == 0 {
			return fmt.Errorf("invalid hosting SINF entry %q", sinfPath)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO hosting_package_sinfs(hosting_id,package_id,sinf_path,sinf)
 VALUES(?,?,?,?) ON CONFLICT(hosting_id,package_id,sinf_path) DO UPDATE SET sinf=excluded.sinf`,
			hostingId, packageId, sinfPath, raw); err != nil {
			return err
		}
	}
	return nil
}

// HostingPackageSinfs loads all synthesized .sinf blobs for one package inside a hosting session.
func (d *Db) HostingPackageSinfs(ctx context.Context, hostingId, packageId string) (map[string][]byte, error) {
	type pair struct {
		path string
		sinf []byte
	}
	rows, err := collect(ctx, d.conn, func(row scanner) (pair, error) {
		var item pair
		err := row.Scan(&item.path, &item.sinf)
		return item, err
	}, `SELECT sinf_path,sinf FROM hosting_package_sinfs WHERE hosting_id=? AND package_id=? ORDER BY sinf_path`, hostingId, packageId)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(rows))
	for _, row := range rows {
		out[row.path] = row.sinf
	}
	return out, nil
}
