-- What somebody changed themselves. Signing in leaves those alone.
ALTER TABLE users
    ADD COLUMN own_name    boolean NOT NULL DEFAULT false,
    ADD COLUMN own_picture boolean NOT NULL DEFAULT false;

-- The picture somebody chose. Each new one gets a new id, so its address can be
-- kept forever.
CREATE TABLE pictures (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL UNIQUE REFERENCES users (id) ON DELETE CASCADE,
    type       text NOT NULL CHECK (type IN ('image/png', 'image/jpeg')),
    image      bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
