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
	ownerArgs    []any
	fallbackRoot bool
}

func bundleMetaOwner(s Scope) string {
	if s.ManagesAll() {
		return rootBundleMetaOwner
	}
	if s.Owner == "" {
		return ""
	}
	return AccountOwner(s.Owner)
}

func scopeBundleMeta(s Scope) bundleMetaRef {
	owner := bundleMetaOwner(s)
	if owner == "" {
		return bundleMetaRef{}
	}
	return bundleMetaRef{
		ownerExpr:    "?",
		ownerArgs:    []any{owner},
		fallbackRoot: !s.ManagesAll() && s.SharedLibrary,
	}
}

func hostingBundleMeta(hostAlias string, sharedFallback bool) bundleMetaRef {
	p := prefixAlias(hostAlias)
	return bundleMetaRef{
		ownerExpr:    "CASE WHEN " + p + "owner_anch LIKE ? THEN " + p + "owner_anch ELSE ? END",
		ownerArgs:    []any{AccountOwnerPrefix + "%", rootBundleMetaOwner},
		fallbackRoot: sharedFallback,
	}
}

// SetBundleCustomName sets or clears the user-defined display name for a bundle in scope.
func (d *Db) SetBundleCustomName(ctx context.Context, scope Scope, bundle, name string) error {
	owner := bundleMetaOwner(scope)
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
	if ref.ownerExpr == "" {
		return "''", nil
	}
	args := slices.Clone(ref.ownerArgs)
	own := "(SELECT bm.custom_name FROM bundle_meta bm WHERE bm.owner_anch=" + ref.ownerExpr + " AND bm.bundle_id=" + bundleExpr + ")"
	if !ref.fallbackRoot {
		return "COALESCE(" + own + ",'')", args
	}
	root := "(SELECT bm.custom_name FROM bundle_meta bm WHERE bm.owner_anch=? AND bm.bundle_id=" + bundleExpr + ")"
	args = append(args, rootBundleMetaOwner)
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
	if ref.ownerExpr == "" {
		return "0", nil
	}
	conds, args := searchMatchClauses("bm", q)
	if len(conds) == 0 {
		return "0", nil
	}
	prodExpr, prodArgs := d.storeProductIdExpr(alias)
	ownerArgs := slices.Clone(ref.ownerArgs)
	p := prefixAlias(alias)
	var ownerMatch string
	if !ref.fallbackRoot {
		ownerMatch = "bm.owner_anch=" + ref.ownerExpr
	} else {
		ownerMatch = "bm.owner_anch=COALESCE((SELECT bm2.owner_anch FROM bundle_meta bm2 WHERE bm2.owner_anch=" + ref.ownerExpr + " AND bm2.bundle_id=" + p + "bundle AND bm2.custom_name!=''),?)"
		ownerArgs = append(ownerArgs, rootBundleMetaOwner)
	}
	pred := "(" + p + "bundle!='' AND (" + prodExpr + ")='' AND EXISTS(" +
		"SELECT 1 FROM bundle_meta bm" +
		" WHERE bm.bundle_id=" + p + "bundle AND " + ownerMatch + " AND bm.custom_name!='' AND (" + strings.Join(conds, " OR ") + ")" +
		"))"
	return pred, slices.Concat(prodArgs, ownerArgs, args)
}
