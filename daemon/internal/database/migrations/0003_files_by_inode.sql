-- To find out where a missing file went.
CREATE INDEX files_added ON files (folder_id, inode) WHERE change = 'added';
