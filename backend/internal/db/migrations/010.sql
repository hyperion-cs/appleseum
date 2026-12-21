ALTER TABLE app_versions ADD COLUMN platforms INTEGER NOT NULL DEFAULT 0 CHECK(platforms>=0);

PRAGMA user_version=10;
