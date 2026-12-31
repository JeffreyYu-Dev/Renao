-- A file can also wait because the account has no room. SQLite can't change a CHECK, so this makes the
-- table anew, the same as before otherwise.
CREATE TABLE new_files (
    id                INTEGER PRIMARY KEY,
    folder_id         INTEGER NOT NULL REFERENCES folders (id) ON DELETE CASCADE,
    dir               TEXT NOT NULL, -- inside the folder, with /. Empty at the top
    name              TEXT NOT NULL,
    size              INTEGER NOT NULL,
    modified_ns       INTEGER NOT NULL,
    inode             INTEGER NOT NULL,
    executable        INTEGER NOT NULL,
    change            TEXT NOT NULL CHECK (change IN ('none', 'added', 'edited', 'moved', 'deleted')),
    moved_from        TEXT NOT NULL DEFAULT '', -- the path the server knows, if it's another one
    server_file       TEXT NOT NULL DEFAULT '', -- its id there. Empty if it has none
    server_version    TEXT NOT NULL DEFAULT '',
    server_executable INTEGER NOT NULL DEFAULT 0,
    content_id        BLOB, -- what's in that version
    sending           INTEGER NOT NULL DEFAULT 0,
    asked             TEXT NOT NULL DEFAULT '' CHECK (asked IN ('', 'moved', 'deleted')),
    waiting           TEXT NOT NULL DEFAULT ''
        CHECK (waiting IN ('', 'outdated', 'name_taken', 'unreadable', 'too_large', 'failing', 'storage_full')),
    retry_at          INTEGER NOT NULL DEFAULT 0, -- in seconds. 0 is not by itself
    branch            TEXT NOT NULL DEFAULT '', -- the side branch that server_version is on
    UNIQUE (folder_id, dir, name)
) STRICT;
INSERT INTO new_files (id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from, server_file, server_version,
        server_executable, content_id, sending, asked, waiting, retry_at, branch)
    SELECT id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from, server_file, server_version,
        server_executable, content_id, sending, asked, waiting, retry_at, branch FROM files;
DROP TABLE files;
ALTER TABLE new_files RENAME TO files;

CREATE INDEX files_changed ON files (folder_id, dir, name) WHERE change <> 'none';
CREATE INDEX files_added ON files (folder_id, inode) WHERE change = 'added';
CREATE INDEX files_waiting ON files (folder_id, waiting) WHERE waiting <> '';
CREATE INDEX files_to_change ON files (folder_id, id) WHERE (change = 'deleted' OR moved_from <> '' OR asked <> '');
CREATE INDEX files_large ON files (folder_id, dir, name) WHERE change <> 'none' AND size > 8388608;
CREATE INDEX files_on_server ON files (folder_id, server_file) WHERE server_file <> '';
