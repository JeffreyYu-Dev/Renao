-- Each folder belongs to whoever chose it, and to a library on the server.
CREATE TABLE new_folders (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    TEXT NOT NULL DEFAULT '',   -- empty until somebody signs in
    path       TEXT NOT NULL,
    position   INTEGER NOT NULL,
    marker     TEXT NOT NULL DEFAULT '',
    library_id TEXT,                       -- none in a folder that syncs as part of another
    on_server  INTEGER NOT NULL DEFAULT 0, -- the server has that library
    UNIQUE (user_id, path),
    UNIQUE (user_id, library_id)
) STRICT;
INSERT INTO new_folders (id, path, position, marker) SELECT id, path, position, marker FROM folders;
-- Ids of folders that are gone aren't used again.
DELETE FROM sqlite_sequence WHERE name = 'new_folders';
INSERT INTO sqlite_sequence (name, seq) SELECT 'new_folders', seq FROM sqlite_sequence WHERE name = 'folders';

-- The same as before. Dropping the folders would delete all files that refer to them,
-- so these have to move first.
CREATE TABLE new_files (
    id          INTEGER PRIMARY KEY,
    folder_id   INTEGER NOT NULL REFERENCES new_folders (id) ON DELETE CASCADE,
    dir         TEXT NOT NULL, -- inside the folder, with /. Empty at the top
    name        TEXT NOT NULL,
    size        INTEGER NOT NULL,
    modified_ns INTEGER NOT NULL,
    inode       INTEGER NOT NULL,
    executable  INTEGER NOT NULL,
    change      TEXT NOT NULL CHECK (change IN ('none', 'added', 'edited', 'moved', 'deleted')),
    moved_from  TEXT NOT NULL DEFAULT '', -- the path the server knows, if it's another one
    UNIQUE (folder_id, dir, name)
) STRICT;
INSERT INTO new_files (id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from)
    SELECT id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from FROM files;

DROP TABLE files;
DROP TABLE folders;
ALTER TABLE new_folders RENAME TO folders; -- new_files then refers to that name
ALTER TABLE new_files RENAME TO files;

CREATE INDEX files_changed ON files (folder_id, dir, name) WHERE change <> 'none';
-- To find out where a missing file went.
CREATE INDEX files_added ON files (folder_id, inode) WHERE change = 'added';

-- Who has chosen their folders, even if none. Before, it was a setting.
CREATE TABLE chose_folders (
    user_id TEXT PRIMARY KEY
) STRICT, WITHOUT ROWID;
