-- Ids are never used twice, so that nothing about one folder can end up at another.
-- The marker is what the hidden one in the folder says. An unplugged drive has none.
CREATE TABLE new_folders (
    id       INTEGER PRIMARY KEY AUTOINCREMENT,
    path     TEXT NOT NULL UNIQUE,
    position INTEGER NOT NULL,
    marker   TEXT NOT NULL DEFAULT ''
) STRICT;
INSERT INTO new_folders (id, path, position) SELECT id, path, position FROM folders;
DROP TABLE folders;
ALTER TABLE new_folders RENAME TO folders;

-- What each file looked like when the daemon last looked, and what happened to it
-- since the server last knew it.
CREATE TABLE files (
    id          INTEGER PRIMARY KEY,
    folder_id   INTEGER NOT NULL REFERENCES folders (id) ON DELETE CASCADE,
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

CREATE INDEX files_changed ON files (folder_id, dir, name) WHERE change <> 'none';
