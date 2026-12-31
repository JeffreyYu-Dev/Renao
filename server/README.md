# Server

Users, sign-in, sessions and libraries, on Postgres.

## Run it

    cp .env.example .env    # then fill it in
    docker compose up -d --build

`MASTER_KEY` protects the keys that people's files are encrypted with. **If it's lost or
changed, nobody can read their files again.** Keep a copy, but not with the database's
backups: whoever has both can read everything. The server doesn't start with another one
than before.

This starts the server on http://localhost:8080, Postgres and a bucket. The server creates
and updates its tables when it starts.

The bucket is for encrypted chunks, and nothing uses it yet. It's called `renao`, on
http://localhost:8333, with the key `renao` and the secret `renao-development`. It runs
SeaweedFS.

- After changing the code, run the same command again.
- `docker compose logs -f server` shows the log.
- `docker compose down` stops them and keeps the data. Add `-v` to delete the
  data too.

To run the server without a container, start only Postgres:

    docker compose up -d postgres
    go run ./cmd/server

## Test it

    TEST_DATABASE_URL=postgres://renao:renao@localhost:5432/renao go test ./...

Each test makes its own schema and removes it, so your data is safe. Without
`TEST_DATABASE_URL`, tests that need Postgres are skipped.

## Routes

| Route                          | Signed in | What it does                                    |
| ------------------------------ | --------- | ----------------------------------------------- |
| `GET /auth/:provider`          |           | Starts sign-in with `github` or `google`        |
| `GET /auth/:provider/callback` |           | Where the provider sends the browser back       |
| `POST /auth/token`             |           | Swaps an app's login code for tokens            |
| `POST /auth/refresh`           |           | Replaces the tokens                             |
| `POST /auth/logout`            |           | Signs this device out                           |
| `POST /auth/logout-all`        | yes       | Signs every device out                          |
| `GET /me`                      | yes       | The signed-in user                              |
| `PATCH /me`                    | yes       | Changes their name, with `{"name": "..."}`      |
| `PUT /me/picture`              | yes       | Changes their picture. The body is a PNG or JPEG |
| `DELETE /me/picture`           | yes       | Removes their picture                           |
| `GET /pictures/:id`            |           | A picture somebody chose                        |
| `GET /sessions`                | yes       | The devices they're signed in on                |
| `DELETE /sessions/:id`         | yes       | Signs one of them out                           |
| `GET /libraries`               | yes       | Their libraries                                 |
| `POST /libraries`              | yes       | Makes one, with `{"id", "user_id", "name"}`     |
| `PATCH /libraries/:id`         | yes       | Renames it, with `{"name": "..."}`              |
| `GET /libraries/:id/key`       | yes       | Its key, in base64. Never log it                |

Browsers use cookies. Apps send `Authorization: Bearer <access token>`, and put
`{"refresh_token": "..."}` in the body of refresh and logout.

A user's `avatar_url` is their provider's picture until they choose or remove one.
After that, signing in leaves it alone. The same goes for their name.

A library is a folder that syncs. The daemon picks its id, so making it twice gives one
library. It also sends the id of the user it's for, and gets a 409 if somebody else has
signed in since. Somebody else's library is a 404 everywhere. Who may use one is decided in
one place, `MayUse` in `internal/libraries`.

To protect a new route, add it to the `protected` group in
`internal/httpapi/httpapi.go`. Its handler gets the user from `identity(c)`.

## Layout

- `cmd/server`: starts everything
- `internal/auth`: users, sessions, tokens and providers
- `internal/libraries`: libraries, and who may use them
- `internal/keys`: makes library keys, and encrypts them with the master key. In production,
  a key service has to do that before real people's files go in. It only needs another
  `Wrapper`
- `internal/httpapi`: routes, cookies and middleware
- `internal/database`: the connection and migrations. To change the schema, add a
  file to `migrations/`. Never edit one that has run
- `internal/config`: settings
