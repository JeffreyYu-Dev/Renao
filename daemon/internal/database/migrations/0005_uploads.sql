-- What the server has of each file: the last version that it and this computer agreed on.
ALTER TABLE files ADD COLUMN server_file TEXT NOT NULL DEFAULT ''; -- its id there. Empty if it has none
ALTER TABLE files ADD COLUMN server_version TEXT NOT NULL DEFAULT '';
ALTER TABLE files ADD COLUMN server_executable INTEGER NOT NULL DEFAULT 0;
ALTER TABLE files ADD COLUMN content_id BLOB; -- what's in that version

-- It's in an upload. Its row has to stay until the server has answered.
ALTER TABLE files ADD COLUMN sending INTEGER NOT NULL DEFAULT 0;

-- What the server was asked to do with it, until its answer is saved. If that gets lost,
-- there's no telling whether it did, so the server is told again where the file is.
ALTER TABLE files ADD COLUMN asked TEXT NOT NULL DEFAULT '' CHECK (asked IN ('', 'moved', 'deleted'));

-- Why it can't be uploaded for now. Any change to the file here clears that.
ALTER TABLE files ADD COLUMN waiting TEXT NOT NULL DEFAULT ''
    CHECK (waiting IN ('', 'outdated', 'name_taken', 'unreadable', 'too_large', 'failing'));
ALTER TABLE files ADD COLUMN retry_at INTEGER NOT NULL DEFAULT 0; -- in seconds. 0 is not by itself

CREATE INDEX files_waiting ON files (folder_id, waiting) WHERE waiting <> '';
-- What has to be moved or deleted there before anything is uploaded.
CREATE INDEX files_to_change ON files (folder_id, id) WHERE (change = 'deleted' OR moved_from <> '' OR asked <> '');
-- Large files, which aren't uploaded together with others.
CREATE INDEX files_large ON files (folder_id, dir, name) WHERE change <> 'none' AND size > 8388608;

-- Which file here is this one on the server?
CREATE INDEX files_on_server ON files (folder_id, server_file) WHERE server_file <> '';

-- Uploads that aren't finished. They're saved before the server hears of them.
CREATE TABLE uploads (
    id        TEXT PRIMARY KEY, -- the daemon picks it
    folder_id INTEGER NOT NULL REFERENCES folders (id) ON DELETE CASCADE,
    large     INTEGER NOT NULL  -- one large file, not many small ones
) STRICT;
CREATE INDEX uploads_folder ON uploads (folder_id);

-- The files in them, as they were when they were split into chunks.
CREATE TABLE upload_files (
    upload_id   TEXT NOT NULL REFERENCES uploads (id) ON DELETE CASCADE ON UPDATE CASCADE,
    position    INTEGER NOT NULL,
    file_id     INTEGER NOT NULL, -- in files
    path        TEXT NOT NULL,
    size        INTEGER NOT NULL,
    modified_ns INTEGER NOT NULL,
    inode       INTEGER NOT NULL,
    executable  INTEGER NOT NULL,
    server_file TEXT NOT NULL,
    based_on    TEXT NOT NULL,
    content_id  BLOB NOT NULL,
    chunks      BLOB NOT NULL,    -- 36 bytes for each: its name, and its size
    PRIMARY KEY (upload_id, position)
) STRICT;
