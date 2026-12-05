package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/wire"
)

const (
	versionOrderSql = "released_at DESC, CASE WHEN version_id GLOB '[0-9]*' AND version_id NOT GLOB '*[^0-9]*' THEN CAST(version_id AS INTEGER) ELSE 0 END DESC, created_at DESC, id DESC"
)

func (s Scope) groupKeySql(alias string) string {
	p := ""
	if alias != "" {
		p = alias + "."
	}
	base := "CASE WHEN " + p + "bundle!='' THEN 'b:'||" + p + "bundle WHEN " + p + "app_id>0 THEN 'a:'||" + p + "app_id ELSE 'p:'||" + p + "id END"
	if s.Public && !s.SharedLibrary {
		return p + "account_id||':'||(" + base + ")"
	}
	return base
}

var librarySorts = map[string]sortKey{
	"name":      {expr: "name COLLATE APP_TEXT"},
	"status":    {expr: "status"},
	"version":   {expr: "version COLLATE APP_TEXT"},
	"size":      {expr: "size", numeric: true},
	"speed":     {expr: "speed", numeric: true},
	"createdAt": {expr: "created_at"},
}

func libraryGroupedCte(scope Scope, mine bool, search string) (string, []any) {
	readyWhere, readyArgs := scope.readyFilter(mine)
	readyWhere, readyArgs = searchFilter(packageSearch, readyWhere, readyArgs, search)
	transferWhere, transferArgs := scope.transferFilter()
	transferWhere, transferArgs = searchFilter(packageSearch, transferWhere, transferArgs, search)

	groupKey := scope.groupKeySql("")
	cte := `WITH visible_ready AS (
  SELECT id,account_id,app_id,name,shown_version,minimum_os,released_at,size,created_at,version_id,source,
   (` + groupKey + `) AS group_key,
   (? OR account_id=?) AS can_manage
  FROM ready_packages ` + readyWhere + `
 ),
 ranked_ready AS (
  SELECT id,account_id,app_id,name,shown_version,minimum_os,released_at,size,source,
   MAX(created_at) OVER (PARTITION BY group_key) AS created_at,
   MAX(can_manage) OVER (PARTITION BY group_key) AS can_manage,
   COUNT(*) OVER (PARTITION BY group_key) AS version_count,
   group_key,
   ROW_NUMBER() OVER (PARTITION BY group_key ORDER BY ` + versionOrderSql + `) AS rn
  FROM visible_ready
 ),
 grouped_library AS (
  SELECT id,account_id,app_id,name,shown_version AS version,minimum_os,released_at,size,created_at,
   'done' AS status,size AS received,size AS total,0 AS speed,'' AS error,
   can_manage,version_count,group_key,source
  FROM ranked_ready WHERE rn=1
  UNION ALL
  SELECT id,account_id,app_id,name,'','','',total,created_at,
   status,received,total,speed,error,
   (? OR account_id=?) AS can_manage,1 AS version_count,'t:'||id AS group_key,source
  FROM transfers ` + transferWhere + `
 )`
	args := slices.Concat(
		[]any{scope.ManagesAll(), scope.Owner}, readyArgs,
		[]any{scope.ManagesAll(), scope.Owner}, transferArgs,
	)
	return cte, args
}

func (d *Db) Library(ctx context.Context, scope Scope, q Query) (wire.LibraryPage, error) {
	cte, cteArgs := libraryGroupedCte(scope, q.Mine, q.Search)
	page, err := readPage(ctx, d.conn, list{
		cte:     cte,
		cteArgs: cteArgs,
		columns: "id,app_id,name,version,minimum_os,released_at,version_count,size,created_at,status,received,total,speed,error," +
			scope.packageIconSql("grouped_library") + "," +
			"can_manage",
		source: "grouped_library", where: "WHERE 1=1", sorts: librarySorts,
	}, q, func(item *wire.LibraryItem) ([]any, *string) {
		return []any{&item.Id, &item.AppId, &item.Name, &item.Version, &item.MinimumOs, &item.ReleasedAt, &item.VersionCount,
			&item.Size, &item.CreatedAt, &item.Status, &item.Received, &item.Total, &item.Speed, &item.Error, &item.Icon, &item.CanManage}, &item.Cursor
	})
	d.terminalMu.Lock()
	defer d.terminalMu.Unlock()
	for i := range page.Items {
		item := &page.Items[i]
		if end, ok := d.terminal[item.Id]; ok {
			item.Status, item.Error, item.Speed = end.status, end.code, 0
			if item.Status == wire.Canceling || item.Status == wire.Canceled {
				item.Status, item.Error = wire.Canceled, ""
			}
		}
	}
	return page, err
}

type LibraryEntry struct {
	Id, Owner, GroupKey string
	AppId               int64
	Status              wire.DownloadStatus
	Source              wire.PackageSource
}

// LibrarySelection resolves a selection to visible entries. Explicit IDs must
// all be visible; a bounded selection fails rather than truncates.
func (d *Db) LibrarySelection(ctx context.Context, scope Scope, input wire.Selection, bounded bool) ([]LibraryEntry, error) {
	f := input.Filter
	where, args := scope.libraryFilter(f != nil && f.Mine)
	if f != nil {
		where, args = searchFilter(packageSearch, where, args, f.Query)
	} else {
		where += " AND id IN (SELECT value FROM json_each(?))"
		args = append(args, jsonArray[string](input.Ids))
	}
	query := "SELECT id,app_id,status,account_id,source," +
		"CASE WHEN status='done' THEN COALESCE((SELECT " + scope.groupKeySql("r") + " FROM ready_packages r WHERE r.id=library.id),'') ELSE '' END " +
		"FROM library " + where + " ORDER BY id"
	if bounded {
		query += " LIMIT ?"
		args = append(args, wire.MaxSelectionSize+1)
	}
	entries, err := collect(ctx, d.conn, func(row scanner) (LibraryEntry, error) {
		var e LibraryEntry
		return e, row.Scan(&e.Id, &e.AppId, &e.Status, &e.Owner, &e.Source, &e.GroupKey)
	}, query, args...)
	switch {
	case err != nil:
		return nil, err
	case bounded && len(entries) > wire.MaxSelectionSize:
		return nil, fault.SelectionTooLarge
	case f == nil && len(entries) != len(input.Ids):
		return nil, fault.NotFound
	}
	return entries, nil
}

type GroupedLibraryEntry struct {
	LibraryEntry
	CanManage    bool
	VersionCount int
}

func (d *Db) collectGroupedSelection(ctx context.Context, query string, args []any, bounded bool, exactCount int) ([]GroupedLibraryEntry, error) {
	if bounded {
		query += " LIMIT ?"
		args = append(args, wire.MaxSelectionSize+1)
	}
	entries, err := collect(ctx, d.conn, func(row scanner) (GroupedLibraryEntry, error) {
		var e GroupedLibraryEntry
		return e, row.Scan(&e.Id, &e.AppId, &e.Status, &e.Owner, &e.Source, &e.GroupKey, &e.CanManage, &e.VersionCount)
	}, query, args...)
	switch {
	case err != nil:
		return nil, err
	case bounded && len(entries) > wire.MaxSelectionSize:
		return nil, fault.SelectionTooLarge
	case exactCount >= 0 && len(entries) != exactCount:
		return nil, fault.NotFound
	}
	return entries, nil
}

// LibraryGroupedSelection resolves a selection against grouped library rows.
func (d *Db) LibraryGroupedSelection(ctx context.Context, scope Scope, input wire.Selection, bounded bool) ([]GroupedLibraryEntry, error) {
	if f := input.Filter; f != nil {
		cte, cteArgs := libraryGroupedCte(scope, f.Mine, f.Query)
		query := cte + " SELECT id,app_id,status,account_id,source,group_key,can_manage,version_count FROM grouped_library ORDER BY id"
		return d.collectGroupedSelection(ctx, query, cteArgs, bounded, -1)
	}

	readyWhere, readyArgs := scope.readyFilter(false)
	where, args := scope.libraryFilter(false)
	where += " AND id IN (SELECT value FROM json_each(?))"
	args = append(args, jsonArray[string](input.Ids))
	groupSql := scope.groupKeySql("")
	cte := `WITH selected AS (
  SELECT id,app_id,status,account_id,source FROM library ` + where + `
 ),
 selected_groups AS (
  SELECT DISTINCT (` + groupSql + `) AS group_key FROM ready_packages ` + readyWhere + ` AND id IN (SELECT id FROM selected)
 ),
 visible_ready AS (
  SELECT id,account_id,(` + groupSql + `) AS group_key,(? OR account_id=?) AS can_manage
  FROM ready_packages ` + readyWhere + ` AND (` + groupSql + `) IN (SELECT group_key FROM selected_groups)
 ),
 group_stats AS (
  SELECT group_key,COUNT(*) AS version_count,MAX(can_manage) AS can_manage
  FROM visible_ready GROUP BY group_key
 )`
	query := cte + ` SELECT s.id,s.app_id,s.status,s.account_id,s.source,COALESCE(vr.group_key,''),
  CASE WHEN s.status='done' THEN COALESCE(gs.can_manage,0) ELSE (? OR s.account_id=?) END,
  CASE WHEN s.status='done' THEN COALESCE(gs.version_count,1) ELSE 1 END
 FROM selected s
 LEFT JOIN visible_ready vr ON vr.id=s.id
 LEFT JOIN group_stats gs ON gs.group_key=vr.group_key
 ORDER BY s.id`
	allArgs := slices.Concat(
		args,
		readyArgs,
		[]any{scope.ManagesAll(), scope.Owner}, readyArgs,
		[]any{scope.ManagesAll(), scope.Owner},
	)
	return d.collectGroupedSelection(ctx, query, allArgs, bounded, len(input.Ids))
}

// SelectReadyEntries resolves either a filter-based grouped selection or explicit package IDs.
func (d *Db) SelectReadyEntries(ctx context.Context, scope Scope, input wire.Selection) ([]LibraryEntry, error) {
	if input.Filter != nil {
		grouped, err := d.LibraryGroupedSelection(ctx, scope, input, true)
		if err != nil {
			return nil, err
		}
		entries := make([]LibraryEntry, len(grouped))
		for i, g := range grouped {
			entries[i] = g.LibraryEntry
		}
		return entries, nil
	}
	return d.LibrarySelection(ctx, scope, input, true)
}

// PackageVersions returns all visible ready versions belonging to the same app group as id.
func (d *Db) PackageVersions(ctx context.Context, scope Scope, mine bool, id string) ([]wire.LibraryVersion, error) {
	var groupKey string
	groupSql := scope.groupKeySql("")
	readyWhere, readyArgs := scope.readyFilter(false)
	if err := d.conn.QueryRowContext(ctx, "SELECT "+groupSql+" FROM ready_packages "+readyWhere+" AND id=?", append(readyArgs, id)...).Scan(&groupKey); err != nil {
		return nil, found(err)
	}
	list := func(onlyMine bool) ([]wire.LibraryVersion, error) {
		listWhere, listArgs := scope.readyFilter(onlyMine)
		return collect(ctx, d.conn, func(row scanner) (wire.LibraryVersion, error) {
			var v wire.LibraryVersion
			var owner string
			err := row.Scan(&v.Id, &v.Version, &v.MinimumOs, &v.ReleasedAt, &v.Size, &v.CreatedAt, &owner)
			v.CanManage = scope.Owns(owner)
			return v, err
		}, "SELECT id,shown_version,minimum_os,released_at,size,created_at,account_id FROM ready_packages "+
			listWhere+" AND ("+groupSql+")=? ORDER BY "+versionOrderSql, append(listArgs, groupKey)...)
	}
	versions, err := list(mine)
	if err == nil && mine && !slices.ContainsFunc(versions, func(v wire.LibraryVersion) bool { return v.Id == id }) {
		// Fall back to full scope if caller opened a shared package directly while mine=true.
		versions, err = list(false)
	}
	if err != nil {
		return nil, err
	}
	if versions == nil {
		versions = []wire.LibraryVersion{}
	}
	return versions, nil
}

// LibraryVersionGroups returns all visible ready versions for the app groups named by ids,
// preserving the input ID order and deduplicating repeated groups.
func (d *Db) LibraryVersionGroups(ctx context.Context, scope Scope, mine bool, ids []string) ([]wire.LibraryVersionGroup, error) {
	groupSql := scope.groupKeySql("")
	readyWhere, readyArgs := scope.readyFilter(false)
	idsJson := jsonArray[string](ids)
	type resolvedTarget struct {
		id, groupKey string
	}
	targets, err := collect(ctx, d.conn, func(row scanner) (resolvedTarget, error) {
		var t resolvedTarget
		return t, row.Scan(&t.id, &t.groupKey)
	}, "SELECT id,("+groupSql+") FROM ready_packages "+readyWhere+" AND id IN (SELECT value FROM json_each(?))", append(readyArgs, idsJson)...)
	if err != nil {
		return nil, err
	}
	if len(targets) != len(ids) {
		return nil, fault.NotFound
	}
	groupById := make(map[string]string, len(targets))
	seenGroups := make(map[string]bool, len(targets))
	groupOrder := make([]string, 0, len(targets))
	groupKeys := make([]string, 0, len(targets))
	for _, t := range targets {
		groupById[t.id] = t.groupKey
	}
	for _, id := range ids {
		gk := groupById[id]
		if !seenGroups[gk] {
			seenGroups[gk] = true
			groupOrder = append(groupOrder, id)
			groupKeys = append(groupKeys, gk)
		}
	}

	grouped := make(map[string]*wire.LibraryVersionGroup, len(groupKeys))
	loadRows := func(onlyMine bool, keys []string) error {
		listWhere, listArgs := scope.readyFilter(onlyMine)
		query := "SELECT id,name,shown_version,minimum_os,released_at,size,created_at,account_id,(" + groupSql + ")," +
			scope.packageIconSql("ready_packages") + " " +
			"FROM ready_packages " + listWhere + " AND (" + groupSql + ") IN (SELECT value FROM json_each(?)) ORDER BY " + versionOrderSql
		allArgs := append(listArgs, jsonArray[string](keys))

		type versionRow struct {
			groupKey string
			name     string
			icon     string
			version  wire.LibraryVersion
		}
		rows, err := collect(ctx, d.conn, func(row scanner) (versionRow, error) {
			var vr versionRow
			var owner string
			err := row.Scan(&vr.version.Id, &vr.name, &vr.version.Version, &vr.version.MinimumOs, &vr.version.ReleasedAt,
				&vr.version.Size, &vr.version.CreatedAt, &owner, &vr.groupKey, &vr.icon)
			vr.version.CanManage = scope.Owns(owner)
			return vr, err
		}, query, allArgs...)
		if err != nil {
			return err
		}
		for _, r := range rows {
			g, ok := grouped[r.groupKey]
			if !ok {
				g = &wire.LibraryVersionGroup{Name: r.name, Icon: r.icon, Versions: []wire.LibraryVersion{}}
				grouped[r.groupKey] = g
			}
			if g.Icon == "" && r.icon != "" {
				g.Icon = r.icon
			}
			g.Versions = append(g.Versions, r.version)
		}
		return nil
	}

	if err := loadRows(mine, groupKeys); err != nil {
		return nil, err
	}
	if mine {
		var missing []string
		for _, gk := range groupKeys {
			if _, ok := grouped[gk]; !ok {
				missing = append(missing, gk)
			}
		}
		if len(missing) > 0 {
			if err := loadRows(false, missing); err != nil {
				return nil, err
			}
		}
	}
	result := make([]wire.LibraryVersionGroup, 0, len(groupOrder))
	for _, id := range groupOrder {
		gk := groupById[id]
		if g, ok := grouped[gk]; ok {
			g.Id = id
			result = append(result, *g)
		}
	}
	return result, nil
}

type ExportRecord struct {
	Id, Name, Version, Icon string
	AppId                   int64
}

func (d *Db) ExportRecords(ctx context.Context, ids []string) ([]ExportRecord, error) {
	return collect(ctx, d.conn, func(row scanner) (ExportRecord, error) {
		var r ExportRecord
		return r, row.Scan(&r.Id, &r.AppId, &r.Name, &r.Version, &r.Icon)
	}, "SELECT id,app_id,name,shown_version,COALESCE((SELECT icon FROM app_assets a WHERE a.account_id=ready_packages.account_id AND a.app_id=ready_packages.app_id),'') FROM ready_packages WHERE id IN (SELECT value FROM json_each(?)) ORDER BY id", jsonArray[string](ids))
}

// DeletePackages removes published files unless a share includes one of them.
// When stopShares is true, shares owned within shareScope that reference these
// packages are stopped atomically in the same transaction before file removal.
func (d *Db) DeletePackages(ctx context.Context, shareScope Scope, ids []string, stopShares bool) error {
	moved := []string{}
	idsJson := jsonArray[string](ids)
	err := d.tx(ctx, func(tx *sql.Tx) error {
		if stopShares {
			if shareScope.Public && !shareScope.Service {
				foreign, err := exists(ctx, tx, "SELECT 1 FROM share_packages sp JOIN shares s ON s.id=sp.share_id WHERE sp.package_id IN (SELECT value FROM json_each(?)) AND s.owner_id!=?", idsJson, shareScope.Owner)
				if err != nil {
					return err
				}
				if foreign {
					return fault.ReadOnly
				}
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM shares WHERE id IN (SELECT DISTINCT share_id FROM share_packages WHERE package_id IN (SELECT value FROM json_each(?)))", idsJson); err != nil {
				return err
			}
		} else {
			shared, err := exists(ctx, tx, "SELECT 1 FROM share_packages WHERE package_id IN (SELECT value FROM json_each(?))", idsJson)
			if err != nil {
				return err
			}
			if shared {
				return fault.SharedFiles
			}
		}
		for _, id := range ids {
			path := d.PackagePath(id)
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fault.StorageFailed
			}
			if err = os.Rename(path, path+".delete"); err != nil {
				return err
			}
			moved = append(moved, id)
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM packages WHERE id IN (SELECT value FROM json_each(?)) AND size IS NOT NULL", idsJson)
		return err
	})
	if err != nil {
		for _, id := range moved {
			path := d.PackagePath(id)
			err = errors.Join(err, os.Rename(path+".delete", path))
		}
		return err
	}
	for _, id := range moved {
		err = errors.Join(err, os.Remove(d.PackagePath(id)+".delete"))
	}
	return err
}

func (d *Db) PackageExists(ctx context.Context, id string) (bool, error) {
	return exists(ctx, d.conn, "SELECT 1 FROM packages WHERE id=?", id)
}

type PackageDetailRow struct {
	Id          string
	Owner       string
	AppId       string
	Source      wire.PackageSource
	SourceStore string
	Name        string
	Bundle      string
	Version     string
	MinimumOs   string
	ReleasedAt  string
	Size        int64
	CreatedAt   string
	Status      wire.DownloadStatus
	CanManage   bool
}

func (d *Db) PackageDetailRecord(ctx context.Context, scope Scope, id string) (PackageDetailRow, error) {
	where, args := scope.libraryFilter(false)
	where += " AND id=?"
	args = append(args, id)
	var row PackageDetailRow
	err := d.conn.QueryRowContext(ctx,
		`SELECT l.id,l.account_id,l.app_id,l.source,
  COALESCE(r.source_store,''),
  l.name,
  COALESCE(r.bundle,''),
  l.version,l.minimum_os,
  COALESCE(r.released_at,''),
  COALESCE(l.size,0),l.created_at,l.status
 FROM (SELECT id,account_id,app_id,source,name,version,minimum_os,size,created_at,status FROM library `+where+`) l
 LEFT JOIN ready_packages r ON r.id=l.id`, args...).Scan(
		&row.Id, &row.Owner, &row.AppId, &row.Source, &row.SourceStore, &row.Name, &row.Bundle,
		&row.Version, &row.MinimumOs, &row.ReleasedAt, &row.Size, &row.CreatedAt, &row.Status,
	)
	if err != nil {
		return PackageDetailRow{}, found(err)
	}
	row.CanManage = scope.Owns(row.Owner)
	return row, nil
}

// ReadyPackages returns every ungrouped finished package visible to scope, ordered for store-admin selection.
func (d *Db) ReadyPackages(ctx context.Context, scope Scope, search string, limit int) ([]wire.LibraryItem, error) {
	where, args := scope.readyFilter(false)
	where, args = searchFilter(packageSearch, where, args, search)
	if limit <= 0 {
		limit = 1_000
	}
	args = append(args, limit)
	query := "SELECT id,app_id,name,shown_version,minimum_os,released_at,size,created_at," +
		scope.packageIconSql("ready_packages") + " " +
		"FROM ready_packages " + where +
		" ORDER BY name COLLATE APP_TEXT, " + versionOrderSql + " LIMIT ?"
	return collect(ctx, d.conn, func(row scanner) (wire.LibraryItem, error) {
		var item wire.LibraryItem
		err := row.Scan(
			&item.Id, &item.AppId, &item.Name, &item.Version, &item.MinimumOs,
			&item.ReleasedAt, &item.Size, &item.CreatedAt, &item.Icon,
		)
		item.VersionCount = 1
		item.Status = wire.Done
		item.Received = item.Size
		item.Total = item.Size
		item.CanManage = true
		return item, err
	}, query, args...)
}

// StoreLibraryEntry summarizes one ready package for store in-library matching.
type StoreLibraryEntry struct {
	Bundle       string
	ShownVersion string
	Version      string
	CdHash       string
}

// StoreLibrarySnapshot returns ready package metadata visible to scope for matching store entries.
func (d *Db) StoreLibrarySnapshot(ctx context.Context, scope Scope) ([]StoreLibraryEntry, error) {
	where, args := scope.readyFilter(false)
	where += " AND bundle!=''"
	return collect(ctx, d.conn, func(row scanner) (StoreLibraryEntry, error) {
		var e StoreLibraryEntry
		return e, row.Scan(&e.Bundle, &e.ShownVersion, &e.Version, &e.CdHash)
	}, "SELECT bundle,shown_version,version,cd_hash FROM ready_packages "+where, args...)
}

func (d *Db) UpdatePackageSize(ctx context.Context, id string, size int64) error {
	n, err := changed(ctx, d.conn, "UPDATE packages SET size=? WHERE id=? AND size IS NOT NULL", size, id)
	if err != nil {
		return err
	}
	if n != 1 {
		return fault.NotFound
	}
	return nil
}

// found turns a missing row into the API's not_found code.
func found(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fault.NotFound
	}
	return err
}
