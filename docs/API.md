# Origin Media Server REST API

This is the management API used by the panel. Everything in it comes from
the code: the routes are in `internal/api/router.go` and the handlers are in
`internal/api/*.go`. When the code and this file disagree, the code is right.

## Basics

### Base URL

```
http://<host>:<http port>/api/v1
```

The HTTP port comes from `[http] listen` in `config.toml` (default
`0.0.0.0:8080`). Playback, WHIP/WHEP, `/metrics` and the panel use the same
port, and so do any `[http] extra_listen` addresses. With `tls_enabled = true`
the API is also served over HTTPS on `tls_listen` (default `0.0.0.0:443`).

### Requests and responses

- Request bodies are JSON (`Content-Type: application/json`).
- Responses are JSON, except where an endpoint returns
  `204 No Content` with an empty body. Many update and delete endpoints do
  this, so check the status code, not the body.
- Create endpoints return `201 Created` with the new object.
- IDs are UUID strings. Timestamps that come from SQLite (`created_at`,
  `updated_at`) are `YYYY-MM-DD HH:MM:SS` strings in UTC. Timestamps that
  come from Go (`started_at`, `last_seen`) are RFC 3339.
- A list endpoint returns `[]` when it has nothing to list, never `null`.
- An unknown field in a request body is ignored.
- Most `PUT` endpoints replace the whole object. A field you leave out gets
  its default, not the stored value. The exceptions are called out below
  (fields such as `push_password`, `fallback_stream`, `fallback_urls`, and
  the `drm` object keep the stored value when left out).

### Errors

Errors have this body:

```json
{"error": "name is required"}
```

`jsonError` swaps every `"` in the message for `'` and does no other
escaping. Common status codes:

| Code | Meaning |
|------|---------|
| 400 | Invalid JSON, or a field failed validation |
| 401 | Missing or invalid credentials (`missing authorization`, `invalid authorization header`, `invalid token`, `invalid credentials`) |
| 403 | Your role is too low (`insufficient permissions`) |
| 404 | The object or live stream doesn't exist |
| 409 | A duplicate (stream config name, server URL, SCTE-35 event ID) or a state conflict |
| 500 | Database or internal error; the message is the raw error text |
| 503 | A subsystem isn't running (for example `/monitor` with no collector) |

Some handlers return 204 for a missing ID instead of 404. Those cases are
noted per endpoint.

### Authentication

Every endpoint except `POST /auth/login` and `POST /auth/refresh` needs
credentials. You can send them in one of two ways:

1. **JWT access token** (from login) in the header:
   `Authorization: Bearer <access_token>`. The scheme name is not
   case-sensitive.
2. **API token** (from `POST /users/{id}/tokens`) in the `api_key` query
   parameter: `?api_key=<token>`. The server checks this parameter only
   when there is no `Authorization` header at all.

An API token is **not** a JWT. Sending it as `Authorization: Bearer
<api token>` fails with `401 invalid token`, because the Bearer path only
checks JWTs. Use `?api_key=` for API tokens.

JWTs are HS256, signed with `[auth] jwt_secret`. The access token lasts
`[auth] jwt_expiry_hours` (default 24). The refresh token lasts
`[auth] refresh_expiry_days` (default 7). An API token keeps its owner's
current role and lasts until its `expires_at`, or forever if that is null.

On first start with an empty `users` table, the server creates an admin
from `[auth.bootstrap_admin]` (default `admin@localhost` / `admin`). Change
that password.

### Roles

There are three roles, from lowest to highest: `viewer` < `operator` <
`admin`. A higher role can do everything a lower one can.

| Route group | Required role |
|-------------|---------------|
| `/auth/login`, `/auth/refresh` | none |
| `/auth/logout` | any valid credential |
| `/users`, `/users/{id}` (all methods), `/servers` (all methods) | `admin` |
| `/users/{id}/tokens...` | `admin`, or the user whose `{id}` it is |
| Everything else: `GET` | `viewer` |
| Everything else: `POST`, `PUT`, `DELETE` | `operator` |

A token or JWT with an unknown or empty role gets 403 everywhere except
`/auth/logout`. The role is read from the JWT, so a role change takes
effect only at the user's next login or refresh. (Refresh copies the role
from the refresh token, so it can't pick up a role change either.)

### Login example

```sh
HOST=http://localhost:8080

TOKEN=$(curl -s -X POST "$HOST/api/v1/auth/login" \
  -H 'Content-Type: application/json' \
  -d '{"email":"admin@localhost","password":"admin"}' | jq -r .access_token)

curl -s "$HOST/api/v1/streams" -H "Authorization: Bearer $TOKEN"
```

The rest of this file uses `$HOST` and `$TOKEN` as set here.

---

## Auth

### `POST /auth/login`

Role: none. Exchanges email and password for tokens.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `email` | string | yes | |
| `password` | string | yes | |

Response `200`:

```json
{
  "access_token": "eyJhbGciOi...",
  "refresh_token": "eyJhbGciOi...",
  "expires_in": 86400,
  "role": "admin"
}
```

`expires_in` is the access token's lifetime in seconds.

Errors: `400 invalid JSON`; `401 invalid credentials` (unknown email or wrong
password).

### `POST /auth/refresh`

Role: none. Issues a new access token.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `refresh_token` | string | yes | |

Response `200`:

```json
{"access_token": "eyJhbGciOi..."}
```

No new refresh token is issued. When the refresh token expires, log in
again.

Errors: `400 invalid JSON`; `401 invalid token`.

The two tokens have the same claims (`sub`, `role`, `iat`, `exp`), so the
server can't tell them apart. An access token is accepted here, and a
refresh token is accepted as a Bearer token on other endpoints.

### `POST /auth/logout`

Role: any authenticated user. Returns `204`. It does nothing on the
server. JWTs are stateless, so the client must discard its tokens, and a
token stays valid until it expires.

---

## Users & API tokens

### `GET /users`

Role: admin. Lists users, oldest first.

```json
[{"id": "4f1c...", "email": "admin@localhost", "role": "admin", "created_at": "2026-11-01 10:00:00"}]
```

### `POST /users`

Role: admin. Creates a user.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `email` | string | yes | Must be unique (a duplicate returns 500 with the SQLite error) |
| `password` | string | yes | Stored as a bcrypt hash |
| `role` | string | no, default `viewer` | `viewer`, `operator` or `admin`. Other values are not rejected, but such a user is refused (403) on every protected route |

Response `201`: `{"id", "email", "role", "created_at"}`.

Errors: `400 email and password are required`.

### `PUT /users/{id}`

Role: admin. Updates a user. Returns `204`.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `email` | string | yes in practice | Always written. Leaving it out sets it to `""` |
| `role` | string | yes in practice | Always written. Leaving it out sets it to `""`, which locks the user out |
| `password` | string | no | Changed only when non-empty |

Errors: `404 user not found`.

### `DELETE /users/{id}`

Role: admin. Returns `204`, even if the ID doesn't exist. Nothing stops
you from deleting your own account or the last admin.

### `GET /users/{id}/tokens`

Role: admin, or the user `{id}`. Lists that user's API tokens. The token
value is never returned here.

```json
[{"id": "9b2e...", "name": "ci", "scopes": [], "expires_at": null, "created_at": "2026-11-02 09:00:00"}]
```

### `POST /users/{id}/tokens`

Role: admin, or the user `{id}`. Creates an API token.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `name` | string | yes | |
| `scopes` | string[] | no, default `[]` | Stored and returned, but **not enforced**: the token has its owner's full role |
| `expires_at` | string or null | no | null means it never expires. It is compared as text with SQLite `datetime('now')`, so use `YYYY-MM-DD HH:MM:SS` in UTC |

Response `201`. `token` (64 hex characters) appears only in this response.
Store it now.

```json
{"id": "9b2e...", "name": "ci", "scopes": [], "expires_at": null,
 "created_at": "2026-11-02 09:00:00", "token": "3f9a...c01d"}
```

Use it as `?api_key=<token>` (see [Authentication](#authentication)).

Errors: `400 name is required`. A user ID that doesn't exist fails on the
database foreign key and returns 500, if foreign keys are enforced.

Each request with `?api_key=` runs a bcrypt check against every unexpired
token until one matches. That is slow when there are many tokens.

### `DELETE /users/{id}/tokens/{tid}`

Role: admin, or the user `{id}`. Returns `204`, even if the token doesn't
exist.

---

## Servers (saved list)

This is a hand-maintained bookmark list for the panel's Cluster → Servers
page. It is separate from NATS discovery (`/nodes`, `/cluster`). All
routes need the admin role.

### `GET /servers`

The first entry is always a synthetic entry for this server, with `id`
`"local"`. Its `url` is built from the request's scheme and `Host` header.

```json
[
  {"id": "local", "name": "origin-1", "url": "http://localhost:8080", "note": "this server", "created_at": ""},
  {"id": "c1d2...", "name": "origin-2", "url": "http://origin-2.example.com:8080", "note": "", "created_at": "2026-11-03 12:00:00"}
]
```

### `POST /servers`

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `name` | string | yes | Whitespace is trimmed |
| `url` | string | yes | Must be a plain `http` or `https` base URL with a host and no credentials, query or fragment. Trailing `/` is removed |
| `note` | string | no | |

Response `201`: `{"id", "name", "url", "note", "created_at"}`.

Errors: `400 name and url are required`; `400 url must be an http(s) base
URL ...`; `409 a server with this URL is already added`.

### `DELETE /servers/{id}`

Returns `204`, even if the ID doesn't exist.

Errors: `400 cannot delete local server` (for `id` `local`).

---

## Applications & stream configs

An application is the first path segment of every ingest and playback URL
(`rtmp://host/{app}/...`, `/{app}/{stream}/playlist.m3u8`). Stream configs
are per-stream or per-pattern overrides inside an application.

Applications can also be defined in `config.toml` under
`[[rtmp.applications]]`. Those apps aren't returned by this API. When an
app exists in both places, the database app is the one used.

Writes to applications and stream configs clear the nDVR cluster
ownership cache (`invalidateDVROwnership`). Settings changes reach a live
stream only after it reconnects or after `POST /streams/{app}/{name}/reload`.

### Application object

Returned by the list, get and create endpoints:

```json
{
  "id": "a6b0...",
  "name": "live",
  "publish_key": "s3cret",
  "enabled": true,
  "allow_any_stream": true,
  "out_hls": true,
  "out_dash": false,
  "out_mpegts": false,
  "out_ll_hls": false,
  "dvb_dash_enabled": false,
  "dvb_subtitles_enabled": false,
  "hls_seg_duration_s": 0,
  "hls_playlist_window": 0,
  "scte35_passthrough": false,
  "ad_marker_format": "none",
  "scte35_mode": "disabled",
  "dvr_enabled": false,
  "dvr_window_s": 0,
  "push_login": "",
  "has_push_password": false,
  "drm": {
    "enabled": false, "staging": false, "user": "", "has_password": false,
    "merchant_uuid": "", "cpix_config_id": "", "asset_id": ""
  },
  "created_at": "2026-11-01 10:00:00",
  "updated_at": "2026-11-01 10:00:00"
}
```

`publish_key` is returned in clear text. `push_password` and the DRMtoday
password are never returned. You only see `has_push_password` and
`drm.has_password`.

### Application fields

These are the fields for create and update:

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `name` | string | required | The `{app}` in URLs |
| `publish_key` | string | `""` | Empty means no key is needed. See [Ingest URLs](#ingest-urls) for where an encoder puts it |
| `enabled` | bool | `true` | A disabled app refuses RTMP connects and SRT, WHIP and Icecast publishes |
| `allow_any_stream` | bool | `true` | When false, only stream names that match a stream config may publish |
| `out_hls` | bool | `true` | Live HLS output |
| `out_dash` | bool | `false` | Live DASH output |
| `out_mpegts` | bool | `false` | Stored, but the output pipeline doesn't read it (see notes at the end) |
| `out_ll_hls` | bool | `false` | Stored, but the output pipeline doesn't read it (see notes at the end) |
| `dvb_dash_enabled` | bool | `false` | DVB-DASH profile. Also needs `[dash.dvb] enabled` in config |
| `dvb_subtitles_enabled` | bool | `false` | EBU-TT-D subtitles. Also needs `[dash.dvb]` subtitles enabled in config |
| `hls_seg_duration_s` | int | `0` | Not validated. In current code it only sets the nDVR segment duration; live HLS uses `[hls]` |
| `hls_playlist_window` | int | `0` | Stored, but the output pipeline doesn't read it |
| `scte35_passthrough` | bool | `false` | Stored, but nothing reads it. Passthrough is controlled by `scte35_mode` |
| `ad_marker_format` | string | `"none"` | `none`, `cue`, `splicepoint` or `daterange`. Not validated; an unknown value acts like `none` |
| `scte35_mode` | string | `"disabled"` | `disabled`, `passthrough`, `insert` or `hybrid`. Not validated. API insertion needs `insert` or `hybrid` |
| `dvr_enabled` | bool | `false` | Turns on nDVR for the app's streams (config `[dvr] enabled` turns it on for all) |
| `dvr_window_s` | int | `0` | Rewind window. `0` uses the global window. Must be >= 0 |
| `push_login` | string | `""` | Adobe RTMP auth user (`authmod=adobe`). On update, leaving it out keeps the stored value |
| `push_password` | string | `""` | Adobe RTMP auth password. On update, leaving it out keeps the stored value |
| `drm` | object | omitted | See [DRM object](#drm-object). Leaving it out changes nothing |

#### DRM object

Every field is optional. A field you leave out keeps its stored value.
String values are trimmed.

| Field | Type | Notes |
|-------|------|-------|
| `enabled` | bool | Turns on cbcs encryption for the app's streams |
| `staging` | bool | Use DRMtoday staging |
| `user` | string | DRMtoday API user |
| `password` | string | DRMtoday API password (write-only) |
| `merchant_uuid` | string | |
| `cpix_config_id` | string | |
| `asset_id` | string | Asset ID template, for example `{app}_{group}` |

If the result has `enabled: true`, then `user`, `password`,
`merchant_uuid` and `cpix_config_id` must all be set, or the request fails
with `400` (for example `drm: DRMtoday API user is required`). Changing DRM
settings drops the cached keys for the old settings.

### `GET /applications`

Role: viewer. Lists all database applications, sorted by name, as an
array of application objects. The API has no pagination; the panel pages
the list itself.

### `GET /applications/{id}`

Role: viewer. Returns one application object.

Errors: `404 application not found`.

### `POST /applications`

Role: operator. Creates an application. The body uses the fields in the
table above. Response `201` returns the application object.

Errors: `400 name is required`; `400 dvr_window_s must be >= 0`; `400` for a
DRM validation error (the new app is deleted again, so nothing is left
behind); `500` for a duplicate name or another database error.

```sh
curl -s -X POST "$HOST/api/v1/applications" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{
        "name": "live",
        "publish_key": "s3cret",
        "allow_any_stream": false,
        "out_hls": true,
        "out_dash": true,
        "dvr_enabled": true,
        "dvr_window_s": 7200,
        "scte35_mode": "hybrid",
        "ad_marker_format": "cue"
      }'
```

### `PUT /applications/{id}`

Role: operator. Replaces an application's settings. Returns `204`.

This is a full replace. Every boolean, `hls_*`, `dvr_window_s`,
`ad_marker_format`, `scte35_mode` and `publish_key` you leave out goes back
to its default from the table, not to the stored value. Only
`push_login`, `push_password` and `drm` keep the stored value when left
out. Send the whole object.

The DRM part is checked and saved first, so a rejected DRM change saves
nothing.

Errors: `400 name is required`; `400 dvr_window_s must be >= 0`; `400` for a
DRM error. If the ID doesn't exist the response is `204` when `drm` is left
out, or `400 application not found` when `drm` is sent. It is never `404`.

### `DELETE /applications/{id}`

Role: operator. Returns `204`. Database errors are ignored, and a missing
ID also returns `204`.

### Stream config object

```json
{
  "id": "5e7d...",
  "app_id": "a6b0...",
  "name_pattern": "cam_%i",
  "is_wildcard": true,
  "out_hls": -1,
  "out_dash": 1,
  "out_mpegts": -1,
  "out_ll_hls": -1,
  "dvb_dash_enabled": -1,
  "dvb_subtitles_enabled": -1,
  "dvr_enabled": -1,
  "dvr_window_s": 0,
  "abr_group_id": "",
  "enabled": true,
  "scte35_passthrough": -1,
  "ad_marker_format": "",
  "scte35_mode": "",
  "max_streams": 4,
  "drm_enabled": -1,
  "drm_asset_id": "",
  "created_at": "2026-11-01 10:05:00"
}
```

Unlike applications, the per-output overrides here are **integers**:
`-1` inherits from the application, `0` is off, `1` is on. Empty strings
for `ad_marker_format`, `scte35_mode` and `drm_asset_id` also mean
inherit. Only `is_wildcard` and `enabled` are booleans.

### Stream config fields

These are the fields for create and update:

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `name_pattern` | string | required | An exact name (`cam1`) or a pattern: `*`, `prefix*`, `prefix%i` or `prefix%isuffix` (`%i` = an integer) |
| `is_wildcard` | bool | `false` | Must be `true` for a pattern to match as one. The server doesn't work this out from `name_pattern` |
| `enabled` | bool | `true` | Disabled configs are ignored when matching |
| `out_hls`, `out_dash`, `out_mpegts`, `out_ll_hls` | int | `-1` | `-1`, `0` or `1`. `out_mpegts` and `out_ll_hls` aren't read by the output pipeline |
| `dvb_dash_enabled`, `dvb_subtitles_enabled` | int | `-1` | |
| `dvr_enabled` | int | `-1` | |
| `dvr_window_s` | int | `0` | `0` inherits. Not validated |
| `scte35_passthrough` | int | `-1` | Stored only |
| `ad_marker_format` | string | `""` | `""` inherits. Not validated |
| `scte35_mode` | string | `""` | `""` inherits. Not validated |
| `abr_group_id` | string | `""` | Stored as NULL when empty |
| `max_streams` | int | `0` | For wildcards, the most matching streams that may publish at once. `0` means no limit. Forced to `0` when `is_wildcard` is false. Must be >= 0 |
| `drm_enabled` | int | omitted | `-1`, `0` or `1`. Leaving it out keeps the stored value (`-1` on create) |
| `drm_asset_id` | string | omitted | Asset ID override. Leaving it out keeps the stored value |

A pattern named like `test%i` also creates the automatic ABR group `test`
(FMLE-style renditions), and its `max_streams` limits `test1`, `test2` and
so on together. When a name matches both an exact config and a pattern,
the exact config's settings apply, but the pattern's publish limit still
counts it.

### `GET /applications/{id}/streams`

Role: viewer. Lists the app's stream configs, sorted by `name_pattern`.
An unknown app ID returns `[]`.

### `POST /applications/{id}/streams`

Role: operator. Creates a stream config. Response `201` returns the stream
config object.

Errors: `400 name_pattern is required`; `400 max_streams must be 0 (no
limit) or more`; `409 stream "<name>" already exists in this application`;
`400` for an invalid `drm_enabled` value. In that last case the row has
already been inserted and is **not** removed.

```sh
APP_ID=a6b0...   # from POST /applications
curl -s -X POST "$HOST/api/v1/applications/$APP_ID/streams" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name_pattern": "cam_%i", "is_wildcard": true, "max_streams": 4, "out_dash": 1}'
```

### `PUT /applications/{id}/streams/{sid}`

Role: operator. Replaces a stream config. Returns `204`. It is a full
replace like the app update: fields you leave out go back to their create
defaults, except `drm_enabled` and `drm_asset_id`, which keep the stored
value.

Errors: same validation as create. It does **not** check for duplicate
names, and a missing `sid` returns `204` without changing anything.

### `DELETE /applications/{id}/streams/{sid}`

Role: operator. Returns `204`, even if the config doesn't exist.

### `POST /applications/{id}/drm/test`

See [DRM test](#drm-test).

---

## Live streams

These endpoints work on what is live right now (`media.Registry`). A
stream is addressed as two path segments, `{app}/{name}`. Don't send an
escaped `app%2Fname`.

### Stream object

```json
{
  "id": "live/cam1",
  "app": "live",
  "name": "cam1",
  "source_type": "rtmp",
  "source_addr": "203.0.113.7:51234",
  "abr_group": "cam",
  "started_at": "2026-12-06T09:12:44.123Z",
  "uptime_s": 3600,
  "bytes_in": 1572864000,
  "bitrate_bps": 3500000,
  "subscribers": 12,
  "codec": "h264/aac",
  "drm_protected": true,
  "drm_asset_id": "live_cam",
  "drm_error": ""
}
```

- `source_type` is set by the ingest, for example `rtmp`, `srt`, `whip`,
  `icecast`, or one of the stand-in types for failover backups and ABR
  fallbacks.
- `source_addr` has any URL password replaced with `***`.
- `subscribers` counts real HLS/DASH viewers, not internal consumers.
- `abr_group`, `codec` and the `drm_*` fields are left out when empty or
  false.

### `GET /streams`

Role: viewer. Lists every live stream, sorted by app, then name.

### `GET /streams/{app}/{name}`

Role: viewer. Returns one stream object.

Errors: `404 stream not found`.

### `POST /streams/{app}/{name}/kick`

Role: operator. Unregisters the stream. This closes its bus, stops every
output and makes the ingest drop the connection. Returns `204`. An encoder
may reconnect by itself.

Errors: `404 stream not found`.

### `POST /streams/{app}/{name}/reload`

Role: operator. Reads the stream's application and stream config settings
again and restarts its outputs (HLS, DASH, nDVR, DRM). The ingest
connection isn't touched. Use it after editing settings while a stream is
live. Returns `204`.

Errors: `404 stream not found`; `500` with the error if the restart fails.

### `POST /streams/{app}/{name}/failover`

Role: operator. Triggers a manual switch to the backup source, if a
failover rule is watching this stream. Returns `204` in every case,
including when no rule exists or the stream isn't live. The trigger is
queued to the rule's monitor (queue size 1). If one is already waiting,
the request blocks until the monitor takes it.

### `GET /streams/{app}/{name}/dvr`

Role: viewer. Returns nDVR recording info and URL templates for the
stream. The stream doesn't need to be live.

```json
{
  "app": "live",
  "stream": "cam1",
  "oldest_ms": 1765000000000,
  "newest_ms": 1765007200000,
  "segment_count": 1800,
  "total_bytes": 5368709120,
  "window_s": 7200,
  "urls": {
    "hls": "/live/cam1/playlist_dvr.m3u8",
    "dash": "/live/cam1/manifest_dvr.mpd",
    "hls_range": "/live/cam1/playlist_dvr_range-{from_unix}-{length_s}.m3u8",
    "dash_range": "/live/cam1/manifest_dvr_range-{from_unix}-{length_s}.mpd",
    "hls_timeshift": "/live/cam1/playlist_dvr_timeshift-{shift_s}[-{depth_s}].m3u8"
  }
}
```

A stream with no recording returns `200` with zero values, not `404`.
`404 no DVR data` appears only when the database query fails.

### SCTE-35 insertion

These endpoints insert ad markers on the server side, timed on the
stream's PTS clock. The stream must be live, and its effective
`scte35_mode` (the stream config's mode if set, otherwise the app's) must
be `insert` or `hybrid`. An app defined only in `config.toml` counts as
`disabled`. An event is sent to every live rendition of the stream's ABR
group too.

HLS markers appear only with the `ts` container (fMP4/CMAF has no `emsg`
yet) and only when `ad_marker_format` isn't `none`.

#### `POST /streams/{app}/{name}/scte35`

Role: operator. Starts (`out`) or ends (`in`) an ad break.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `action` | string | yes | `out` or `in` |
| `event_id` | uint32 | yes in practice | Defaults to 0. For `in`, the ID of an active `out` |
| `duration` | number | no | Seconds, `out` only. A value > 0 also turns on auto-return: the `in` is sent automatically after that time |
| `command` | string | no, default `splice_insert` | `splice_insert` or `time_signal` (`out` only) |
| `segmentation_type_id` | uint8 | no | `out` only, for `time_signal` segmentation descriptors |
| `start` | string | no, default `immediate` | `immediate` or `next_keyframe` (`out` only) |
| `start_pts` | int64 | no | `out` only. Fires when the stream's PTS (90 kHz) reaches this value. Can't be combined with `start` |

Response for `out`: `201`. Response for `in`: `200`. Both return the event:

```json
{
  "id": "e0c4...",
  "app": "live",
  "stream": "cam1",
  "event_id": 1001,
  "command": "splice_insert",
  "duration_ms": 30000,
  "auto_return": true,
  "trigger_type": "immediate",
  "status": "active",
  "out_fired_at": "",
  "in_fired_at": "",
  "created_at": "2026-12-06 09:30:00"
}
```

- `status` is `pending`, `active`, `completed` or `cancelled`. An
  `immediate` out normally comes back `active`. A `next_keyframe` or
  `start_pts` out comes back `pending` and turns `active` later.
- `segmentation_type_id` is included only when it isn't 0, and
  `start_pts` only for `start_pts` triggers.
- `in` sends the IN at once on every rendition and marks the event
  `completed`.

Errors:

| Code | Condition |
|------|-----------|
| 400 | `invalid JSON`; `action must be "out" or "in"`; `start` and `start_pts` both set; an unknown `start` or `command`; `scte35_mode` doesn't allow insertion; no video yet for an `immediate` out (the server waits up to 2 s) |
| 404 | The stream isn't live; for `in`, there is no active event with that `event_id` |
| 409 | `event_id` is already pending, active or completed for this stream (only a cancelled ID can be reused) |

```sh
# 30 s break at the next keyframe, returning automatically
curl -s -X POST "$HOST/api/v1/streams/live/cam1/scte35" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"action": "out", "event_id": 1001, "duration": 30, "start": "next_keyframe"}'

# End a break early
curl -s -X POST "$HOST/api/v1/streams/live/cam1/scte35" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"action": "in", "event_id": 1001}'
```

#### `GET /streams/{app}/{name}/scte35`

Role: viewer. Lists the stream's `pending` and `active` events, as an
array of event objects. The stream doesn't need to be live.

#### `DELETE /streams/{app}/{name}/scte35/{event_id}`

Role: operator. Cancels a `pending` event (one that hasn't fired yet).
Returns `204`.

Errors: `400 event_id must be an integer`; `404` if there is no such
event; `409` if the event isn't pending any more.

---

## ABR groups

These are manual ABR groups from the panel's ABR editor. A group's master
playlist is served at `/{app_name}/{stream_name}/playlist.m3u8`. It uses
`stream_name`, not `name`. Manual groups are HLS only. Automatic `%i`
groups (see stream configs) don't appear here. When a manual group and an
automatic group have the same name, the manual group wins.

### ABR group object

```json
{
  "id": "0d9f...",
  "name": "Sports ABR",
  "app_name": "live",
  "stream_name": "sports",
  "auto_detect": false,
  "fallback_stream": "sports_src",
  "created_at": "2026-11-05 08:00:00"
}
```

### `GET /abr-groups`

Role: viewer. Lists groups, sorted by `name`.

### `GET /abr-groups/{id}`

Role: viewer. Returns one group.

Errors: `404 abr group not found`.

### `POST /abr-groups`

Role: operator. Creates a group. Response `201` returns the group object.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `name` | string | yes | Display name |
| `app_name` | string | yes | Application the group is served under |
| `stream_name` | string | no, but needed | The playback name in the URL. Not checked; with it empty the group can't be reached |
| `auto_detect` | bool | no, default `false` | Stored, but nothing reads it for database groups |
| `fallback_stream` | string | no, default `""` | A source stream relayed in place of any rendition whose publisher goes away (after 2 s), so players keep playing. Trimmed. Must be one bare stream name (no `/`, not a pattern) that `app_name` accepts. `""` turns it off |

"Accepts" means the app is a database app with `allow_any_stream`, or has
an enabled stream config matching the name, or the app exists in
`config.toml`.

Errors: `400 name and app_name are required`; `400` from the fallback check
(`fallback stream "x" must be one stream name...`, `application "x" does not
exist`, `stream "x" is not configured in application "y"`).

### `PUT /abr-groups/{id}`

Role: operator. Updates a group. Returns `204`. It uses the same fields as
create, but leaving out `fallback_stream` keeps the stored value, and
sending `""` clears it. `name` and `app_name` are **not** checked for
empty values here, and `auto_detect` defaults to `false`.

Errors: `404 abr group not found`; `400` from the fallback check.

### `DELETE /abr-groups/{id}`

Role: operator. Returns `204`, even if the group doesn't exist.

### `PUT /abr-groups/{id}/tracks`

Role: operator. Replaces the group's whole track list in one transaction,
in the order given. This is what the panel editor uses. Returns
**`204` with an empty body**.

Body:

```json
{"tracks": [ {track}, ... ]}
```

| Track field | Type | Required | Notes |
|-------------|------|----------|-------|
| `stream_name` | string | yes | A bare stream name (no `/`) or a pattern such as `stream%i` or `cam_*` |
| `src_app_name` | string | no, default the group's `app_name` | A variant can come from another application |
| `bandwidth` | int | no, `0` = auto | Must be >= 0 |
| `avg_bandwidth` | int | no, `0` = auto | Must be >= 0 |
| `resolution` | string | no, `""` = auto | `WIDTHxHEIGHT`, for example `1280x720` |
| `codecs` | string | no, `""` = auto | HLS `CODECS` value |
| `audio_only` | bool | no | |

A field left at auto is filled from the live stream. `BANDWIDTH` comes
from the configured value, then the encoder's hint (FMLE
`totalDatarate`), then the measured ingest rate plus 20%. `RESOLUTION` and
`CODECS` come from the stream's codec info. Each track's label is set to
its stream name, and `frame_rate` is reset to 0.

**Pattern tracks.** A track whose `stream_name` contains `%i` or `*`
expands, when the master is built, to every live stream in `src_app_name`
that matches it, in natural order (`test2` before `test10`). The rewind
master also includes streams that have nDVR recordings. Bandwidth and
resolution set on a pattern track are ignored; each expanded rendition
uses its own values. A stream already listed by name isn't added twice.

**Validation.** Each track's `stream_name` must be one its app would
accept a publish for (see `fallback_stream` above). It doesn't need to be
live. For a pattern track this means the app has `allow_any_stream`, or
has an enabled stream config with that exact `name_pattern` (for example
a `test%i` stream config).

Errors: `400 invalid JSON`; `404 abr group not found`; `400 at least one
track is required`; `400 track stream "x" must be a bare stream name`;
`400 bandwidth must not be negative`; `400 resolution "x" must be
WIDTHxHEIGHT...`; `400` if a stream isn't publishable.

```sh
GROUP_ID=$(curl -s -X POST "$HOST/api/v1/abr-groups" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "Sports", "app_name": "live", "stream_name": "sports", "fallback_stream": "sports_src"}' \
  | jq -r .id)

curl -s -X PUT "$HOST/api/v1/abr-groups/$GROUP_ID/tracks" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"tracks": [
        {"stream_name": "sports_1080", "bandwidth": 6000000, "resolution": "1920x1080"},
        {"stream_name": "sports_720"},
        {"stream_name": "sports_audio", "audio_only": true, "codecs": "mp4a.40.2"}
      ]}'
# 204, empty body. Master: $HOST/live/sports/playlist.m3u8
```

### Variants (single-track endpoints)

These are the older per-variant endpoints. `PUT .../tracks` is the
recommended way to edit a group.

#### `GET /abr-groups/{id}/variants`

Role: viewer. Lists the group's variants, sorted by `sort_order`. It
returns `[]` for an unknown group.

```json
[{
  "id": "77aa...", "group_id": "0d9f...", "stream_name": "sports_720",
  "src_app_name": "live", "label": "sports_720", "bandwidth": 0,
  "avg_bandwidth": 0, "width": 0, "height": 0, "frame_rate": 0,
  "codecs": "", "audio_only": false, "sort_order": 1,
  "created_at": "2026-11-05 08:01:00"
}]
```

#### `POST /abr-groups/{id}/variants`

Role: operator. Adds one variant. Response `201`.

| Field | Type | Notes |
|-------|------|-------|
| `stream_name` | string | Not validated (not even non-empty or publishable) |
| `src_app_name` | string | `""` means the group's app |
| `label` | string | |
| `bandwidth` | int | |
| `width`, `height` | int | |
| `frame_rate` | number | |
| `codecs` | string | |
| `sort_order` | int | |

There is no `avg_bandwidth` or `audio_only` here; use `PUT .../tracks`
for those. The response echoes the request fields plus `id`, `group_id`
and `created_at`, so it has fewer fields than the list (no
`avg_bandwidth` or `audio_only`). An unknown group ID fails with 500 if
foreign keys are enforced.

#### `PUT /abr-groups/{id}/variants/{vid}`

Role: operator. Replaces a variant's fields (same body as `POST`).
Returns `204`. The `{id}` in the path isn't checked; the variant is found
by `{vid}` alone.

Errors: `404 variant not found`.

#### `DELETE /abr-groups/{id}/variants/{vid}`

Role: operator. Returns `204`, even if the variant doesn't exist.

---

## Pull sources

A pull source is an outbound connection that brings a remote stream in as
`{app_name}/{stream_name}`. It reconnects when it drops, and it can fall
back to other URLs.

### Protocols

| `protocol` | URL | Notes |
|------------|-----|-------|
| `rtmp` | `rtmp://`, `rtmps://` | Connects as a player |
| `rtsp` | `rtsp://`, `rtsps://` | TCP-interleaved RTP, H.264 and G.711 |
| `srt` | `srt://` | Caller mode. Uses `passphrase` and `pbkeylen` |
| `mpegts_udp` | `udp://` | The URL is a **local listen address** (a bind, not a dial) |
| `mpegts_http` | `http(s)://` | Continuous MPEG-TS over HTTP |
| `hls` | `http(s)://...m3u8` | Live HLS with MPEG-TS segments. Uses the highest-bandwidth variant. No fMP4, AES or byte ranges |
| `icecast` | `http(s)://` | MP3/AAC audio. The default for paths ending in `.mp3`, `.aac` or `.aacp` |

If `protocol` is empty on create, it is worked out from the URL
(`pull.ProtocolForURL`):

- `rtmp`/`rtmps` → `rtmp`
- `rtsp`/`rtsps` → `rtsp`
- `srt` → `srt`
- `udp` → `mpegts_udp`
- `http`/`https` → `hls` if the path ends in `.m3u8`, else `icecast` for
  `.mp3`/`.aac`/`.aacp`, else `mpegts_http`

An unknown protocol is accepted on create but fails at start with
`400 pull protocol "x" not supported`.

Each fallback URL gets its protocol from its own scheme, so an `srt`
primary can have an `rtmp` fallback. For an `http(s)` fallback, the
primary's protocol is kept if it is `mpegts_http`, `icecast` or `hls`.

### Fallback behavior

When a fallback list is set, the server switches to the next URL right
away on failure, or when a URL sends no media for 10 s. While it is on a
fallback, it checks the primary every `primary_check_s` seconds and
switches back once the primary has delivered media steadily for 3 s.
A source is listed as a live stream only once it has sent media.

### Start, stop and restarts

- Creating a source does **not** start it (`status` is `inactive`). Call
  `POST /pull-sources/{id}/start`.
- `start` and `stop` change only the running state and the `status`
  column. They are **not saved across a server restart**. At startup every
  source's status is reset to `inactive`, and every source with
  `on_demand: false` is started, including ones you had stopped.
  Sources with `on_demand: true` are never started automatically, not even
  by a viewer request (no code starts them on demand). They run only when
  you call `start`.
- Editing a running source restarts it with the new settings.

### Pull source object

```json
{
  "id": "b3a1...",
  "app_name": "live",
  "stream_name": "cam5",
  "url": "rtsp://admin:pw@10.0.0.20/Streaming/Channels/101",
  "protocol": "rtsp",
  "on_demand": false,
  "reconnect": true,
  "reconnect_delay_s": 5,
  "status": "active",
  "created_at": "2026-11-06 07:00:00",
  "has_passphrase": false,
  "pbkeylen": 0,
  "fallback_urls": ["rtmp://backup.example.com/live/cam5"],
  "primary_check_s": 30,
  "active_url": "rtsp://admin:pw@10.0.0.20/Streaming/Channels/101"
}
```

`url`, `fallback_urls` and `active_url` are returned **with** any
credentials they contain (only the live streams list redacts them). The
SRT passphrase is never returned; you only see `has_passphrase`.
`active_url` is the URL feeding the stream right now, or `""` when the
source isn't running or is reconnecting.

### `GET /pull-sources`

Role: viewer. Lists sources, oldest first.

### `POST /pull-sources`

Role: operator. Creates a source. It is not started. Response `201`
returns the object (`status: "inactive"`, `active_url: ""`).

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `app_name` | string | yes | Not checked against existing applications |
| `stream_name` | string | yes | |
| `url` | string | yes | |
| `protocol` | string | no | Worked out from `url` when empty (see above) |
| `on_demand` | bool | no, default `false` | `true` means it isn't started at server startup |
| `reconnect` | bool | no, default `false` | When `false`, the worker stops for good after a failure, once it has tried every fallback URL. Set it to `true` for a source that should stay up |
| `reconnect_delay_s` | int | no, default `5` | `0` becomes `5` |
| `passphrase` | string | no | SRT. 10–79 characters if set |
| `pbkeylen` | int | no | SRT key length (16, 24 or 32 by SRT convention). Not validated |
| `fallback_urls` | string[] | no | Tried in order. Blank entries are dropped. Each one's protocol must be supported |
| `primary_check_s` | int | no, default `30` | How often to probe the primary while on a fallback. `0` = never. Negative values become `0` |

Errors: `400 app_name, stream_name, and url are required`; `400
passphrase must be 10-79 characters`; `400 fallback "x": pull protocol "y"
not supported`.

```sh
PULL_ID=$(curl -s -X POST "$HOST/api/v1/pull-sources" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{
        "app_name": "live",
        "stream_name": "news",
        "url": "srt://203.0.113.50:9000?streamid=news",
        "passphrase": "0123456789abcdef",
        "pbkeylen": 16,
        "reconnect": true,
        "fallback_urls": ["rtmp://backup.example.com/live/news"],
        "primary_check_s": 60
      }' | jq -r .id)

curl -s -X POST "$HOST/api/v1/pull-sources/$PULL_ID/start" -H "Authorization: Bearer $TOKEN"
```

### `PUT /pull-sources/{id}`

Role: operator. Updates a source. Returns `204`. If the source is
running, it is stopped and started again with the new settings.

The fields are the same as create, plus `clear_passphrase`. The
differences:

- `app_name`, `stream_name`, `url`, `protocol`, `on_demand`, `reconnect`,
  `reconnect_delay_s` and `pbkeylen` are always written. Leaving them out
  stores empty, false or zero values. Update does **not** fill in
  `protocol` from the URL, does **not** default `reconnect_delay_s` to 5,
  and does **not** check required fields. Send the full object.
- `passphrase`: an empty value keeps the stored one. Send
  `"clear_passphrase": true` to remove it. `pbkeylen` is only written when
  the passphrase is set or cleared in the same request.
- `fallback_urls` and `primary_check_s`: leaving them out (or sending
  `null`) keeps the stored values. Fallbacks are checked against the
  `protocol` in the request body.

Errors: `400` for passphrase or fallback validation; `404 pull source not
found`.

### `DELETE /pull-sources/{id}`

Role: operator. Stops the source if it is running, then deletes it.
Returns `204`, even if the ID doesn't exist.

### `POST /pull-sources/{id}/start`

Role: operator. Starts the source and sets `status` to `active`. Returns
`204`. Calling it on a running source does nothing.

Errors: `404 pull source not found`; `400` for an unsupported protocol or
fallback.

### `POST /pull-sources/{id}/stop`

Role: operator. Stops the source and sets `status` to `inactive`. Returns
`204`.

Errors: `404 pull source not found`.

---

## Failover rules

A rule watches a primary stream. If the stream stalls for
`stall_timeout_ms`, it pulls a backup, buffers it for `warmup_ms`, and
switches to it. Only `rtmp` and `mp4` backups work. With any other
`backup_protocol` (for example `rtsp`, `srt` or `hls`) the rule is saved
but never fails over.

- `rtmp`: `backup_url` is an RTMP URL to pull.
- `mp4`: `backup_url` is a local path or an `http(s)` URL to a progressive
  MP4 (H.264 + AAC, not fragmented, not HEVC), played in a loop in real
  time.

Enabled rules start being watched when the server starts, and right away
on create or update.

### Failover rule object

```json
{
  "id": "f00d...",
  "app_name": "live",
  "primary_stream": "main",
  "backup_url": "/var/lib/origin-mediaserver/slate.mp4",
  "backup_protocol": "mp4",
  "trigger_type": "automatic",
  "stall_timeout_ms": 5000,
  "warmup_ms": 2000,
  "enabled": true,
  "auto_restore": true,
  "state": "idle",
  "created_at": "2026-11-07 10:00:00"
}
```

`state` is the database column. The API never updates it, so it stays
`idle`. The monitor keeps its real state in memory (`idle`,
`active_primary`, `detecting_failure`, `warming_backup`, `switching`,
`active_backup`, `switching_back`), and this API doesn't return it.

### `GET /failover-rules`

Role: viewer. Lists rules, oldest first.

### `POST /failover-rules`

Role: operator. Creates a rule. Response `201` returns the rule object.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `app_name` | string | yes | |
| `primary_stream` | string | yes | |
| `backup_url` | string | no | Not checked |
| `backup_protocol` | string | no | `rtmp` or `mp4` (others are stored but never fail over) |
| `trigger_type` | string | no, default `automatic` | Stored only. Manual triggering works whatever the value |
| `stall_timeout_ms` | int | no, default `5000` | `0` becomes `5000` |
| `warmup_ms` | int | no, default `2000` | `0` becomes `2000` |
| `enabled` | bool | no, default `false` | Starts watching right away when `true` |
| `auto_restore` | bool | no, default `false` | Switch back when the primary recovers |

Errors: `400 app_name and primary_stream are required`.

### `PUT /failover-rules/{id}`

Role: operator. Replaces a rule and restarts its watcher. Returns `204`.
It uses the same fields as create, but with **no defaults and no required
checks**: a field you leave out is stored empty or zero (for example
`stall_timeout_ms: 0`). Send the full object.

Errors: `404 failover rule not found`.

### `DELETE /failover-rules/{id}`

Role: operator. Stops watching and deletes the rule. Returns `204`, even if
the ID doesn't exist.

### `POST /failover-rules/{id}/trigger`

Role: operator. Triggers a manual failover for the rule's stream, like
`POST /streams/{app}/{name}/failover`. Returns `204`. If the rule isn't
being watched (for example it is disabled), nothing happens.

Errors: `404 rule not found`.

---

## DVR config

These are the global nDVR settings from `[dvr]` in `config.toml`. Per-app
and per-stream settings are on applications and stream configs.

### `GET /dvr-config`

Role: viewer.

```json
{"enabled": true, "storage_path": "./data/dvr", "window_seconds": 7200}
```

### `PUT /dvr-config`

Role: operator. Changes the global settings at runtime. Returns `204`.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `enabled` | bool | no | Left out = unchanged |
| `window_seconds` | int | no | Left out = unchanged. Must be > 0 |
| `storage_path` | string | no | Can't be changed. It must be empty or equal to the current path |

The change is **kept in memory only**. It isn't written to `config.toml`
or the database, so it's lost on restart. Streams that are already
recording pick it up on their next reconnect or reload.

Errors: `400 invalid request body`; `400 storage_path cannot be changed at
runtime...`; `400 window_seconds must be positive`.

---

## Live cache config

This sets where live HLS/DASH output is kept: in RAM, on disk, or
`hybrid`, which moves to disk under memory pressure. There is no `GET`
endpoint for it; the current state is in `live_cache` in `GET /node` and
`GET /monitor`.

### `PUT /live-cache-config`

Role: operator. Applies the change at once and saves it in the `settings`
table. The saved value overrides `[live_cache]` from `config.toml` at
startup.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `mode` | string | yes | `hybrid`, `memory` or `disk` |
| `memory_high_pct` | int | yes | 10–99. In `hybrid`, output moves to disk at this memory use |
| `memory_low_pct` | int | yes | At least 5 and below `memory_high_pct`. Output moves back to RAM below this |

Response `200` returns the new status:

```json
{
  "policy": "hybrid",
  "mode": "memory",
  "memory_used_pct": 41.3,
  "memory_high_pct": 85,
  "memory_low_pct": 70,
  "since": "2026-12-06T08:00:00Z",
  "files": 1240,
  "bytes": 734003200,
  "disk_files": 0,
  "disk_bytes": 0,
  "warning": ""
}
```

`policy` is the configured mode. `mode` is where new output goes right now
(`memory` or `disk`). `since` and `warning` are left out when empty.

Errors: `400 invalid request body`; `400` for each range check (`mode must
be ...`, `memory_high_pct must be 10-99`, `memory_low_pct must be at least
5 and below memory_high_pct`).

---

## Monitoring

These are the dashboard metrics from `internal/sysmon`, sampled every 5 s
from `/proc`. They work on Linux only; on other systems the nullable
fields are `null`. Prometheus metrics are separate, at `/metrics`.

### `GET /monitor`

Role: viewer. Returns the latest snapshot, plus the live cache status and
the number of live `%i` ABR groups.

```json
{
  "time": 1765011600000,
  "interval_s": 5,
  "host": {"hostname": "edge-1", "cores": 16, "uptime_s": 864000},
  "process": {"uptime_s": 3600, "rss_bytes": 512000000, "cpu_pct": 4.2, "goroutines": 410},
  "cpu_pct": 12.5,
  "memory": {"total": 67108864000, "used": 27000000000, "pct": 40.2},
  "disk": {"path": "/var/lib/origin-mediaserver", "total": 1000000000000, "used": 200000000000, "pct": 20},
  "dvr_disk": {"path": "/var/lib/origin-mediaserver/dvr", "total": 1000000000000, "used": 200000000000, "pct": 20},
  "dvr_bytes": 150000000000,
  "network": {"in_bps": 52000000, "out_bps": 410000000, "ingest_bps": 48000000},
  "connections": {"http": 220, "rtmp": 14, "total": 234},
  "services": [{"name": "rtmp", "proto": "tcp", "listen": "0.0.0.0:1935", "status": "up", "enabled": true}],
  "streams": {"active": 14, "stalled": 0, "viewers": 220},
  "totals": {"since": 1765008000000, "bytes_in": 172800000000, "published": 20, "ended": 6, "pull_attempts": 3, "pull_failures": 1},
  "live_cache": {"policy": "hybrid", "mode": "memory", "...": "..."},
  "abr_groups_live": 2
}
```

`time` and `totals.since` are Unix milliseconds. Service `status` is `up`,
`down`, `disabled` or `unknown`. `host.uptime_s`, `process.rss_bytes`,
`process.cpu_pct`, `cpu_pct`, `memory`, `disk`, `dvr_disk`, `dvr_bytes`,
`network.in_bps`/`out_bps` and `connections` can be `null`.

Errors: `503 monitoring not running`.

### `GET /monitor/history?range=5m|15m|1h|24h`

Role: viewer. Returns chart history. `range` defaults to `15m`. Ranges up
to `1h` use 5 s samples; `24h` uses 1-minute averages.

```json
{
  "range": "15m",
  "step_s": 5,
  "samples": [
    {"t": 1765011600000, "net_in_bps": 52000000, "net_out_bps": 410000000, "ingest_bps": 48000000,
     "cpu_pct": 12.5, "proc_cpu_pct": 4.2, "mem_pct": 40.2, "streams": 14, "viewers": 220,
     "published": 0, "ended": 0, "pull_attempts": 0, "pull_failures": 0}
  ]
}
```

`t` is Unix milliseconds at the end of the interval. `published`, `ended`,
`pull_attempts` and `pull_failures` are counts per interval.

Errors: `400 range must be 5m, 15m, 1h or 24h`; `503 monitoring not
running`.

---

## Node and cluster

### `GET /node`

Role: viewer. Returns information about this node.

```json
{
  "node_name": "origin-1",
  "version": "0.1.0",
  "stream_count": 14,
  "abr_groups": ["live/test"],
  "data_dir": "./data",
  "rtmp_listen": "0.0.0.0:1935",
  "http_listen": "0.0.0.0:8080",
  "srt": {"enabled": true, "listen": "0.0.0.0:4000", "latency_ms": 200},
  "hls": {"segment_duration": 4, "playlist_size": 6},
  "dvr": {"enabled": true, "storage_path": "./data/dvr", "window_seconds": 7200},
  "live_cache": {"policy": "hybrid", "mode": "memory", "...": "..."}
}
```

`abr_groups` lists the live automatic `%i` groups as `app/group`.
`version` is hard-coded to `"0.1.0"`. The SRT passphrase is never
returned. `dvr` shows the `[dvr]` values as loaded from `config.toml`;
after a runtime change, `GET /dvr-config` is the current value.

### `GET /nodes`

Role: viewer. Lists this node plus the peers found through NATS
heartbeats. Peers that have gone quiet are left out; use `/cluster` to see
them. With multinode off, only this node is returned.

```json
[
  {"node_id": "local", "node_name": "origin-1", "url": "", "streams": ["live/cam1"], "self": true},
  {"node_id": "8c1e...", "node_name": "origin-2", "url": "http://origin-2:8080", "streams": ["live/cam2"],
   "self": false, "last_seen": "2026-12-06T09:59:58Z"}
]
```

`node_id` is `"local"` when multinode is off. `last_seen` appears only on
peers.

### `GET /cluster`

Role: viewer. Returns the multinode status and every known node, including
unreachable peers that haven't been forgotten yet (`peer_forget_s`). This
feeds the panel's Cluster → Servers page.

```json
{
  "enabled": true,
  "connected": true,
  "ready": true,
  "nats_url": "nats://user:***@nats.example.com:4222",
  "ownership_policy": "first_publisher",
  "heartbeat_interval_s": 2,
  "peer_forget_s": 600,
  "nodes": [
    {"node_id": "8c1e...", "node_name": "origin-1", "url": "http://origin-1:8080", "priority": 0,
     "reachable": true, "live_streams": 14, "ndvr_streams": 3, "ndvr_publishing": 2,
     "last_seen": "2026-12-06T10:00:00Z", "self": true}
  ]
}
```

- `ready` means the node has been connected long enough (2 heartbeats)
  to trust its view of the cluster.
- `nats_url`, `ownership_policy`, `heartbeat_interval_s` and
  `peer_forget_s` are left out when multinode is off.
- The NATS URL has its password masked.
- The node with `self: true` is always first.

---

## DRM test

### `POST /applications/{id}/drm/test`

Role: operator. Fetches keys from DRMtoday using the application's saved
DRM settings, and reports the key IDs and DRM systems that came back. The
keys themselves are never returned. Save the settings first with
`PUT /applications/{id}`; the test doesn't need DRM to be `enabled`.

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `asset_id` | string | no | Defaults to the app's asset ID template expanded for a stream named `test` |

The body is optional, and an invalid body is ignored. The request times
out after 30 s.

Response `200` on success:

```json
{
  "ok": true,
  "asset_id": "live_test",
  "keys": [
    {"kid": "0f1e2d3c-...", "use": "video", "systems": ["Widevine", "PlayReady", "FairPlay"]},
    {"kid": "9a8b7c6d-...", "use": "audio", "systems": ["Widevine", "PlayReady", "FairPlay"]}
  ]
}
```

A DRMtoday failure also returns **`200`**, with `ok: false`:

```json
{"ok": false, "asset_id": "live_test", "error": "drm: cpix: 412 Could not find the CPIX StreamType config"}
```

A system ID that has no known name is shown as its raw ID.

Errors: `404 application not found`.

---

## Playback and ingest URLs (not part of the REST API)

These routes are public: they need no JWT or API token. They are served
on the same HTTP port.

### Live playback

| URL | Content |
|-----|---------|
| `GET /{app}/{stream}/playlist.m3u8` | HLS master playlist (one stream, or an ABR group) |
| `GET /{app}/{stream}/chunks.m3u8` | HLS media playlist |
| `GET /{app}/{stream}/{segment}` | HLS/DASH segments and init segments |
| `GET /{app}/{stream}/audio/index.m3u8`, `/{app}/{stream}/audio/{segment}` | Separate audio playlist (`hls.separate_audio_track`) |
| `GET /{app}/{stream}/manifest.mpd` | DASH manifest |
| `GET /{app}/{stream}/mpeg.2ts` | Continuous MPEG-TS over one HTTP response (refused for DRM-protected streams) |
| `GET /dash-utc-time` | UTC time for DASH `UTCTiming` (plain text, RFC 3339) |

### ABR groups

| URL | Content |
|-----|---------|
| `GET /{app}/{group}/playlist.m3u8` | Multi-variant master. For manual groups `{group}` is the group's `stream_name`; for `%i` groups it's the pattern prefix. If every variant is offline it returns 503 |
| `GET /{app}/{group}/{srcApp}/{srcStream}/chunks.m3u8` | One variant's media playlist |
| `GET /{app}/{group}/{srcApp}/{srcStream}/{segment}` | Variant segment |
| `GET /{app}/{group}/manifest.mpd` | DASH ABR, only for `%i` groups |

### nDVR rewind

| URL | Content |
|-----|---------|
| `/{app}/{stream}/playlist_dvr.m3u8` | The whole rewind window (live) |
| `/{app}/{stream}/playlist_dvr_range-{from_unix}-{length_s}.m3u8` | A fixed range (VOD) |
| `/{app}/{stream}/playlist_dvr_timeshift-{shift_s}[-{depth_s}].m3u8` | Delayed live |
| `/{app}/{stream}/manifest_dvr.mpd`, `manifest_dvr_range-*.mpd`, `manifest_dvr_timeshift-*.mpd` | The same, as DASH |
| `/{app}/{stream}/dvr/{session}/{file}` | Recorded fMP4 files |
| `/{app}/{group}/playlist_dvr*.m3u8`, `/{app}/{group}/{srcApp}/{srcStream}/playlist_dvr*.m3u8` | ABR rewind master and variants (HLS only) |
| `/dvr/{app}/{stream}/index.m3u8?start=<ms>&end=<ms>` | Old URL, kept for existing links |

In a multinode cluster, live-edge playlists for nDVR streams can return
404 (this node isn't the owner) or 503 (ownership unknown), with the
`X-Origin-Owner` header.

### WebRTC

| URL | Content |
|-----|---------|
| `POST /whip/{app}/{stream}` | WHIP publish. Body: SDP offer (`application/sdp`). Header: `Authorization: Bearer <publish_key>`. Returns `201` with an SDP answer and a `Location` header |
| `DELETE /whip/{app}/{stream}/{resource}` | End the WHIP session |
| `POST /whep/{app}/{stream}` | WHEP playback (refused for DRM-protected streams) |
| `DELETE /whep/{app}/{stream}/{resource}` | End the WHEP session |

### Metrics

`GET /metrics` serves Prometheus metrics when `[metrics] enabled`. The
path comes from `[metrics] path`. It needs no auth.

### Ingest URLs

The publish key is the application's `publish_key`. With an empty key,
leave the key part out.

| Protocol | Publish | Play |
|----------|---------|------|
| RTMP (1935), RTMPS (1936) | `rtmp://host/{app}/{stream}?{key}`. The key can also be the whole stream name, or any `?`/`&` parameter after it. Adobe auth (`authmod=adobe`) uses the app's `push_login`/`push_password` | `rtmp://host/{app}/{stream}` |
| SRT (4000/udp) | streamid `{app}/{stream}?{key}` or `#!::r={app}/{stream}?{key},m=publish` | streamid `play/{app}/{stream}` or `#!::r={app}/{stream},m=request` |
| WHIP | `POST /whip/{app}/{stream}` with `Authorization: Bearer {key}` | WHEP, see above |
| Icecast (8005) | `SOURCE` or `PUT` to `/{app}/{stream}`. The Basic auth password is the key; the username is ignored | — |
| MPEG-TS UDP (5000/udp) | `[mpegts] udp_listen` | — |

With `[rtmp] route_app` set (for example `cdnlive`), an encoder that has
only a stream key field can publish to `rtmp://host/cdnlive` with the key
`{app}-{stream}`.

---

## Notes on current behavior

These are places where the code does something you might not expect.
They are recorded here so clients don't depend on them by accident.

- Application fields `out_mpegts`, `out_ll_hls`, `scte35_passthrough` and
  `hls_playlist_window` (and the matching stream config fields) are saved
  and returned, but the output pipeline (`streamoutputs`) doesn't read
  them. `hls_seg_duration_s` is only used as the nDVR segment duration.
  LL-HLS and `mpeg.2ts` are controlled by `config.toml`.
- `ad_marker_format`, `scte35_mode` and user `role` values aren't checked
  against their allowed sets.
- `PUT` on applications, stream configs, pull sources and failover rules
  replaces every field, and fields you leave out go back to defaults or
  zero. Some fields are exceptions; see each endpoint.
- Several deletes, and the stream config update, return `204` for an ID
  that doesn't exist.
- `GET /streams/{app}/{name}/dvr` returns `200` with zeros for a stream
  that has no recording.
- `POST /applications/{id}/drm/test` returns `200` with `ok: false` when
  DRMtoday fails.
- API tokens work only through `?api_key=`, not `Authorization: Bearer`.
  Their `scopes` aren't enforced.
