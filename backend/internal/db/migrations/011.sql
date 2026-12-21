CREATE TABLE package_inspections (
 package_id TEXT PRIMARY KEY REFERENCES packages(id) ON DELETE CASCADE,
 file_size INTEGER NOT NULL,
 mtime_ns INTEGER NOT NULL,
 verify_status TEXT NOT NULL DEFAULT '',
 verify_full INTEGER NOT NULL DEFAULT 0 CHECK(verify_full IN (0,1)),
 details_json TEXT NOT NULL
);

PRAGMA user_version=11;
