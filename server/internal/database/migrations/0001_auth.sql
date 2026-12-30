CREATE TABLE users (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL,
    email      text NOT NULL UNIQUE CHECK (email = lower(email)),
    avatar_url text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- A GitHub or Google account that signs in as a user.
CREATE TABLE identities (
    provider         text NOT NULL,
    provider_user_id text NOT NULL,
    user_id          uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, provider_user_id)
);

CREATE INDEX identities_user_id ON identities (user_id);

-- One row for each signed-in device.
CREATE TABLE sessions (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id               uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    device_name           text NOT NULL,
    device_type           text NOT NULL CHECK (device_type IN ('web', 'desktop', 'mobile')),
    refresh_token_hash    bytea NOT NULL,
    -- The token before that one, which still works for a moment after a refresh.
    previous_refresh_hash bytea,
    refreshed_at          timestamptz NOT NULL DEFAULT now(),
    created_at            timestamptz NOT NULL DEFAULT now(),
    last_used_at          timestamptz NOT NULL DEFAULT now(),
    expires_at            timestamptz NOT NULL,
    revoked_at            timestamptz
);

CREATE INDEX sessions_user_id ON sessions (user_id);

-- One-time codes that hand a finished sign-in to the desktop or phone app.
CREATE TABLE login_codes (
    code_hash      bytea PRIMARY KEY,
    user_id        uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    device_type    text NOT NULL CHECK (device_type IN ('desktop', 'mobile')),
    code_challenge text NOT NULL,
    expires_at     timestamptz NOT NULL
);
