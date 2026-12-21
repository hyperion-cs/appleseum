CREATE TABLE bundle_meta_new (
 owner_id TEXT NOT NULL,
 bundle_id TEXT NOT NULL,
 custom_name TEXT NOT NULL DEFAULT '',
 search_norm TEXT NOT NULL DEFAULT '',
 search_compact TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(owner_id,bundle_id)
);

INSERT INTO bundle_meta_new(owner_id,bundle_id,custom_name,search_norm,search_compact)
 SELECT 'root',bundle_id,custom_name,search_norm,search_compact FROM bundle_meta;

DROP TABLE bundle_meta;
ALTER TABLE bundle_meta_new RENAME TO bundle_meta;

PRAGMA user_version=9;
