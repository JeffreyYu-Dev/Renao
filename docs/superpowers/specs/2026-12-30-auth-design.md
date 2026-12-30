# Sign-in and sessions

Approved 2026-12-30.

## Why

One account that works on a computer, on the web and on a phone. The server owns
users and sessions. Sign-in started out in the daemon, which would have shipped
the GitHub client secret to every user's computer.

## Goals

- Sign in with GitHub or Google. Sign out of one device, or all of them.
- One session per device, that can be listed and ended from another device.
- Middleware that protects routes.
- `server/` and `daemon/` laid out as ordinary Go modules, one module each.

Not now: passwords, and the app's sign-in screen, which needs a Figma design first.

## Approaches

1. **Short JWT, checked against the session on each request (picked).** Signing
   out works at once. Costs one primary-key lookup per request.
2. JWT alone. No lookup, but a lost laptop keeps access for up to 15 minutes.
3. Opaque session ids, no JWT. Simplest, but JWTs were asked for.

## Tables (Postgres)

- `users`: id, name, email (unique, lower case), avatar, timestamps
- `identities`: a GitHub or Google account, and the user it belongs to
- `sessions`: one per device. Name, type, refresh token hash, last used, expiry,
  revoked
- `login_codes`: one-time codes that hand a finished sign-in to the desktop or
  phone app. They last a minute

A sign-in needs an email the provider has verified. The same verified email from
GitHub and Google is the same user.

## Tokens

- Access: a JWT (HS256, `golang-jwt/jwt/v5`) that lasts 15 minutes and names the
  user and session.
- Refresh: lasts 30 days, stored as a SHA-256 hash, replaced on every use. Using
  an old one ends the session, because someone else may have it. For 30 seconds
  after a replacement, the old one returns the same new one. Two browser tabs, or
  a lost reply, would otherwise sign people out.

## Flows

- **Web:** `/auth/github` → provider → `/auth/github/callback` → HttpOnly cookies
  → the web app.
- **Desktop and phone:** the same, but it ends by redirecting to the app with a
  one-time code. The app swaps it for tokens and proves with PKCE that it started
  the sign-in. Desktop redirects must be loopback addresses, and phone ones must
  match the configured address exactly.

## Daemon

`daemon login`, `logout`, `status` and `run`. The refresh token lives in the
system keychain. Auth needs no SQLite. The sync engine becomes a package, and its
folder comes from the environment.
