-- Unified account/session vault schema v13.
-- Live data is transformed and re-keyed by migrateV13Tx in Go inside the same transaction.

DROP VIEW IF EXISTS hosting_list;
DROP VIEW IF EXISTS library;
DROP VIEW IF EXISTS transfers;
DROP VIEW IF EXISTS ready_packages;

DROP TRIGGER IF EXISTS search_packages_insert;
DROP TRIGGER IF EXISTS search_packages_delete;
DROP TRIGGER IF EXISTS search_packages_update;
DROP TRIGGER IF EXISTS search_hostings_insert;
DROP TRIGGER IF EXISTS search_hostings_delete;
DROP TRIGGER IF EXISTS search_hostings_update;

CREATE TABLE meta (
 key TEXT PRIMARY KEY,
 value BLOB NOT NULL
);

DROP TABLE IF EXISTS drm_keys;
DROP TABLE IF EXISTS devices;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS account_logins;
DROP TABLE IF EXISTS accounts;

CREATE TABLE accounts (
 anch TEXT PRIMARY KEY,
 vault BLOB NOT NULL
);

CREATE TABLE account_logins (
 hash BLOB PRIMARY KEY CHECK(length(hash)=32),
 anch TEXT NOT NULL REFERENCES accounts(anch) ON DELETE CASCADE,
 sealed_av_inner_key BLOB NOT NULL
);
CREATE INDEX account_logins_anch ON account_logins(anch);

CREATE TABLE sessions (
 id TEXT PRIMARY KEY,
 csrf TEXT NOT NULL,
 expires_at INTEGER NOT NULL DEFAULT 0,
 vault BLOB
);
CREATE INDEX sessions_expiry ON sessions(expires_at) WHERE id!='local';

-- Rename account_id -> account_anch on catalog, app_assets, app_platforms, and owner_id -> owner_anch on bundle_meta.
ALTER TABLE catalog RENAME COLUMN account_id TO account_anch;
ALTER TABLE app_assets RENAME COLUMN account_id TO account_anch;
ALTER TABLE app_platforms RENAME COLUMN account_id TO account_anch;
ALTER TABLE bundle_meta RENAME COLUMN owner_id TO owner_anch;

-- Rebuild app_version_lists and app_versions so FKs explicitly reference accounts(anch).
CREATE TABLE app_version_lists_new (
 account_anch TEXT NOT NULL REFERENCES accounts(anch),
 app_id INTEGER NOT NULL,
 revision TEXT NOT NULL,
 fetched_at TEXT NOT NULL,
 latest TEXT NOT NULL,
 PRIMARY KEY(account_anch,app_id)
);
INSERT INTO app_version_lists_new(account_anch,app_id,revision,fetched_at,latest)
 SELECT account_id,app_id,revision,fetched_at,latest FROM app_version_lists;

CREATE TABLE app_versions_new (
 account_anch TEXT NOT NULL,
 app_id INTEGER NOT NULL,
 version_id TEXT NOT NULL,
 position INTEGER NOT NULL,
 version TEXT NOT NULL DEFAULT '',
 build TEXT NOT NULL DEFAULT '',
 minimum_os TEXT NOT NULL DEFAULT '',
 released_at TEXT NOT NULL DEFAULT '',
 platforms INTEGER NOT NULL DEFAULT 0 CHECK(platforms>=0),
 PRIMARY KEY(account_anch,app_id,version_id),
 FOREIGN KEY(account_anch,app_id) REFERENCES app_version_lists_new(account_anch,app_id) ON DELETE CASCADE
);
INSERT INTO app_versions_new(account_anch,app_id,version_id,position,version,build,minimum_os,released_at,platforms)
 SELECT account_id,app_id,version_id,position,version,build,minimum_os,released_at,platforms FROM app_versions;

DROP TABLE app_versions;
DROP TABLE app_version_lists;
ALTER TABLE app_version_lists_new RENAME TO app_version_lists;
ALTER TABLE app_versions_new RENAME TO app_versions;
CREATE INDEX app_versions_position ON app_versions(account_anch,app_id,position,version_id) WHERE position>=0;

-- Rebuild packages so FK explicitly references accounts(anch).
CREATE TABLE packages_new (
 id TEXT PRIMARY KEY,
 account_anch TEXT NOT NULL REFERENCES accounts(anch),
 app_id INTEGER NOT NULL,
 name TEXT NOT NULL,
 created_at TEXT NOT NULL,
 bundle TEXT NOT NULL DEFAULT '',
 version TEXT NOT NULL DEFAULT '',
 display_version TEXT NOT NULL DEFAULT '',
 minimum_os TEXT NOT NULL DEFAULT '',
 size INTEGER CHECK(size>=0),
 version_id TEXT NOT NULL DEFAULT '',
 released_at TEXT NOT NULL DEFAULT '',
 source TEXT NOT NULL DEFAULT '' CHECK(source IN ('','appstore','store','import')),
 source_store TEXT NOT NULL DEFAULT '',
 cd_hash TEXT NOT NULL DEFAULT '',
 blob_sha256 TEXT NOT NULL DEFAULT '',
 cache_trusted INTEGER NOT NULL DEFAULT 0 CHECK(cache_trusted IN (0,1))
);
INSERT INTO packages_new(id,account_anch,app_id,name,created_at,bundle,version,display_version,minimum_os,size,version_id,released_at,source,source_store,cd_hash,blob_sha256,cache_trusted)
 SELECT id,account_id,app_id,name,created_at,bundle,version,display_version,minimum_os,size,version_id,released_at,source,source_store,cd_hash,blob_sha256,cache_trusted FROM packages;
DROP TABLE packages;
ALTER TABLE packages_new RENAME TO packages;
CREATE INDEX packages_account ON packages(account_anch,id);
CREATE INDEX packages_account_app ON packages(account_anch,app_id,id,size);
CREATE INDEX packages_app ON packages(app_id,id);
CREATE INDEX packages_name ON packages(name COLLATE APP_TEXT,id);
CREATE INDEX packages_created ON packages(created_at,id);
CREATE INDEX packages_bundle_version ON packages(bundle,version,display_version,cd_hash) WHERE size IS NOT NULL;
CREATE INDEX packages_blob_sha256 ON packages(blob_sha256) WHERE blob_sha256!='';
CREATE INDEX packages_trusted_app_version ON packages(app_id,version_id,id) WHERE size IS NOT NULL AND cache_trusted=1 AND version_id!='';
CREATE INDEX packages_trusted_bundle_cdhash ON packages(bundle,cd_hash,id) WHERE size IS NOT NULL AND cache_trusted=1 AND cd_hash!='';

-- Rebuild hostings without creator_session_id and with owner_anch.
CREATE TABLE hostings_new (
 id TEXT PRIMARY KEY,
 created_at TEXT NOT NULL,
 owner_anch TEXT NOT NULL DEFAULT '',
 owner_name TEXT NOT NULL DEFAULT '',
 target_dsid TEXT NOT NULL DEFAULT '',
 target_account TEXT NOT NULL DEFAULT '',
 auto_stop INTEGER NOT NULL DEFAULT 1 CHECK(auto_stop IN (0,1))
);
INSERT INTO hostings_new(id,created_at,owner_anch,owner_name,target_dsid,target_account,auto_stop)
 SELECT id,created_at,owner_id,owner_name,target_dsid,target_account,auto_stop FROM hostings;
DROP TABLE hostings;
ALTER TABLE hostings_new RENAME TO hostings;
CREATE INDEX hostings_owner_created ON hostings(owner_anch,created_at,id);
CREATE INDEX hostings_created ON hostings(created_at,id);

-- Recreate views with account_anch.
CREATE VIEW ready_packages AS
 SELECT id,account_anch,app_id,name,created_at,bundle,version,display_version,minimum_os,size,version_id,released_at,
  CASE WHEN source!='' THEN source WHEN app_id>0 THEN 'appstore' ELSE 'import' END AS source,
  source_store,cd_hash,blob_sha256,cache_trusted,
  COALESCE(NULLIF(display_version,''),version) AS shown_version
 FROM packages WHERE size IS NOT NULL;

CREATE VIEW transfers AS
 SELECT p.id,p.account_anch,p.app_id,p.name,p.created_at,d.session_id,d.version_id,d.status,d.received,d.total,d.speed,d.error,
  CASE WHEN p.source!='' THEN p.source WHEN p.app_id>0 THEN 'appstore' ELSE 'import' END AS source,
  p.source_store,d.store_bundle AS bundle
 FROM downloads d JOIN packages p ON p.id=d.package_id;

CREATE VIEW library AS
 SELECT id,account_anch,app_id,name,shown_version AS version,minimum_os,size,created_at,
  'done' AS status,size AS received,size AS total,0 AS speed,'' AS error,source,source_store,bundle,blob_sha256
 FROM ready_packages
 UNION ALL
 SELECT id,account_anch,app_id,name,'','',total,created_at,status,received,total,speed,error,source,source_store,bundle,'' AS blob_sha256
 FROM transfers WHERE status NOT IN ('done','canceled');

-- Recreate triggers on rebuilt packages and hostings.
CREATE TRIGGER search_packages_insert AFTER INSERT ON packages BEGIN
 INSERT INTO search_documents(source,entity_id,name,compact) VALUES('packages',new.id,fold(new.name),fold_compact(new.name));
END;
CREATE TRIGGER search_packages_delete AFTER DELETE ON packages BEGIN
 DELETE FROM search_documents WHERE source='packages' AND entity_id=old.id;
END;
CREATE TRIGGER search_packages_update AFTER UPDATE OF id,name ON packages BEGIN
 UPDATE search_documents SET entity_id=new.id,name=fold(new.name),compact=fold_compact(new.name)
  WHERE source='packages' AND entity_id=old.id;
END;

CREATE TRIGGER search_hostings_insert AFTER INSERT ON hostings BEGIN
 INSERT INTO search_documents(source,entity_id,name,compact) VALUES('hostings',new.id,fold(new.owner_name),fold_compact(new.owner_name));
END;
CREATE TRIGGER search_hostings_delete AFTER DELETE ON hostings BEGIN
 DELETE FROM search_documents WHERE source='hostings' AND entity_id=old.id;
END;
CREATE TRIGGER search_hostings_update AFTER UPDATE OF id,owner_name ON hostings BEGIN
 UPDATE search_documents SET entity_id=new.id,name=fold(new.owner_name),compact=fold_compact(new.owner_name)
  WHERE source='hostings' AND entity_id=old.id;
END;
