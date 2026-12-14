-- Rename share schema entities to hosting.
DROP VIEW IF EXISTS share_list;
DROP TRIGGER IF EXISTS search_shares_insert;
DROP TRIGGER IF EXISTS search_shares_delete;
DROP TRIGGER IF EXISTS search_shares_update;

CREATE TABLE hostings (
 id TEXT PRIMARY KEY,
 created_at TEXT NOT NULL,
 creator_session_id TEXT REFERENCES sessions(id) ON DELETE SET NULL,
 owner_id TEXT NOT NULL DEFAULT '',
 owner_name TEXT NOT NULL DEFAULT '',
 target_dsid TEXT NOT NULL DEFAULT '',
 target_account TEXT NOT NULL DEFAULT ''
);
CREATE INDEX hostings_owner_created ON hostings(owner_id,created_at,id);
CREATE INDEX hostings_created ON hostings(created_at,id);

CREATE TABLE hosting_packages (
 hosting_id TEXT NOT NULL REFERENCES hostings(id) ON DELETE CASCADE,
 package_id TEXT NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
 PRIMARY KEY(hosting_id,package_id)
);
CREATE INDEX hosting_packages_package ON hosting_packages(package_id);

CREATE TABLE hosting_package_sinfs (
 hosting_id TEXT NOT NULL,
 package_id TEXT NOT NULL,
 sinf_path TEXT NOT NULL,
 sinf BLOB NOT NULL CHECK(length(sinf)>0),
 PRIMARY KEY(hosting_id,package_id,sinf_path),
 FOREIGN KEY(hosting_id,package_id) REFERENCES hosting_packages(hosting_id,package_id) ON DELETE CASCADE
);

INSERT INTO hostings(id,created_at,creator_session_id,owner_id,owner_name,target_dsid,target_account)
 SELECT id,created_at,creator_session_id,owner_id,owner_name,target_dsid,target_account FROM shares;
INSERT INTO hosting_packages(hosting_id,package_id)
 SELECT share_id,package_id FROM share_packages;
INSERT INTO hosting_package_sinfs(hosting_id,package_id,sinf_path,sinf)
 SELECT share_id,package_id,sinf_path,sinf FROM share_package_sinfs;

DROP TABLE share_package_sinfs;
DROP TABLE share_packages;
DROP TABLE shares;

CREATE VIEW hosting_list AS
 SELECT h.id,h.owner_id,h.owner_name,h.target_account,h.created_at,
  (SELECT count(*) FROM hosting_packages hp WHERE hp.hosting_id=h.id) AS count,
  p.name,COALESCE(a.icon,'') AS icon
 FROM hostings h
 JOIN packages p ON p.id=(SELECT hp.package_id FROM hosting_packages hp JOIN packages candidate ON candidate.id=hp.package_id
  WHERE hp.hosting_id=h.id ORDER BY candidate.name COLLATE APP_TEXT,candidate.id LIMIT 1)
 LEFT JOIN app_assets a ON a.account_id=p.account_id AND a.app_id=p.app_id;

CREATE TABLE table_preferences_new (
 session_id TEXT NOT NULL,
 resource TEXT NOT NULL CHECK(resource IN ('catalog','store','library','hosting')),
 sort TEXT NOT NULL,
 direction TEXT NOT NULL CHECK(direction IN ('asc','desc')),
 delisted INTEGER NOT NULL DEFAULT 0 CHECK(delisted IN (0,1)),
 mine INTEGER NOT NULL DEFAULT 0 CHECK(mine IN (0,1)),
 revision INTEGER NOT NULL DEFAULT 1 CHECK(revision>0),
 PRIMARY KEY(session_id,resource)
);
INSERT INTO table_preferences_new(session_id,resource,sort,direction,delisted,mine,revision)
 SELECT session_id,CASE WHEN resource='shares' THEN 'hosting' ELSE resource END,sort,direction,delisted,mine,revision
 FROM table_preferences;
DROP TABLE table_preferences;
ALTER TABLE table_preferences_new RENAME TO table_preferences;

DROP TRIGGER search_documents_insert;
DROP TRIGGER search_documents_delete;
DROP TRIGGER search_documents_update;
DROP TRIGGER search_catalog_insert;
DROP TRIGGER search_catalog_delete;
DROP TRIGGER search_catalog_update;
DROP TRIGGER search_packages_insert;
DROP TRIGGER search_packages_delete;
DROP TRIGGER search_packages_update;
DROP TABLE search_names;
DROP TABLE search_words;

CREATE TABLE search_documents_new (
 id INTEGER PRIMARY KEY,
 source TEXT NOT NULL CHECK(source IN ('catalog','packages','hostings')),
 entity_id TEXT NOT NULL,
 name TEXT NOT NULL,
 compact TEXT NOT NULL DEFAULT '',
 UNIQUE(source,entity_id)
);
INSERT INTO search_documents_new(id,source,entity_id,name,compact)
 SELECT id,CASE WHEN source='shares' THEN 'hostings' ELSE source END,entity_id,name,compact
 FROM search_documents;
DROP TABLE search_documents;
ALTER TABLE search_documents_new RENAME TO search_documents;

CREATE VIRTUAL TABLE search_names USING fts5(
 name, compact, content='search_documents', content_rowid='id', tokenize='trigram case_sensitive 1'
);
CREATE VIRTUAL TABLE search_words USING fts5(
 name, content='search_documents', content_rowid='id', tokenize='unicode61 remove_diacritics 0', prefix='2'
);
INSERT INTO search_names(search_names) VALUES('rebuild');
INSERT INTO search_words(search_words) VALUES('rebuild');

CREATE TRIGGER search_documents_insert AFTER INSERT ON search_documents BEGIN
 INSERT INTO search_names(rowid,name,compact) VALUES(new.id,new.name,new.compact);
 INSERT INTO search_words(rowid,name) VALUES(new.id,new.name);
END;
CREATE TRIGGER search_documents_delete AFTER DELETE ON search_documents BEGIN
 INSERT INTO search_names(search_names,rowid,name,compact) VALUES('delete',old.id,old.name,old.compact);
 INSERT INTO search_words(search_words,rowid,name) VALUES('delete',old.id,old.name);
END;
CREATE TRIGGER search_documents_update AFTER UPDATE OF name,compact ON search_documents
 WHEN old.name IS NOT new.name OR old.compact IS NOT new.compact BEGIN
 INSERT INTO search_names(search_names,rowid,name,compact) VALUES('delete',old.id,old.name,old.compact);
 INSERT INTO search_words(search_words,rowid,name) VALUES('delete',old.id,old.name);
 INSERT INTO search_names(rowid,name,compact) VALUES(new.id,new.name,new.compact);
 INSERT INTO search_words(rowid,name) VALUES(new.id,new.name);
END;

CREATE TRIGGER search_catalog_insert AFTER INSERT ON catalog BEGIN
 INSERT INTO search_documents(source,entity_id,name,compact) VALUES('catalog',new.id,fold(new.name),fold_compact(new.name));
END;
CREATE TRIGGER search_catalog_delete AFTER DELETE ON catalog BEGIN
 DELETE FROM search_documents WHERE source='catalog' AND entity_id=old.id;
END;
CREATE TRIGGER search_catalog_update AFTER UPDATE OF id,name ON catalog BEGIN
 UPDATE search_documents SET entity_id=new.id,name=fold(new.name),compact=fold_compact(new.name)
  WHERE source='catalog' AND entity_id=old.id;
END;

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

PRAGMA user_version=6;
