-- Files that macOS and Windows make by themselves don't sync anymore. Without this they'd look
-- deleted. In LIKE, _ would be any letter. What a download is busy with is finished first.
DELETE FROM files WHERE lower(name) IN ('.ds_store', 'desktop.ini', 'thumbs.db') OR substr(name, 1, 2) = '._';
DELETE FROM incoming WHERE doing = '' AND (lower(name) IN ('.ds_store', 'desktop.ini', 'thumbs.db') OR substr(name, 1, 2) = '._');
