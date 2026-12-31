-- Files that macOS and Windows make by themselves don't sync anymore. Without this they'd look
-- deleted. In LIKE, _ would be any letter. What a download is busy with is finished first.
DELETE FROM files WHERE lower(name) IN ('.ds_store', 'desktop.ini', 'thumbs.db') OR substr(name, 1, 2) = '._';
DELETE FROM incoming WHERE doing = '' AND (lower(name) IN ('.ds_store', 'desktop.ini', 'thumbs.db') OR substr(name, 1, 2) = '._');

ALTER TABLE files ADD COLUMN branch TEXT NOT NULL DEFAULT ''; -- the side branch that server_version is on

-- The versions of a file that somebody has to choose from. Only for files with side branches.
CREATE TABLE edits (
    folder_id   INTEGER NOT NULL REFERENCES folders (id) ON DELETE CASCADE,
    server_file TEXT NOT NULL,
    branch      TEXT NOT NULL, -- empty for the main line
    version     TEXT NOT NULL, -- the newest on it
    device      TEXT NOT NULL, -- where that was made
    PRIMARY KEY (folder_id, server_file, branch)
) STRICT, WITHOUT ROWID;

-- What waited is sent and looked at again, and so is the whole list from the server.
UPDATE files SET waiting = '', retry_at = 0 WHERE waiting IN ('outdated', 'name_taken');
UPDATE incoming SET waiting = '', retry_at = 0, behind = 0 WHERE waiting IN ('outdated', 'name_taken');
UPDATE folders SET heard = 0;
