# Server

Users, sign-in and sessions, on Postgres.

## Run it

    cp .env.example .env    # then fill it in
    docker compose up -d --build

This starts the server on http://localhost:8080, and Postgres. The server creates
and updates its tables when it starts.

- After changing the code, run the same command again.
- `docker compose logs -f server` shows the log.
- `docker compose down` stops both and keeps the data. Add `-v` to delete the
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

Browsers use cookies. Apps send `Authorization: Bearer <access token>`, and put
`{"refresh_token": "..."}` in the body of refresh and logout.

A user's `avatar_url` is their provider's picture until they choose or remove one.
After that, signing in leaves it alone. The same goes for their name.

To protect a new route, add it to the `protected` group in
`internal/httpapi/httpapi.go`. Its handler gets the user from `identity(c)`.

## Layout

- `cmd/server`: starts everything
- `internal/auth`: users, sessions, tokens and providers
- `internal/httpapi`: routes, cookies and middleware
- `internal/database`: the connection and migrations. To change the schema, add a
  file to `migrations/`. Never edit one that has run
- `internal/config`: settings
