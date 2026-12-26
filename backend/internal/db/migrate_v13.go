package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

const (
	maxBagBytes       = 8_388_608
	legacyScopeLocal  = "local"
	legacyScopePublic = "public"
)

func decodeBag(raw []byte, bag *applekit.ServiceBag) error {
	if len(raw) > maxBagBytes {
		return errors.New("stored service bag exceeds size limit")
	}
	decoder := gob.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(bag); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("unexpected trailing service bag data")
	}
	return nil
}

type legacyAccount struct {
	id   string
	name string
}

type legacyLogin struct {
	login     string
	accountId string
}

type legacyDevice struct {
	id        string
	sessionId string
	accountId string
	updatedAt string
	record    applekit.DeviceRecord
}

type legacySession struct {
	id              string
	scope           string
	deviceId        string
	csrf            string
	expiresAt       int64
	authenticatedAt string
	lastSuccessAt   string
	storefront      string
	pod             string
	bag             []byte
	secrets         []byte
}

type legacyDrmKey struct {
	sessionId string
	dsid      string
	userId    int64
	label     string
	source    string
	secrets   []byte
	status    string
	updatedAt string
}

type legacyV12Snapshot struct {
	accounts []legacyAccount
	logins   []legacyLogin
	devices  []legacyDevice
	sessions []legacySession
	drmKeys  []legacyDrmKey
}

func readLegacyV12Tx(ctx context.Context, tx *sql.Tx) (legacyV12Snapshot, error) {
	var snap legacyV12Snapshot
	var err error

	snap.accounts, err = collect(ctx, tx, func(r scanner) (legacyAccount, error) {
		var a legacyAccount
		return a, r.Scan(&a.id, &a.name)
	}, `SELECT id,name FROM accounts`)
	if err != nil {
		return snap, err
	}

	snap.logins, err = collect(ctx, tx, func(r scanner) (legacyLogin, error) {
		var l legacyLogin
		return l, r.Scan(&l.login, &l.accountId)
	}, `SELECT login,account_id FROM account_logins`)
	if err != nil {
		return snap, err
	}

	snap.devices, err = collect(ctx, tx, func(r scanner) (legacyDevice, error) {
		var dev legacyDevice
		var uuidBytes []byte
		var routing string
		if err := r.Scan(
			&dev.id, &dev.sessionId, &dev.accountId, &dev.updatedAt,
			&uuidBytes, &dev.record.LocalUser, &dev.record.Settings.Model, &dev.record.Settings.OsVersion,
			&dev.record.Settings.Language, &dev.record.Settings.Locale, &dev.record.Settings.ComplianceId, &dev.record.Settings.TimeZone,
			&dev.record.IdmsGeneration, &dev.record.Idms, &routing, &dev.record.Amd, &dev.record.Storefront,
		); err != nil {
			return dev, err
		}
		if len(uuidBytes) == len(dev.record.Uuid) {
			copy(dev.record.Uuid[:], uuidBytes)
		}
		dev.record.Routing, _ = strconv.ParseUint(routing, 10, 64)
		return dev, nil
	}, `SELECT id,session_id,COALESCE(account_id,''),updated_at,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront FROM devices`)
	if err != nil {
		return snap, err
	}

	snap.sessions, err = collect(ctx, tx, func(r scanner) (legacySession, error) {
		var s legacySession
		var expires sql.NullInt64
		var deviceId sql.NullString
		if err := r.Scan(&s.id, &s.scope, &deviceId, &s.csrf, &expires, &s.authenticatedAt, &s.lastSuccessAt, &s.storefront, &s.pod, &s.bag, &s.secrets); err != nil {
			return s, err
		}
		s.deviceId = deviceId.String
		s.expiresAt = expires.Int64
		return s, nil
	}, `SELECT id,scope,device_id,csrf,expires_at,authenticated_at,last_success_at,storefront,pod,bag,secrets FROM sessions`)
	if err != nil {
		return snap, err
	}

	snap.drmKeys, err = collect(ctx, tx, func(r scanner) (legacyDrmKey, error) {
		var k legacyDrmKey
		return k, r.Scan(&k.sessionId, &k.dsid, &k.userId, &k.label, &k.source, &k.secrets, &k.status, &k.updatedAt)
	}, `SELECT session_id,dsid,user_id,label,source,secrets,status,updated_at FROM drm_keys`)
	return snap, err
}

func (d *Db) initKdfMetaTx(ctx context.Context, tx *sql.Tx) error {
	salt, err := vault.RandomSalt()
	if err != nil {
		return err
	}
	params := vault.DefKdfParams(d.public)
	paramsRaw, err := params.Marshal()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?,?),(?,?)`,
		metaKdfSaltKey, salt, metaKdfParamsKey, paramsRaw); err != nil {
		return err
	}
	d.kdfSalt = salt
	d.kdfParams = params
	return nil
}

func (d *Db) migrateV13Tx(ctx context.Context, tx *sql.Tx, script string, liveData bool) error {
	var snap legacyV12Snapshot
	var localKey []byte
	var err error
	if liveData {
		snap, err = readLegacyV12Tx(ctx, tx)
		if err != nil {
			return err
		}
		if !d.public {
			hasSecrets := false
			for _, s := range snap.sessions {
				if s.scope == legacyScopeLocal && len(s.secrets) > 0 {
					hasSecrets = true
					break
				}
			}
			if !hasSecrets {
				for _, k := range snap.drmKeys {
					if k.sessionId == LocalSessionId && len(k.secrets) > 0 {
						hasSecrets = true
						break
					}
				}
			}
			localKey, err = vault.LoadLocalKey(d.dir, hasSecrets)
			if err != nil {
				return err
			}
			defer clear(localKey)
		}
	}

	if _, err := tx.ExecContext(ctx, script); err != nil {
		return err
	}
	if err := d.initKdfMetaTx(ctx, tx); err != nil {
		return err
	}

	if !liveData {
		_, err := tx.ExecContext(ctx, "PRAGMA user_version=13")
		return err
	}

	// Map every legacy account id (DSID) to a fresh random accountAnch.
	// The empty id is the sentinel for unowned imported packages and must stay ''.
	anchByOld := make(map[string]string, len(snap.accounts))
	nameByOld := make(map[string]string, len(snap.accounts))
	for _, a := range snap.accounts {
		if a.id == "" {
			anchByOld[""] = ""
		} else {
			anchByOld[a.id] = NewId()
		}
		nameByOld[a.id] = a.name
	}

	// Ensure any orphan account references in migrated tables also exist in anchByOld.
	for _, table := range []string{"catalog", "packages", "app_assets", "app_version_lists", "app_versions", "app_platforms"} {
		ids, err := collect(ctx, tx, value[string], "SELECT DISTINCT account_anch FROM "+table)
		if err != nil {
			return err
		}
		for _, oldId := range ids {
			if _, ok := anchByOld[oldId]; !ok {
				if oldId == "" {
					anchByOld[""] = ""
				} else {
					anchByOld[oldId] = NewId()
				}
			}
		}
	}

	// Group legacy devices:
	// - In local mode, collect all local devices into localGuestDevices and track each account's latest local device id.
	// - In public mode, group devices by accountId (deduped by Uuid).
	devicesByOld := make(map[string][]vault.DeviceEntry)
	deviceOwner := make(map[string]string, len(snap.devices))
	latestByOldAccount := make(map[string]vault.DeviceEntry)
	localDeviceIds := make(map[string]bool, len(snap.devices))
	var localGuestDevices []vault.DeviceEntry
	for _, dev := range snap.devices {
		entry := vault.DeviceEntry{Id: dev.id, Record: dev.record, UpdatedAt: dev.updatedAt}
		if !d.public && dev.sessionId != LocalSessionId {
			continue
		}
		if dev.accountId != "" {
			if _, ok := anchByOld[dev.accountId]; !ok {
				anchByOld[dev.accountId] = NewId()
			}
			deviceOwner[dev.id] = dev.accountId
			if !d.public {
				if cur, ok := latestByOldAccount[dev.accountId]; !ok ||
					entry.UpdatedAt > cur.UpdatedAt ||
					(entry.UpdatedAt == cur.UpdatedAt && entry.Id > cur.Id) {
					latestByOldAccount[dev.accountId] = entry
				}
			}
		}
		if !d.public {
			localGuestDevices = append(localGuestDevices, entry)
			localDeviceIds[dev.id] = true
			continue
		}
		if dev.accountId == "" {
			continue
		}
		existing := devicesByOld[dev.accountId]
		dup := -1
		for i := range existing {
			if existing[i].Record.Uuid == entry.Record.Uuid {
				dup = i
				break
			}
		}
		if dup < 0 {
			devicesByOld[dev.accountId] = append(existing, entry)
		} else {
			cur := existing[dup]
			entryHasState := len(entry.Record.Idms) > 0 || len(entry.Record.Amd) > 0
			curHasState := len(cur.Record.Idms) > 0 || len(cur.Record.Amd) > 0
			if entry.UpdatedAt > cur.UpdatedAt || (entry.UpdatedAt == cur.UpdatedAt && entryHasState && !curHasState) {
				existing[dup] = entry
			}
		}
	}

	// Group legacy logins by accountId.
	loginsByOld := make(map[string][]string)
	for _, l := range snap.logins {
		if norm := vault.NormalizeLogin(l.login); norm != "" {
			loginsByOld[l.accountId] = append(loginsByOld[l.accountId], norm)
		}
	}

	// Preserve the actively signed-in device as LastDeviceId in local mode even when a newer spare exists.
	activeDeviceByOld := make(map[string]string)
	if !d.public {
		for _, s := range snap.sessions {
			if s.id == LocalSessionId && len(s.secrets) > 0 && localDeviceIds[s.deviceId] {
				if owner := deviceOwner[s.deviceId]; owner != "" {
					activeDeviceByOld[owner] = s.deviceId
				}
			}
		}
	}

	// Write accounts and account_logins envelopes.
	for oldId, anch := range anchByOld {
		if oldId == "" {
			if _, err := tx.ExecContext(ctx, "INSERT INTO accounts(anch,vault) VALUES('',X'')"); err != nil {
				return err
			}
			continue
		}
		var innerKey []byte
		if d.public {
			innerKey, err = vault.RandomKey()
			if err != nil {
				return err
			}
		} else {
			innerKey = append([]byte(nil), localKey...)
		}
		var av vault.AccountVault
		if !d.public {
			if activeId, ok := activeDeviceByOld[oldId]; ok {
				av.LastDeviceId = activeId
			} else if latest, ok := latestByOldAccount[oldId]; ok {
				av.LastDeviceId = latest.Id
			}
		} else {
			av.Devices = devicesByOld[oldId]
			if len(av.Devices) > 0 {
				best := av.Devices[0]
				for _, dev := range av.Devices[1:] {
					if dev.UpdatedAt > best.UpdatedAt || (dev.UpdatedAt == best.UpdatedAt && dev.Id > best.Id) {
						best = dev
					}
				}
				av.LastDeviceId = best.Id
			}
		}
		sealedAv, err := vault.SealAccountVault(innerKey, anch, av)
		if err != nil {
			clear(innerKey)
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO accounts(anch,vault) VALUES(?,?)", anch, sealedAv); err != nil {
			clear(innerKey)
			return err
		}

		writeEnvelope := func(domain vault.LoginDomain, val string) error {
			if val == "" {
				return nil
			}
			hash, outerKey, err := vault.DeriveLogin(ctx, domain, val, d.kdfSalt, d.kdfParams)
			if err != nil {
				return err
			}
			defer clear(outerKey)
			sealedInner, err := vault.SealInnerKey(outerKey, anch, innerKey)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO account_logins(hash,anch,sealed_av_inner_key) VALUES(?,?,?)
 ON CONFLICT(hash) DO UPDATE SET anch=excluded.anch,sealed_av_inner_key=excluded.sealed_av_inner_key`, hash, anch, sealedInner)
			return err
		}

		if err := writeEnvelope(vault.DomainDsid, oldId); err != nil {
			clear(innerKey)
			return err
		}
		for _, norm := range loginsByOld[oldId] {
			if err := writeEnvelope(vault.DomainLogin, norm); err != nil {
				clear(innerKey)
				return err
			}
		}
		clear(innerKey)
	}

	// Rewrite account_anch / owner_anch across non-vault tables.
	for oldId, anch := range anchByOld {
		if oldId == "" {
			continue
		}
		for _, table := range []string{"catalog", "packages", "app_assets", "app_version_lists", "app_versions", "app_platforms"} {
			if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET account_anch=? WHERE account_anch=?", anch, oldId); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE bundle_meta SET owner_anch=? WHERE owner_anch=?", AccountOwner(anch), AccountOwner(oldId)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE hostings SET owner_anch=? WHERE owner_anch=?", AccountOwner(anch), AccountOwner(oldId)); err != nil {
			return err
		}
	}

	// Rebuild sessions (local preserves Auth, DrmKeys, and GuestDevices; public revokes old sessions cleanly).
	for _, s := range snap.sessions {
		if d.public || s.scope == legacyScopePublic || s.id != LocalSessionId {
			// Public sessions cannot be re-encrypted without each browser's sessionKey; revoke so users sign in once cleanly.
			if _, err := tx.ExecContext(ctx, "INSERT INTO sessions(id,csrf,expires_at,vault) VALUES(?,?,0,NULL)", s.id, s.csrf); err != nil {
				return err
			}
			continue
		}

		sv := vault.SessionVault{
			GuestDevices: localGuestDevices,
		}
		if len(s.secrets) > 0 {
			legacySec, err := vault.OpenLegacySecrets(localKey, s.id, s.secrets)
			if err != nil {
				return fmt.Errorf("open legacy local session secrets: %w", err)
			}
			var params applekit.SessionParameters
			if len(s.bag) > 0 {
				_ = decodeBag(s.bag, &params.Bag)
			}
			params.Storefront = s.storefront
			params.Pod = s.pod
			params.AuthenticatedAt = parseTime(s.authenticatedAt)
			params.LastSuccessAt = parseTime(s.lastSuccessAt)
			oldDsid := deviceOwner[s.deviceId]
			if oldDsid != "" {
				login := ""
				if list := loginsByOld[oldDsid]; len(list) > 0 {
					login = list[0]
				}
				sv.Auth = &vault.AuthState{
					Password:      legacySec.Password,
					PasswordToken: legacySec.PasswordToken,
					Cookies:       slices.Clone(legacySec.Cookies),
					Parameters:    params,
					Login:         login,
					Name:          nameByOld[oldDsid],
					Dsid:          oldDsid,
					AccountAnch:   anchByOld[oldDsid],
				}
			}
			legacySec.Clear()
		}
		if (sv.Auth != nil || deviceOwner[s.deviceId] == "") && localDeviceIds[s.deviceId] {
			sv.DeviceId = s.deviceId
		}

		for _, k := range snap.drmKeys {
			if k.sessionId != LocalSessionId {
				continue
			}
			dsidUint, _ := strconv.ParseUint(k.dsid, 10, 64)
			if k.status == string(wire.DrmAbsent) {
				if dsidUint > 0 {
					sv.DrmKeys = append(sv.DrmKeys, vault.DrmKeyEntry{
						Dsid:   dsidUint,
						Label:  k.label,
						Source: wire.DrmKeySource(k.source),
					})
				}
				continue
			}
			if k.status != string(wire.DrmReady) || len(k.secrets) == 0 {
				continue
			}
			opened, err := vault.OpenLegacyDrmKey(localKey, LocalSessionId, k.dsid, k.secrets)
			if err != nil {
				return fmt.Errorf("open legacy local DRM key %s: %w", k.dsid, err)
			}
			sv.DrmKeys = append(sv.DrmKeys, vault.DrmKeyEntry{
				Dsid:      opened.Dsid,
				UserId:    opened.User,
				Label:     k.label,
				Source:    wire.DrmKeySource(k.source),
				Keys:      append([]vault.DrmKeyModel(nil), opened.Keys...),
				UpdatedAt: k.updatedAt,
			})
			opened.Clear()
		}

		var sealedSv []byte
		if sv.Auth != nil || len(sv.DrmKeys) > 0 || len(sv.GuestDevices) > 0 || sv.DeviceId != "" {
			sealedSv, err = vault.SealSessionVault(localKey, LocalSessionId, sv)
			if err != nil {
				sv.Clear()
				return err
			}
		}
		sv.Clear()
		if _, err := tx.ExecContext(ctx, "INSERT INTO sessions(id,csrf,expires_at,vault) VALUES(?,?,0,?)", s.id, s.csrf, sealedSv); err != nil {
			return err
		}
	}

	_, err = tx.ExecContext(ctx, "PRAGMA user_version=13")
	return err
}

func (d *Db) loadKdfMeta(ctx context.Context) error {
	var salt []byte
	var paramsRaw []byte
	if err := d.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", metaKdfSaltKey).Scan(&salt); err != nil {
		return fmt.Errorf("read kdf_salt: %w", err)
	}
	if len(salt) != vault.SaltSize {
		return fmt.Errorf("invalid kdf_salt length: %d", len(salt))
	}
	if err := d.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", metaKdfParamsKey).Scan(&paramsRaw); err != nil {
		return fmt.Errorf("read kdf_params: %w", err)
	}
	params, err := vault.ParseKdfParams(paramsRaw)
	if err != nil {
		return fmt.Errorf("parse kdf_params: %w", err)
	}
	wantMode := vault.LocalKdfMode
	if d.public {
		wantMode = vault.PublicKdfMode
	}
	if params.Mode != wantMode {
		return fmt.Errorf("database was initialized for %s mode and cannot be opened in %s mode", params.Mode, wantMode)
	}
	d.kdfSalt = salt
	d.kdfParams = params
	return nil
}

// Kdf returns a copy of the database's Argon2id salt and fixed parameters.
func (d *Db) Kdf() ([]byte, vault.KdfParams) {
	return append([]byte(nil), d.kdfSalt...), d.kdfParams
}

func (d *Db) verifyForeignKeys(ctx context.Context) error {
	rows, err := d.conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var table, parent string
		var rowId, fkid sql.NullInt64
		_ = rows.Scan(&table, &rowId, &parent, &fkid)
		return fmt.Errorf("foreign key violation after migration in %s -> %s (rowid=%d)", table, parent, rowId.Int64)
	}
	return rows.Err()
}
