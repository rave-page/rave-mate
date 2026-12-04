# Retry storms 2026-12-04 (fpcalc + auto go-live 401)

Source: set-PC log `%LOCALAPPDATA%\rave-mate\logs\rave-mate.log`, set 2026-12-03 ~22:57-23:53, nightly 479.

## A. Fingerprint retry storm

**Root cause** `internal/libfp/libfp.go` (pre-fix) `refill()` re-queues every track lacking a print each
pass; `drain()` only logged a failure, kept no record. 7 failing files -> batch 3 / 20 s tick ->
every file re-fpcalc'd ~every 60-80 s, forever (3542 attempts in the current log, 253 per file).
Amplifier: `internal/worker/supervisor.go` `runStream` discarded the worker process on ANY error, incl.
a handler-reported fpcalc failure -> one `rave-mate-worker-fingerprint.exe` respawn per failed file.

**Governor was not the gap.** `libfpwire.go` already gates the sweep on `governor.BackgroundAllowed` /
`WaitWhileBusy`. Log: last fingerprint attempt 22:59:21, `[governor] streaming changed true` 22:59:36,
none after. Storm ran while OBS was not streaming (incl. 22:57:27-22:59:36 flap). No second signal added.
Global gating of the background worker pool rejected: it also carries user-interactive jobs (player
peaks, renders, set publish).

**Why fpcalc exits 2** (verified by hand on the set PC, read-only):
- 32-bit-int FLAC (`ffprobe`: `sample_fmt=s32 bits_per_raw_sample=32`), e.g. `66 - One True God - Move Slow.flac`,
  `29 - One True God - Kevin Spacey.flac`. Bundled `fpcalc 1.5.1 (FFmpeg Lavc58.134 = 4.4)` ->
  `ERROR: Error decoding audio frame (Invalid data found...) / Not enough audio data`, exit 2.
  ffmpeg 8.0.1 decodes them. Not our argument bug (args: `-json -length 120 <path>`, exec passes path verbatim).
- Corrupt files: `225 - Transforma, The FI5TH - Maestro.flac`, `Commodo - Contraband (Original Mix).flac` start
  with zero bytes (truncated/zero-filled download). Unfixable -> backoff.

**Fix** (commit A)
- `internal/libdb/fpfailures.go`: table `fingerprint_failures` (path PK, size, mtime_ns, class, attempts,
  last/next attempt). Machine-local, not journaled.
- `internal/libfp/libfp.go`: failure record per path; identity = size + mtime. Skip while unchanged and
  before `NextAttempt`; backoff 1h doubling, cap 24h; changed file eligible immediately; success clears.
  Log once per file/identity/class (hex pointer runs normalised out of class). `Coverage.Backoff` count.
  Fake clock/stat via `Options.Now/Stat`.
- `internal/worker/fingerprint.go`: fpcalc stderr tail (2 lines, 300 B) in the error. On non-timeout fpcalc
  failure: ffmpeg decode -> temp mono 11025 Hz WAV (cap 2 h) -> fpcalc. Real-file probe: Move Slow.flac
  -> 3498-char print, dur 141.6 (= ffprobe); Transforma -> combined error, record + backoff.
- `internal/worker/supervisor.go`: `*HandlerError` (worker replied ok=false) releases the process; only
  transport/timeout errors discard.

**After fix**: 32-bit FLACs fingerprint via fallback (needs ffmpeg resolvable; set PC has it on PATH).
Corrupt files: 1 attempt, then 1h, 2h, ... 24h; one `[libfp] compute failed` line per class. The
`[worker] ... failed` WARN still prints per attempt (now <= ~1/day/file at steady state).

## B. Auto go-live 401 storm

**Root cause**
- No access-token refresh exists anywhere in rave-mate. `internal/shared/auth/auth.go` `Restore()` loads the
  persisted pair; `SignedIn()` = access token non-empty, regardless of expiry. Refresh token held, never used.
- `internal/app/app.go` passes `authMgr.Token` (stale) into `autoLiveDriver`; `internal/app/autolive.go`
  `tick` (pre-fix L67-74) on any Start error: warn + `return // retry next tick` -> every 3 s sampler tick
  (`watchStreaming`, app.go). 1091 x 401 in 57 min.
- Stream child (`proc:stream`) only uses the `UserToken` handed in `StartArgs`; it never holds a refresh
  token (by design - tokens stay in the daemon).
- `fix-publish-token-refresh` (bc90d659 / fdadd519, merged 1eb62ea7) IS on development, but it refreshes the
  per-stream PUBLISH token (`/streams/{id}/token-refresh`) after a stream exists. It cannot help
  `POST /streams` with an expired USER access token.

**Fix** (commit B)
- `internal/api/client.go` `RefreshAccessToken`: hand-written `POST /auth/refresh` (`{refresh_token}` ->
  `{access_token, refresh_token}`), same pattern as `RefreshPublishToken`. Op not in the genapi filter;
  `make generate-api` NOT run (needs a live spec fetch; brief forbids real API calls).
- `internal/shared/auth/auth.go` `Manager.RefreshAccess(ctx, stale)`: single-flight; returns current token if
  someone already rotated `stale` (server revokes the family on refresh-token reuse); persists + emits.
- `internal/app/autolive.go`: on 401 (as `*api.StatusError` or its IPC text `"<path> -> 401:"`) refresh
  once in the daemon, retry Start once with the fresh token. Any failure -> backoff 15 s doubling, cap 5 min;
  warn once per failure class; refresh dead -> ONE toast "Session expired - sign in again to go live".
  New token (re-sign-in) -> immediate retry, toast re-armed; stream stop resets backoff; "recovered" logged.
- `internal/app/app.go`: wires `refresh` + toasts via `lateNotify` (frontend built after the driver). Also
  wires the pre-existing signed-out nudge (`notify` was never set).

Tests: `autolive_refresh_test.go` (httptest: 401 -> refresh -> retry; refresh rejected -> 5..10 POSTs in
20 min vs 400, 1 warn, 1 toast, re-sign-in immediate; 500 backoff without refresh; single-flight),
`libfp_test.go` (backoff/cap/identity/restart/class), `drops_test.go` (failure-record round trip),
`fingerprint_test.go` (stderr tail, `*HandlerError`).

## Unverified / follow-ups
- Not run against the live app or real API (brief). Server `/auth/refresh` contract taken from the web
  repo's generated `AuthService.refreshAccessToken` (RefreshIn/RefreshOut); not exercised for real.
- Whether the desktop grant returned a refresh token on the set PC (`hasRefresh` not in current logs). If
  none is held, `RefreshAccess` -> `ErrNoRefresh` -> backoff + toast (no storm), but no silent recovery.
- Other daemon users of `authMgr.Token` (playsync, library sync, studio) still get no proactive refresh;
  they benefit only when auto-live refreshes. Proper fix: refresh on 401 / before expiry in one place.
- Stream child `reacquire` (publisher.go) reuses the `UserToken` captured at Start; an access token
  expiring mid-set + failed publish-token refresh -> reacquire 401s (child-side backoff exists).
- `RefreshAccessToken` belongs in the generated client: add `refreshAccessToken` to the genapi filter and
  `make generate-api` when the spec can be fetched.
- fpcalc fallback fingerprints are from a mono 11025 Hz pre-decode (Chromaprint's own working format);
  expected equal to a native decode, not compared bit-for-bit.
- Updating the bundled Chromaprint (1.5.1 -> a build on FFmpeg >= 6) would remove the fallback need.
