-- Scope virtual devices per session and track updated_at.
CREATE TEMP TABLE _session_devices AS
 SELECT id,device_id FROM sessions WHERE device_id IS NOT NULL;
UPDATE sessions SET device_id=NULL WHERE device_id IS NOT NULL;

CREATE TABLE devices_new (
 id TEXT PRIMARY KEY,
 session_id TEXT NOT NULL DEFAULT 'local',
 account_id TEXT REFERENCES accounts(id),
 uuid BLOB NOT NULL CHECK(length(uuid)=16),
 local_user_id TEXT NOT NULL,
 model TEXT NOT NULL,
 os_version TEXT NOT NULL,
 language TEXT NOT NULL,
 locale TEXT NOT NULL,
 compliance_id TEXT NOT NULL,
 time_zone TEXT NOT NULL,
 idms_generation INTEGER NOT NULL DEFAULT 0,
 idms BLOB,
 routing TEXT NOT NULL DEFAULT '0',
 amd BLOB,
 storefront TEXT NOT NULL DEFAULT '',
 updated_at TEXT NOT NULL DEFAULT '',
 UNIQUE(session_id,uuid)
);

INSERT INTO devices_new(id,session_id,account_id,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront,updated_at)
 SELECT d.id,
  COALESCE((SELECT sd.id FROM _session_devices sd JOIN sessions s ON s.id=sd.id WHERE sd.device_id=d.id ORDER BY s.authenticated_at DESC,s.id DESC LIMIT 1),'local'),
  d.account_id,d.uuid,d.local_user_id,d.model,d.os_version,d.language,d.locale,d.compliance_id,d.time_zone,d.idms_generation,d.idms,d.routing,d.amd,d.storefront,
  COALESCE(NULLIF((SELECT max(s.last_success_at) FROM _session_devices sd JOIN sessions s ON s.id=sd.id WHERE sd.device_id=d.id),''),strftime('%Y-%m-%dT%H:%M:%SZ','now'))
 FROM devices d;

DROP TABLE devices;
ALTER TABLE devices_new RENAME TO devices;
CREATE INDEX devices_account ON devices(account_id,id);
CREATE INDEX devices_session ON devices(session_id,updated_at DESC,id);

UPDATE sessions SET device_id=(
 SELECT sd.device_id FROM _session_devices sd JOIN devices d ON d.id=sd.device_id
 WHERE sd.id=sessions.id AND d.session_id=sessions.id
) WHERE id IN (SELECT id FROM _session_devices);
DROP TABLE _session_devices;

PRAGMA user_version=7;
