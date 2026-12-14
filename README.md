# attendance

A small Go app that calls an HTTP API every day at a set time. Standard library only.

## Run

Copy the example settings, edit them, and start the app:

```powershell
Copy-Item .env.example .env
```

```powershell
go run .
```

The app reads `.env` from the folder it runs in. To use another file, set `ENV_FILE`, e.g. `$env:ENV_FILE = "prod.env"`. Variables already set in the real environment override the file, which is handy for a one-off change:

```powershell
$env:RUN_ON_START = "true"; go run .
```

`.env` syntax: one `KEY=value` per line, `#` starts a comment, and an optional `export ` prefix is allowed. Wrap a value in single quotes to keep it exactly as written (best for JSON in `API_BODY`), or in double quotes to use `\"`, `\\`, `\n` escapes. In an unquoted value, ` #` (space then hash) starts a comment.

`.env` holds your password, so it is listed in `.gitignore`.

### Jejak Ranger login (access token)

Set the Keycloak login and the app fetches an access token before calling the API, the same way the Jejak Ranger login form does (`web/auth.ts` in the jejak-ranger repo):

```
KEYCLOAK_ISSUER=https://internal-keycloack.jejakin.com/realms/jejakin
KEYCLOAK_CLIENT_ID=jejak-ranger
KEYCLOAK_USERNAME=you@jejakin.com
KEYCLOAK_PASSWORD=...
```

The token request is `POST {issuer}/protocol/openid-connect/token` with `grant_type=password`, `client_id`, `username`, `password` and `scope=openid email profile`, sent as a form. The `access_token` from the reply is sent to the API as `Authorization: Bearer <token>`. The token is reused until a minute before it expires, about 12 hours later. If the API answers 401, the app logs in again on the retry.

- `jejak-ranger` is a public client, so leave `KEYCLOAK_CLIENT_SECRET` empty. Keycloak rejects a secret it doesn't expect.
- The username is your full email address.
- Set `KEYCLOAK_TOKEN_URL` instead of `KEYCLOAK_ISSUER` if the token endpoint is somewhere non-standard.
- "Account is not fully set up" means the account still needs its first password change. Log in to Jejak Ranger once to do that.

### Clock in and clock out

Give each run time a label, and use `{label}` in `API_URL`:

```
API_URL=https://YOUR-RANGER-HOST/api/v1/attendance/clock-{label}
SCHEDULE_TIMES=08:00=in,17:00=out
```

The 08:00 run calls `.../clock-in` and the 17:00 run calls `.../clock-out`. `RUN_ON_START` uses the latest time that has already passed today: `in` before 17:00, `out` after it.

### User-Agent

Every request, including the token request, is sent with a browser User-Agent (Chrome on Android) instead of Go's default `Go-http-client/1.1`, which Cloudflare in front of jejakin.com often answers with 403 Forbidden. Set `USER_AGENT` to use a different one. A `User-Agent` in `API_HEADERS` overrides it for the API call only.

Ranger's clock-in and clock-out take `multipart/form-data` with `photo` (a JPEG), `latitude`, `longitude` and `area`. The `.form` files in `examples/sample` use those fields.

The examples below set variables in PowerShell for brevity; the same lines work in `.env` without `$env:` and quotes.

### Sending multipart/form-data

Use `API_FORM` instead of `API_BODY`. Separate fields with `;`, and start a value with `@` to upload a file:

```powershell
$env:API_URL = "https://example.com/api/checkin"
$env:API_HEADERS = "Authorization: Bearer YOUR_TOKEN"
$env:API_FORM = "employee_id=123; type=checkin; photo=@C:/pics/selfie.jpg"
go run .
```

The method defaults to `POST`, and `Content-Type` (with its boundary) is set for you, replacing any `Content-Type` in `API_HEADERS`. Files are read again on every call, so you can update them between runs.

### Rotating through several payloads

`API_BODY` and `API_FORM` can each hold several whole payloads separated by `||`. Each day uses the next one, and after the last it starts again from the first. Every run on the same day, such as clock-in and clock-out, sends that day's payload:

```powershell
$env:API_FORM = "type=checkin; photo=@C:/pics/a.jpg || type=checkin; photo=@C:/pics/b.jpg || type=checkin; photo=@C:/pics/c.jpg"
```

```powershell
$env:API_BODY = '{"note":"Office"} || {"note":"WFH"}'
```

The position is saved to `STATE_FILE` (default `attendance.state` in the working folder), so a restart carries on where it left off. A failed run still counts once its retries are used up. A run interrupted by Ctrl+C keeps its turn.

### Rotating payloads from a folder

For multipart payloads with several fields, a folder is easier to read than one long `API_FORM` line. Set `PAYLOAD_DIR` to a folder of `.form` files, one payload per file.

Files are grouped by the part of their name before the last `-`, and each day sticks to one group, so clock-in and clock-out always send the same location:

```
examples/sample/
  home-01.form    home-02.form      group "home"
  office-01.form  office-02.form    group "office"
  photos/home-1.jpg ... office-2.jpg
```

- **Each new day moves to the next group,** in name order: home, office, home, ...
- **Within a group, each run takes the next file,** so the photo changes from run to run.
- **A file name without `-`** is a group of its own.

With three files per group (`wfh-01..03`, `wfo-01..03`) and clock-in plus clock-out each day:

| Day | Clock-in | Clock-out |
|---|---|---|
| 1 | wfh-01 | wfh-02 |
| 2 | wfo-01 | wfo-02 |
| 3 | wfh-03 | wfh-01 |
| 4 | wfo-03 | wfo-01 |

Only days that have a run count, so weekends and `SKIP_DATES` don't move the rotation along. A day is the date of the scheduled time, so a run moved past midnight by jitter still counts as its own day.

A `.form` file has one field per line. `#` starts a comment, and a value starting with `@` uploads that file. Relative paths start from the `.form` file's folder. Values may contain `;`.

```
photo=@photos/office-1.jpg
latitude=-6.1754000
longitude=106.8272000
area=Sample Office, Jakarta
```

Try the sample (replace `API_URL` and the login in `examples/sample/sample.env` first). It uses placeholder photos and made-up locations; copy the folder and put your own in the copy:

```powershell
$env:ENV_FILE = "examples/sample/sample.env"; go run .
```

`PAYLOAD_DIR` can't be combined with `API_BODY` or `API_FORM`. The method defaults to `POST`. Files in the folder are read at startup, so restart after adding or removing a `.form` file. Photos are read again on every run.

### Random time (jitter)

`JITTER=30m` moves each run to a random time up to 30 minutes before or after the scheduled time, so `SCHEDULE_TIMES=08:00` runs somewhere between 07:30 and 08:30. A new time is picked for every run, and the log shows it:

```
next run at Mon, 14 Dec 2026 08:17:32 WIB (08:00 +17m32s jitter)
```

Use Go duration syntax such as `30m`, `1h` or `90s`, from 0 to 12h. With jitter, a run can happen before the scheduled time. If the app starts inside that early window, for example at 07:50 when 07:40 was picked, it runs right away. If the computer was asleep through a run's whole window, that run is skipped instead of sent late.

### Skipping days

- `WEEKDAYS_ONLY=true` runs Monday to Friday only.
- `SKIP_DATES` skips holidays or leave. List `YYYY-MM-DD` dates separated by commas, and use `..` for an inclusive range:

```
WEEKDAYS_ONLY=true
SKIP_DATES=2026-12-25, 2026-12-29..2026-12-31, 2027-01-01
```

Skipped days are left out of the schedule entirely, so the log's "next run at" shows the next real run day. Skipped days don't move the payload rotation along. Restart the app after changing these settings. `RUN_ON_START` still runs once at startup, even on a skipped day.

Build a binary with `go build -o attendance.exe .`

## Configuration

| Variable         | Default  | Description                                          |
|------------------|----------|------------------------------------------------------|
| `API_URL`        | required | Endpoint to call; may contain `{label}`              |
| `API_METHOD`     | `GET` (`POST` with `API_FORM`) | HTTP method                    |
| `API_HEADERS`    |          | `Key: Value` pairs separated by `;`                  |
| `API_BODY`       |          | Raw request body; several separated by `\|\|`        |
| `API_FORM`       |          | multipart fields `name=value; file=@path`            |
| `PAYLOAD_DIR`    |          | Folder of `.form` files, one payload each, rotated   |
| `KEYCLOAK_ISSUER`   |       | Keycloak realm URL; turns on the token login         |
| `KEYCLOAK_TOKEN_URL`|       | Full token endpoint, instead of `KEYCLOAK_ISSUER`    |
| `KEYCLOAK_CLIENT_ID`|       | e.g. `jejak-ranger`                                  |
| `KEYCLOAK_USERNAME` |       | Your email                                           |
| `KEYCLOAK_PASSWORD` |       | Your password                                        |
| `KEYCLOAK_CLIENT_SECRET` |  | Only for confidential clients                        |
| `KEYCLOAK_SCOPE`    | `openid email profile` | Token scope                         |
| `STATE_FILE`     | `attendance.state` | Saves the rotation position between restarts |
| `ENV_FILE`       | `.env`   | Settings file to load (environment variable only)    |
| `SCHEDULE_TIMES` | `08:00`  | Comma-separated `HH:MM` or `HH:MM=label` times       |
| `TIMEZONE`       | `Local`  | IANA zone, e.g. `Asia/Jakarta`                       |
| `JITTER`         | `0`      | Random shift of each run, ± this much, e.g. `30m`    |
| `WEEKDAYS_ONLY`  | `false`  | Skip Saturday and Sunday                             |
| `SKIP_DATES`     |          | Dates to skip, e.g. `2026-12-25, 2026-12-29..2026-12-31` |
| `RUN_ON_START`   | `false`  | Also call the API once at startup                    |
| `USER_AGENT`     | Chrome on Android | User-Agent for every request         |
| `MAX_RETRIES`    | `3`      | Retries on failure (backoff 10s, 20s, 40s, ...)      |

The app must keep running to fire on schedule; run it as a service, in Docker, or under a process manager. Stop it with Ctrl+C.
