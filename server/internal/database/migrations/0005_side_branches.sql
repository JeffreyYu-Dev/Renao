-- Edits that were made without knowing about a newer one, until somebody settles them. The versions
-- stay after that. A deleted file has none.
CREATE TABLE side_branches (
    id          uuid PRIMARY KEY,
    file_id     uuid NOT NULL REFERENCES files (id),
    version_id  uuid NOT NULL REFERENCES versions (id), -- the newest on it
    device_name text NOT NULL,        -- where it was made
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX side_branches_file ON side_branches (file_id);
