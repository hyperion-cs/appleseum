package db

import (
	"context"
	"slices"
	"strings"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/searchnorm"
)

const (
	rootBundleMetaOwner = "root"
)

type bundleMetaRef struct {
	ownerExpr    string
	ownerArg     string
	fallbackRoot bool
}

func scopeBundleMeta(s Scope) bundleMetaRef {
	if s.ManagesAll() {
		return bundleMetaRef{ownerArg: rootBundleMetaOwner}
	}
	if s.Owner == "" {
		return bundleMetaRef{}
	}
	return bundleMetaRef{ownerArg: AccountOwner(s.Owner), fallbackRoot: s.SharedLibrary}
}

func hostingBundleMeta(hostAlias string, sharedFallback bool) bundleMetaRef {
	p := prefixAlias(hostAlias)
	return bundleMetaRef{
		ownerExpr:    "CASE WHEN " + p + "owner_anch LIKE '" + AccountOwnerPrefix + "%' THEN " + p + "owner_anch ELSE '" + rootBundleMetaOwner + "' END",
		fallbackRoot: sharedFallback,
	}
}

// SetBundleCustomName sets or clears the user-defined display name for a bundle in scope.
func (d *Db) SetBundleCustomName(ctx context.Context, scope Scope, bundle, name string) error {
	owner := scopeBundleMeta(scope).ownerArg
	if owner == "" {
		return fault.ReadOnly
	}
	bundle = strings.TrimSpace(bundle)
	name = strings.TrimSpace(name)
	if bundle == "" {
		return fault.InvalidRequest
	}
	if name == "" {
		_, err := d.conn.ExecContext(ctx, "DELETE FROM bundle_meta WHERE owner_anch=? AND bundle_id=?", owner, bundle)
		return err
	}
	doc := searchnorm.PrepareDoc(name)
	_, err := d.conn.ExecContext(
		ctx,
		`INSERT INTO bundle_meta(owner_anch,bundle_id,custom_name,search_norm,search_compact) VALUES(?,?,?,?,?)
 ON CONFLICT(owner_anch,bundle_id) DO UPDATE SET custom_name=excluded.custom_name, search_norm=excluded.search_norm, search_compact=excluded.search_compact`,
		owner, bundle, name, doc.IndexNorm(), doc.IndexCompact(),
	)
	return err
}

// BundleRootCustomName returns the shared root custom name for bundle, if set.
func (d *Db) BundleRootCustomName(ctx context.Context, bundle string) (string, error) {
	bundle = strings.TrimSpace(bundle)
	if bundle == "" {
		return "", nil
	}
	return value[string](d.conn.QueryRowContext(
		ctx,
		"SELECT COALESCE((SELECT custom_name FROM bundle_meta WHERE owner_anch=? AND bundle_id=?),'')",
		rootBundleMetaOwner, bundle,
	))
}

func bundleCustomNameSubquery(bundleExpr string, ref bundleMetaRef) (string, []any) {
	if ref.ownerExpr == "" && ref.ownerArg == "" {
		return "''", nil
	}
	ownerCond := ref.ownerExpr
	var args []any
	if ownerCond == "" {
		ownerCond = "?"
		args = []any{ref.ownerArg}
	}
	own := "(SELECT bm.custom_name FROM bundle_meta bm WHERE bm.owner_anch=" + ownerCond + " AND bm.bundle_id=" + bundleExpr + ")"
	if !ref.fallbackRoot {
		return "COALESCE(" + own + ",'')", args
	}
	root := "(SELECT bm.custom_name FROM bundle_meta bm WHERE bm.owner_anch='" + rootBundleMetaOwner + "' AND bm.bundle_id=" + bundleExpr + ")"
	return "COALESCE(NULLIF(" + own + ",'')," + root + ",'')", args
}

func (d *Db) bundleCustomNameFor(sourceStoreExpr, bundleExpr string, ref bundleMetaRef) (string, []any) {
	prodExpr, prodArgs := d.storeProductIdFor(sourceStoreExpr, bundleExpr)
	sub, args := bundleCustomNameSubquery(bundleExpr, ref)
	return "CASE WHEN COALESCE(" + bundleExpr + ",'')!='' AND (" + prodExpr + ")='' THEN " + sub + " ELSE '' END", slices.Concat(prodArgs, args)
}

func (d *Db) bundleCustomNameExpr(alias string, ref bundleMetaRef) (string, []any) {
	p := prefixAlias(alias)
	return d.bundleCustomNameFor(p+"source_store", p+"bundle", ref)
}

func (d *Db) bundleMetaMatchPredicate(alias string, q searchnorm.Query, ref bundleMetaRef) (string, []any) {
	if ref.ownerExpr == "" && ref.ownerArg == "" {
		return "0", nil
	}
	conds, args := searchMatchClauses("bm", q)
	if len(conds) == 0 {
		return "0", nil
	}
	prodExpr, prodArgs := d.storeProductIdExpr(alias)
	ownerCond := ref.ownerExpr
	var ownerArgs []any
	if ownerCond == "" {
		ownerCond = "?"
		ownerArgs = []any{ref.ownerArg}
	}
	p := prefixAlias(alias)
	var ownerMatch string
	if !ref.fallbackRoot {
		ownerMatch = "bm.owner_anch=" + ownerCond
	} else {
		ownerMatch = "bm.owner_anch=COALESCE((SELECT bm2.owner_anch FROM bundle_meta bm2 WHERE bm2.owner_anch=" + ownerCond + " AND bm2.bundle_id=" + p + "bundle AND bm2.custom_name!=''),'" + rootBundleMetaOwner + "')"
	}
	pred := "(" + p + "bundle!='' AND (" + prodExpr + ")='' AND EXISTS(" +
		"SELECT 1 FROM bundle_meta bm" +
		" WHERE bm.bundle_id=" + p + "bundle AND " + ownerMatch + " AND bm.custom_name!='' AND (" + strings.Join(conds, " OR ") + ")" +
		"))"
	return pred, slices.Concat(prodArgs, ownerArgs, args)
}
