-- A piece of a file. What's in it is encrypted, in the bucket.
CREATE TABLE chunks (
    library_id  uuid NOT NULL REFERENCES libraries (id),
    name        bytea NOT NULL,       -- 32 bytes, made from its contents
    size        integer NOT NULL,
    stored_size integer,
    object_key  uuid NOT NULL UNIQUE, -- its name in the bucket, random
    stored_at   timestamptz,          -- null until it's in the bucket
    PRIMARY KEY (library_id, name)
);

CREATE TABLE files (
    id          uuid PRIMARY KEY,
    library_id  uuid NOT NULL REFERENCES libraries (id),
    path        text,                 -- null once a deleted file is gone for good
    path_key    bytea,                -- the same for names that clash, see internal/files/names.go
    version_id  uuid,                 -- the newest
    last_change bigint NOT NULL,      -- the library's number when it last changed
    deleted_at  timestamptz
);
CREATE UNIQUE INDEX files_path ON files (library_id, path_key) WHERE deleted_at IS NULL;
CREATE INDEX files_changes ON files (library_id, last_change);

CREATE TABLE versions (
    id          uuid PRIMARY KEY,
    file_id     uuid NOT NULL REFERENCES files (id),
    size        bigint NOT NULL,
    content_id  bytea NOT NULL,
    modified_at timestamptz NOT NULL,
    executable  boolean NOT NULL,
    user_id     uuid NOT NULL REFERENCES users (id),
    device_name text NOT NULL,        -- sessions get deleted, so not a reference
    created_at  timestamptz NOT NULL DEFAULT now(),
    replaced_at timestamptz,          -- when a newer one arrived
    number      integer NOT NULL,     -- 7 for v7, counted for each file
    parent_id   uuid REFERENCES versions (id), -- what it was made from
    merged_id   uuid REFERENCES versions (id), -- the side branch it brought in
    title       text,
    tag         text,
    UNIQUE (file_id, number)
);

CREATE TABLE version_chunks (
    version_id uuid NOT NULL REFERENCES versions (id) ON DELETE CASCADE,
    position   integer NOT NULL,
    library_id uuid NOT NULL,
    chunk      bytea NOT NULL,
    PRIMARY KEY (version_id, position),
    -- So that a chunk that's in use can't be deleted.
    FOREIGN KEY (library_id, chunk) REFERENCES chunks (library_id, name)
);
CREATE INDEX version_chunks_chunk ON version_chunks (library_id, chunk);

CREATE TABLE uploads (
    id         uuid PRIMARY KEY,      -- the daemon picks it
    library_id uuid NOT NULL REFERENCES libraries (id),
    request    jsonb NOT NULL,        -- the files, and what each is based on
    result     jsonb,                 -- set once it's finished
    expires_at timestamptz NOT NULL
);

CREATE TABLE upload_chunks (
    upload_id  uuid NOT NULL REFERENCES uploads (id) ON DELETE CASCADE,
    position   integer NOT NULL,
    library_id uuid NOT NULL,
    chunk      bytea NOT NULL,
    PRIMARY KEY (upload_id, position),
    UNIQUE (upload_id, chunk),
    FOREIGN KEY (library_id, chunk) REFERENCES chunks (library_id, name)
);
CREATE INDEX upload_chunks_chunk ON upload_chunks (library_id, chunk);

-- Objects that no chunk has anymore, until they're deleted from the bucket.
CREATE TABLE bucket_trash (
    object_key uuid PRIMARY KEY,
    trashed_at timestamptz NOT NULL DEFAULT now()
);
