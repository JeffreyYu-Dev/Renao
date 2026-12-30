-- What the hidden marker in the folder says. An unplugged drive has none.
ALTER TABLE folders ADD COLUMN marker TEXT NOT NULL DEFAULT '';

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
