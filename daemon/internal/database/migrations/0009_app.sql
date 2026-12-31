-- What was uploaded or downloaded, to show it. Only the last ones stay.
CREATE TABLE finished (
    id        INTEGER PRIMARY KEY,
    folder_id INTEGER NOT NULL REFERENCES folders (id) ON DELETE CASCADE,
    path      TEXT NOT NULL,    -- inside the folder
    size      INTEGER NOT NULL,
    download  INTEGER NOT NULL,
    at        INTEGER NOT NULL  -- in seconds
) STRICT;
CREATE INDEX finished_folder ON finished (folder_id, at);

-- How much of a file that waits is on the server already.
ALTER TABLE files ADD COLUMN kept INTEGER NOT NULL DEFAULT 0;
