ALTER TABLE hostings ADD COLUMN auto_stop INTEGER NOT NULL DEFAULT 1 CHECK(auto_stop IN (0,1));
PRAGMA user_version=8;
