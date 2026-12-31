-- The folders that sync on this computer, in the order they were chosen.
CREATE TABLE folders (
    id       INTEGER PRIMARY KEY,
    path     TEXT NOT NULL UNIQUE,
    position INTEGER NOT NULL
) STRICT;

-- Things to remember once, such as that somebody has chosen their folders.
CREATE TABLE settings (
    name  TEXT PRIMARY KEY,
    value ANY NOT NULL
) STRICT, WITHOUT ROWID;
