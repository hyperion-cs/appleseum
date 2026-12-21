package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/wire"
)

const (
	duplicateHostingSql = `SELECT h.id FROM hosting_packages candidate
 JOIN hostings h ON h.id=candidate.hosting_id
 WHERE candidate.package_id=? AND h.owner_id=? AND h.target_dsid=?
 AND (SELECT count(*) FROM hosting_packages WHERE hosting_id=candidate.hosting_id)=?
 AND NOT EXISTS(SELECT 1 FROM hosting_packages hp WHERE hp.hosting_id=candidate.hosting_id
 AND hp.package_id NOT IN (SELECT value FROM json_each(?)))`
)

// Only the service account sees other owners, so only it sorts by owner.
func (s Scope) hostingSorts() map[string]sortKey {
	sorts := map[string]sortKey{
		"name":      {expr: "name COLLATE APP_TEXT"},
		"createdAt": {expr: "created_at"},
		"count":     {expr: "count", numeric: true},
	}
	if s.Service {
		sorts["owner"] = sortKey{expr: "owner_name COLLATE APP_TEXT"}
	}
	return sorts
}

func (d *Db) hostingFilter(scope Scope, query string) (string, []any) {
	where, args := "WHERE 1=1", []any{}
	if scope.Public && !scope.Service {
		where, args = "WHERE owner_id=?", []any{scope.Owner}
	}
	if query != "" {
		owners, ownerArgs := searchIds(hostingSearch, query)
		packages, packageArgs := searchIds(packageSearch, query)
		extraConds, extraArgs := d.extraPackageSearchPredicates("p", query, hostingBundleMeta("h2", scope.SharedLibrary))
		if len(extraConds) == 0 {
			where += " AND (id IN (" + owners + ") OR id IN (SELECT hosting_id FROM hosting_packages WHERE package_id IN (" + packages + ")))"
			args = slices.Concat(args, ownerArgs, packageArgs)
		} else {
			pkgConds := append([]string{"p.id IN (" + packages + ")"}, extraConds...)
			where += " AND (id IN (" + owners + ") OR id IN (SELECT hp.hosting_id FROM hosting_packages hp JOIN packages p ON p.id=hp.package_id JOIN hostings h2 ON h2.id=hp.hosting_id WHERE " + strings.Join(pkgConds, " OR ") + "))"
			args = slices.Concat(args, ownerArgs, packageArgs, extraArgs)
		}
	}
	return where, args
}

func (d *Db) hostingListCte(sharedFallback bool) (string, []any) {
	dispExpr, dispArgs := d.packageDisplayNameExpr("cand", hostingBundleMeta("h", sharedFallback))
	cte := `WITH resolved_hosting_list AS (
  SELECT h.id,h.owner_id,h.owner_name,h.target_dsid,h.target_account,h.auto_stop,h.created_at,
   (SELECT count(*) FROM hosting_packages hp WHERE hp.hosting_id=h.id) AS count,
   (` + dispExpr + `) AS name,COALESCE(a.icon,'') AS icon
  FROM hostings h
  JOIN packages cand ON cand.id=(SELECT hp.package_id FROM hosting_packages hp JOIN packages cand ON cand.id=hp.package_id
   WHERE hp.hosting_id=h.id ORDER BY (` + dispExpr + `) COLLATE APP_TEXT, cand.id LIMIT 1)
  LEFT JOIN app_assets a ON a.account_id=cand.account_id AND a.app_id=cand.app_id
 )`
	return cte, slices.Concat(dispArgs, dispArgs)
}

func scanHosting(row scanner) (wire.Hosting, error) {
	item := wire.Hosting{Items: []wire.HostingItem{}}
	return item, row.Scan(&item.Id, &item.Name, &item.Icon, &item.Count, &item.Owner, &item.TargetDsid, &item.TargetAccount, &item.AutoStop, &item.CreatedAt)
}

func (d *Db) Hostings(ctx context.Context, scope Scope, q Query) (wire.HostingPage, error) {
	where, filter := d.hostingFilter(scope, q.Search)
	cte, cteArgs := d.hostingListCte(scope.SharedLibrary)
	return readPage(ctx, d.conn, list{
		cte:     cte,
		cteArgs: cteArgs,
		columns: "id,name,icon,count,owner_name,target_dsid,target_account,auto_stop,created_at",
		source:  "resolved_hosting_list", where: where, filter: filter, sorts: scope.hostingSorts(),
	}, q, func(item *wire.Hosting) ([]any, *string) {
		return []any{&item.Id, &item.Name, &item.Icon, &item.Count, &item.Owner, &item.TargetDsid, &item.TargetAccount, &item.AutoStop, &item.CreatedAt}, &item.Cursor
	})
}

func (d *Db) Hosting(ctx context.Context, scope Scope, id string) (wire.Hosting, error) {
	where, args := d.hostingFilter(scope, "")
	cte, cteArgs := d.hostingListCte(scope.SharedLibrary)
	item, err := scanHosting(d.conn.QueryRowContext(ctx, cte+" SELECT id,name,icon,count,owner_name,target_dsid,target_account,auto_stop,created_at FROM resolved_hosting_list "+where+" AND id=?", slices.Concat(cteArgs, args, []any{id})...))
	return item, found(err)
}

func (d *Db) SelectHostings(ctx context.Context, scope Scope, query string) ([]string, error) {
	where, args := d.hostingFilter(scope, query)
	ids, err := collect(ctx, d.conn, value[string], "SELECT id FROM hostings "+where+" ORDER BY id LIMIT ?", append(args, wire.MaxSelectionSize+1)...)
	if err == nil && len(ids) > wire.MaxSelectionSize {
		return nil, fault.SelectionTooLarge
	}
	return ids, err
}

func (d *Db) HostingCount(ctx context.Context, scope Scope) (int64, error) {
	where, args := d.hostingFilter(scope, "")
	return value[int64](d.conn.QueryRowContext(ctx, "SELECT count(*) FROM hostings "+where, args...))
}

type HostingPackageRow struct {
	HostingId   string
	Id          string
	Name        string
	DisplayName string
	Bundle      string
	Source      wire.PackageSource
	SourceStore string
	Version     string
	MinimumOs   string
	ReleasedAt  string
	Icon        string
}

// HostingPackages loads the packages of multiple hosting sessions ordered identically to hosting_list.
func (d *Db) HostingPackages(ctx context.Context, hostingIds []string, sharedFallback bool) (map[string][]HostingPackageRow, error) {
	out := make(map[string][]HostingPackageRow, len(hostingIds))
	if len(hostingIds) == 0 {
		return out, nil
	}
	dispExpr, dispArgs := d.packageDisplayNameExpr("p", hostingBundleMeta("h", sharedFallback))
	rows, err := collect(ctx, d.conn, func(row scanner) (HostingPackageRow, error) {
		var r HostingPackageRow
		return r, row.Scan(&r.HostingId, &r.Id, &r.Name, &r.DisplayName, &r.Bundle, &r.Source, &r.SourceStore, &r.Version, &r.MinimumOs, &r.ReleasedAt, &r.Icon)
	}, `SELECT hp.hosting_id,p.id,p.name,`+dispExpr+` AS display_name,p.bundle,
  CASE WHEN p.source!='' THEN p.source WHEN p.app_id>0 THEN 'appstore' ELSE 'import' END,
  p.source_store,COALESCE(NULLIF(p.display_version,''),p.version),p.minimum_os,p.released_at,
  COALESCE((SELECT a.icon FROM app_assets a WHERE a.account_id=p.account_id AND a.app_id=p.app_id),'')
 FROM hosting_packages hp
 JOIN hostings h ON h.id=hp.hosting_id
 JOIN packages p ON p.id=hp.package_id
 WHERE hp.hosting_id IN (SELECT value FROM json_each(?))
 ORDER BY display_name COLLATE APP_TEXT, p.id`, slices.Concat(dispArgs, []any{jsonArray[string](hostingIds)})...)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.HostingId] = append(out[r.HostingId], r)
	}
	return out, nil
}

type NewHosting struct {
	Id, ReplaceId, SessionId, Owner, Name string
	TargetDsid, TargetAccount             string
	AutoStop                              bool
	Packages                              []string
	Limit                                 int64
	Sinfs                                 map[string]map[string][]byte
}

// CreateHosting reuses an existing identical hosting session or creates a new one within the owner's limit,
// optionally replacing h.ReplaceId atomically inside the same transaction.
func (d *Db) CreateHosting(ctx context.Context, scope Scope, h NewHosting) (string, error) {
	var outId string
	err := d.tx(ctx, func(tx *sql.Tx) error {
		if h.ReplaceId != "" {
			where, args := d.hostingFilter(scope, "")
			n, err := changed(ctx, tx, "DELETE FROM hostings "+where+" AND id=?", append(args, h.ReplaceId)...)
			if err != nil {
				return err
			}
			if n == 0 {
				return fault.NotFound
			}
		}
		var existingId string
		err := tx.QueryRowContext(ctx, duplicateHostingSql, h.Packages[0], h.Owner, h.TargetDsid, len(h.Packages), jsonArray[string](h.Packages)).Scan(&existingId)
		if err == nil {
			outId = existingId
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		count, err := value[int64](tx.QueryRowContext(ctx, "SELECT count(*) FROM hostings WHERE owner_id=?", h.Owner))
		if err != nil {
			return err
		}
		if count >= h.Limit {
			return fault.HostingLimit
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO hostings(id,created_at,creator_session_id,owner_id,owner_name,target_dsid,target_account,auto_stop) VALUES(?,?,?,?,?,?,?,?)", h.Id, now(), h.SessionId, h.Owner, h.Name, h.TargetDsid, h.TargetAccount, boolInt(h.AutoStop)); err != nil {
			return err
		}
		n, err := changed(ctx, tx, "INSERT INTO hosting_packages(hosting_id,package_id) SELECT ?,id FROM ready_packages WHERE id IN (SELECT value FROM json_each(?))", h.Id, jsonArray[string](h.Packages))
		if err != nil {
			return err
		}
		if n != int64(len(h.Packages)) {
			return fault.MissingPackage
		}
		for pkgId, byPath := range h.Sinfs {
			if len(byPath) > 0 {
				if err = saveHostingSinfsTx(ctx, tx, h.Id, pkgId, byPath); err != nil {
					return err
				}
			}
		}
		outId = h.Id
		return nil
	})
	return outId, err
}

// UpdateHostingAutoStop toggles auto_stop on an existing hosting session visible to scope.
func (d *Db) UpdateHostingAutoStop(ctx context.Context, scope Scope, id string, autoStop bool) error {
	where, args := d.hostingFilter(scope, "")
	n, err := changed(ctx, d.conn, "UPDATE hostings SET auto_stop=? "+where+" AND id=?", slices.Concat([]any{boolInt(autoStop)}, args, []any{id})...)
	if err != nil {
		return err
	}
	if n == 0 {
		return fault.NotFound
	}
	return nil
}

// ExpireAutoStopHosting removes id only if it exists and has auto_stop enabled.
func (d *Db) ExpireAutoStopHosting(ctx context.Context, id string) (bool, error) {
	n, err := changed(ctx, d.conn, "DELETE FROM hostings WHERE id=? AND auto_stop=1", id)
	return n > 0, err
}

// ClearHostings ends every hosting session. It also drops package rows whose hosting
// is already gone, which a connection without foreign keys could once leave.
func (d *Db) ClearHostings(ctx context.Context) error {
	_, err := d.conn.ExecContext(ctx, "DELETE FROM hosting_package_sinfs; DELETE FROM hosting_packages; DELETE FROM hostings")
	return err
}

// ExpireHostings removes hosting sessions by id regardless of owner and returns removed IDs.
// When autoStopOnly is true, only sessions with auto_stop=1 are removed.
func (d *Db) ExpireHostings(ctx context.Context, ids []string, autoStopOnly bool) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	query := "DELETE FROM hostings WHERE id IN (SELECT value FROM json_each(?))"
	if autoStopOnly {
		query += " AND auto_stop=1"
	}
	return collect(ctx, d.conn, value[string], query+" RETURNING id", jsonArray[string](ids))
}

// StopHostings ends the selected hosting sessions and returns their removed IDs.
// Stopping one that already ended is not an error; naming another owner's hosting session is,
// as if it did not exist.
func (d *Db) StopHostings(ctx context.Context, scope Scope, input wire.Selection) ([]string, error) {
	if f := input.Filter; f != nil {
		where, args := d.hostingFilter(scope, f.Query)
		return collect(ctx, d.conn, value[string], "DELETE FROM hostings "+where+" RETURNING id", args...)
	}
	where, args := d.hostingFilter(scope, "")
	ids := jsonArray[string](input.Ids)
	var stopped []string
	err := d.tx(ctx, func(tx *sql.Tx) error {
		if scope.Public && !scope.Service {
			foreign, err := exists(ctx, tx, "SELECT 1 FROM hostings WHERE owner_id!=? AND id IN (SELECT value FROM json_each(?))", scope.Owner, ids)
			if err != nil {
				return err
			}
			if foreign {
				return fault.NotFound
			}
		}
		var err error
		stopped, err = collect(ctx, tx, value[string], "DELETE FROM hostings "+where+" AND id IN (SELECT value FROM json_each(?)) RETURNING id", append(args, ids)...)
		return err
	})
	return stopped, err
}

type HostedFile struct {
	Id, Bundle, Version, Name string
	DisplayName               string
	Source                    wire.PackageSource
	SourceStore               string
	ProductId                 string
	Icon                      string
	BlobSha256                string
	Size                      int64
}

func scanHostedFile(row scanner) (HostedFile, error) {
	var f HostedFile
	return f, row.Scan(&f.Id, &f.Bundle, &f.Version, &f.Name, &f.DisplayName, &f.Source, &f.SourceStore, &f.ProductId, &f.Icon, &f.BlobSha256, &f.Size)
}

func (d *Db) hostedFileQuery(where string, sharedFallback bool) (string, []any) {
	dispExpr, dispArgs := d.packageDisplayNameExpr("p", hostingBundleMeta("h", sharedFallback))
	prodExpr, prodArgs := d.storeProductIdExpr("p")
	query := `SELECT p.id,p.bundle,p.version,p.name,` + dispExpr + ` AS display_name,
  CASE WHEN p.source!='' THEN p.source WHEN p.app_id>0 THEN 'appstore' ELSE 'import' END,
  p.source_store,` + prodExpr + `,
  COALESCE((SELECT a.icon FROM app_assets a WHERE a.account_id=p.account_id AND a.app_id=p.app_id),''),
  p.blob_sha256,p.size
 FROM ready_packages p
 JOIN hosting_packages hp ON hp.package_id=p.id
 JOIN hostings h ON h.id=hp.hosting_id
 WHERE ` + where
	return query, slices.Concat(dispArgs, prodArgs)
}

func (d *Db) HostedFiles(ctx context.Context, hostingId string, sharedFallback bool) ([]HostedFile, error) {
	query, dispArgs := d.hostedFileQuery("hp.hosting_id=? ORDER BY display_name COLLATE APP_TEXT, p.id", sharedFallback)
	return collect(ctx, d.conn, scanHostedFile, query, slices.Concat(dispArgs, []any{hostingId})...)
}

func (d *Db) HostedPackage(ctx context.Context, hostingId, fileId string, sharedFallback bool) (HostedFile, error) {
	query, dispArgs := d.hostedFileQuery("hp.hosting_id=? AND hp.package_id=?", sharedFallback)
	item, err := scanHostedFile(d.conn.QueryRowContext(ctx, query, slices.Concat(dispArgs, []any{hostingId, fileId})...))
	return item, found(err)
}

// HostedPackageBlob returns the blob hash of a package while the hosting session includes it.
func (d *Db) HostedPackageBlob(ctx context.Context, hostingId, fileId string) (string, error) {
	blobSha256, err := value[string](d.conn.QueryRowContext(ctx, "SELECT p.blob_sha256 FROM ready_packages p JOIN hosting_packages hp ON hp.package_id=p.id WHERE hp.hosting_id=? AND hp.package_id=?", hostingId, fileId))
	if errors.Is(err, sql.ErrNoRows) {
		return "", fault.NotFound
	}
	return blobSha256, err
}
