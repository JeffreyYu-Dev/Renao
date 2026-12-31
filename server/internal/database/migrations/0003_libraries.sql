-- A folder that syncs, with the same id on each of its owner's computers.
CREATE TABLE libraries (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Deleting a user first has to free what they have in the bucket.
    owner_id     uuid NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
    name         text NOT NULL,
    wrapped_key  bytea NOT NULL,             -- encrypted with the master key, see internal/keys
    last_change  bigint NOT NULL DEFAULT 0,  -- counts up with each change
    stored_bytes bigint NOT NULL DEFAULT 0,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX libraries_owner_id ON libraries (owner_id);
