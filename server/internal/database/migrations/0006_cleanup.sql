-- The job that removes old versions and unused chunks skips a library if too much would go at once. Somebody
-- who has looked at that sets this, for one run.
ALTER TABLE libraries ADD COLUMN cleanup_confirmed boolean NOT NULL DEFAULT false;

-- Postgres looks for these before it lets a version go.
CREATE INDEX versions_parent ON versions (parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX versions_merged ON versions (merged_id) WHERE merged_id IS NOT NULL;
CREATE INDEX side_branches_version ON side_branches (version_id);

-- What the job looks for.
CREATE INDEX uploads_expired ON uploads (library_id, expires_at);
CREATE INDEX files_deleted ON files (library_id, deleted_at) WHERE deleted_at IS NOT NULL AND path IS NOT NULL;
CREATE INDEX bucket_trash_age ON bucket_trash (trashed_at);
