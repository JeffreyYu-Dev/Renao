-- The library's last change that this folder has heard of. What it says is in incoming.
ALTER TABLE folders ADD COLUMN heard INTEGER NOT NULL DEFAULT 0;

-- The server was asked to finish an upload, and hasn't answered yet. So it may have files that
-- nobody here knows by their ids there. That can be so for any upload from before this.
ALTER TABLE uploads ADD COLUMN asked INTEGER NOT NULL DEFAULT 0;
UPDATE uploads SET asked = 1;

-- What the server has that isn't here yet.
CREATE TABLE incoming (
    id           INTEGER PRIMARY KEY,
    folder_id    INTEGER NOT NULL REFERENCES folders (id) ON DELETE CASCADE,
    server_file  TEXT NOT NULL,
    version      TEXT NOT NULL,
    change       INTEGER NOT NULL, -- the library's number when the file last changed
    dir          TEXT NOT NULL,
    name         TEXT NOT NULL,
    size         INTEGER NOT NULL,
    modified_ns  INTEGER NOT NULL,
    executable   INTEGER NOT NULL,
    content_id   BLOB NOT NULL,
    deleted      INTEGER NOT NULL,

    -- Why it has to wait, and which row in files is in its way, if one is.
    waiting      TEXT NOT NULL DEFAULT ''
        CHECK (waiting IN ('', 'queued', 'outdated', 'name_taken', 'no_room', 'unwritable', 'failing')),
    retry_at     INTEGER NOT NULL DEFAULT 0, -- in seconds. 0 is not by itself
    behind       INTEGER NOT NULL DEFAULT 0,

    -- What's being done on disk right now. After a crash it's finished or undone.
    -- 'put' puts a new version in place, and 'old' removes the one that was there before.
    doing        TEXT NOT NULL DEFAULT '' CHECK (doing IN ('', 'put', 'old', 'move', 'delete')),
    -- What that file looks like, which version it is, and where it goes. By now there may be
    -- newer news.
    put_size               INTEGER NOT NULL DEFAULT 0,
    put_modified_ns        INTEGER NOT NULL DEFAULT 0,
    put_inode              INTEGER NOT NULL DEFAULT 0,
    put_executable         INTEGER NOT NULL DEFAULT 0,
    put_version            TEXT NOT NULL DEFAULT '',
    put_path               TEXT NOT NULL DEFAULT '',
    put_content_id         BLOB,
    put_version_executable INTEGER NOT NULL DEFAULT 0,
    UNIQUE (folder_id, server_file)
) STRICT;

CREATE INDEX incoming_waiting ON incoming (folder_id, waiting) WHERE waiting <> '';
CREATE INDEX incoming_behind ON incoming (folder_id, behind) WHERE behind <> 0;
CREATE INDEX incoming_doing ON incoming (folder_id) WHERE doing <> '';
-- What's ready: first deletes, then the rest, large files on their own.
CREATE INDEX incoming_ready ON incoming (folder_id, deleted, id) WHERE waiting = '';
CREATE INDEX incoming_large ON incoming (folder_id, id) WHERE waiting = '' AND size > 8388608;
