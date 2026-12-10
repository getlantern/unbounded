# BU Client Info on proxy.io Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Browsers Unbounded egress reports the censored client's `ClientInfo` (device ID, platform, pro, version, country) on `proxy.io`, with the volunteer's country on `broflake.donor_country`.

**Architecture:** The client sends `ClientInfo` as SOCKS5 username/password credentials inside its QUIC+TLS tunnel to the egress. The egress authenticates every stream (no-auth or user/pass), binds the first client info to the consumer session, and rebuilds that session's `proxy.io` attribute sets. lantern-box's `Injector.Install` builds the credentials from its existing `GetClientInfoFn` and hands them to the unbounded outbound through the box context as an `adapter.UnboundedCredentialsFn`.

**Tech Stack:** Go, `armon/go-socks5`, quic-go fork, OpenTelemetry metrics, sing-box `service` registry, `getlantern/semconv`.

**Spec:** `~/w/unbounded/jay-bu-client-info/docs/superpowers/specs/2026-12-09-bu-client-info-design.md`

## Global Constraints

- **Commit and push are allowed for this work; PRs are DRAFT only.** Commit at the end of each task (repo's commit style), push the `jay/bu-client-info` branch, and open the repo's PR as a draft (`gh pr create --draft`) so CI runs. Never mark a PR ready, merge, or tag.
- **Every PR body is written with the `/write-tech` skill.** Invoke it with the PR's purpose, the spec path, and the issue link (https://github.com/getlantern/engineering/issues/4091); use its output verbatim as the body.
- PR titles (exact): semconv `add broflake.donor_country key`; unbounded `report client info on proxy.io`; lantern-box `unbounded: send ClientInfo to the egress`; radiance `bump lantern-box`; lantern `bump radiance`.
- After pushing, watch CI (`gh pr checks --watch`); fix failures in follow-up commits on the same branch. Report the PR URL and final check status.
- New worktrees: `~/.local/bin/work new --repo <repo> --branch jay/bu-client-info .` (creates `~/w/<repo>/jay-bu-client-info` off `origin/main`). unbounded already has one at `~/w/unbounded/jay-bu-client-info`.
- Cross-repo deps before tags exist: pin the dependency's **pushed** branch commit, `go get github.com/getlantern/<dep>@<full sha>` then `go mod tidy` — never a local `replace` (CI can't resolve it). Re-pin when the dependency branch gets new commits. Never edit `go.sum` by hand. If the module proxy can't fetch it, use `GOPRIVATE=github.com/getlantern/*` for the `go get`.
- Build output goes to `$TMPDIR` (`go build -o $TMPDIR/x ./...` or `go vet ./...`), never into the worktree.
- Attribute keys come from semconv; no hardcoded key strings in new code.
- Key spelling is exactly `broflake.donor_country`.
- SOCKS5 method codes: no-auth `0x00`, user/pass `0x02`; user/pass subnegotiation version `0x01`; each of username and password ≤ 255 bytes.
- Client greeting with credentials offers `[0x02, 0x00]` in that order.
- The egress must never fail a stream because client info is missing or malformed.
- The direct-exit path in lantern-box must never carry `ClientInfo`.
- Tests assert returned values and recorded attribute sets, never log output.
- Comments wrap at ~80 columns, broken at natural boundaries; preserve existing comments verbatim.

## Review Focus

1. **Old client → new egress:** a `[0x05,0x01,0x00]` greeting is answered `[0x05,0x00]` and served exactly as today. Pinned in Task 4 (`TestSOCKS5Server_ServesOldAndNewClients`).
2. **New client → old egress:** the server picks `0x00`; the client skips subnegotiation and CONNECTs. Pinned in Task 2 (`TestSOCKS5Dialer_CredentialsFallBackWhenServerPicksNoAuth`).
3. **Bytes before identification are still counted** (QUIC handshake, first greeting), on the unidentified set rather than dropped. Pinned in Task 3 (`TestErrorlessConn_CountsBeforeIdentification`).
4. **Identification survives migration:** a session identified on WebSocket A reports client attributes on WebSocket B. Pinned in Task 3 (`TestConsumerSession_AttachAfterIdentifyIsIdentified`, `TestCreateOrMigrate_KeepsSessionAcrossMigration`).
5. **Hostile or garbage credentials** (bad JSON, empty, 255-byte junk) still get success and a working stream. Pinned in Task 4 (`TestClientInfoAuthenticator_*`).

---

### Task 1: semconv key

**Files:**
- Modify: `~/w/semconv/jay-bu-client-info/custom.go` (new const group)

**Interfaces:**
- Produces: `semconv.BroflakeDonorCountryKey attribute.Key = "broflake.donor_country"`

- [ ] **Step 1:** Create the worktree (`work new --repo semconv ...`).
- [ ] **Step 2:** Add a const group headed `// Browsers Unbounded (broflake)` with `BroflakeDonorCountryKey`, commented as the ISO country of the volunteer relaying a Browsers Unbounded session, geolocated by the egress. Follow `custom.go`'s existing group style.
- [ ] **Step 3:** Run `go vet ./... && go test ./...`. Expected: PASS.
- [ ] **Step 4:** Commit, push, open the draft PR (`/write-tech` body), watch CI green. Report the pushed commit SHA — Task 3 pins it.

---

### Task 2: clientcore sends credentials

**Files:**
- Modify: `~/w/unbounded/jay-bu-client-info/clientcore/socks5.go`
- Test: `~/w/unbounded/jay-bu-client-info/clientcore/socks5_test.go` (reuse its fake-server helpers)

**Interfaces:**
- Produces:
  - `type SOCKS5Credentials func() (user, pass string)`
  - `func CreateSOCKS5DialerWithCredentials(c ReliableStreamLayer, creds SOCKS5Credentials) SOCKS5Dialer`
  - `CreateSOCKS5Dialer(c)` stays, as `CreateSOCKS5DialerWithCredentials(c, nil)`.

- [ ] **Step 1: Write failing tests**
  - `TestSOCKS5Dialer_SendsCredentialsWhenServerPicksUserPass`: creds `("dev-1", "{\"DeviceID\":\"dev-1\"}")`. The server asserts the greeting is `[5,2,2,0]`, replies `[5,2]`, reads the subnegotiation and asserts `[1,5,"dev-1",len(pass),pass]`, replies `[1,0]`, then accepts CONNECT. The dial returns a conn and no error.
  - `TestSOCKS5Dialer_CredentialsFallBackWhenServerPicksNoAuth`: same creds; the server replies `[5,0]`, and the next bytes it reads are the CONNECT request (`[5,1,0,...]`). The dial succeeds.
  - `TestSOCKS5Dialer_NoCredentialsOfferNoAuthOnly`: nil creds, and separately creds returning `("","")`. The greeting is `[5,1,0]`.
  - `TestSOCKS5Dialer_OversizedCredentialsOfferNoAuthOnly`: a 256-byte password gives greeting `[5,1,0]`.
  - `TestSOCKS5Dialer_AuthRejected`: the server replies `[1,1]`. The dial returns an error and the conn is closed.
  - `TestSOCKS5Dialer_StalledAuthIsBoundedByDeadline`: the server picks `0x02` and then never answers the subnegotiation. With a 100ms ctx deadline, the error `errors.Is` `context.DeadlineExceeded`.
- [ ] **Step 2:** Run `go test ./clientcore -run SOCKS5`. Expected: the new tests FAIL (undefined `CreateSOCKS5DialerWithCredentials`).
- [ ] **Step 3: Implement.**
  - `socks5Handshake(ctx, conn, connectReq, user, pass string)` builds the greeting from whether the credentials are usable (both non-empty, each ≤255 bytes).
  - On a `0x02` selection it runs the subnegotiation (reply VER must be `0x01`, STATUS `0x00`).
  - On a `0x02` selection when it offered none, it errors as today's unsupported-method path does.
  - `creds` is called once per dial.
- [ ] **Step 4:** Run `go test ./clientcore/...`. Expected: PASS, including the five existing `TestSOCKS5Dialer_*` tests.
- [ ] **Step 5:** Commit and push `jay/bu-client-info`. Open the unbounded draft PR now if Task 3/4 haven't (`/write-tech` body covering the whole PR's scope; later tasks update the body via `/write-tech` again). Report the pushed SHA — Task 5 pins it.

---

### Task 3: egress attribute sets and consumer session

**Files:**
- Create: `egress/clientinfo.go`, `egress/clientinfo_test.go`, `egress/testdata/clientinfo.json`
- Create: `egress/session.go`, `egress/session_test.go`
- Modify: `egress/proxyio.go`, `egress/proxyio_test.go`, `egress/websocket.go`, `egress/quic.go`, `egress/egresslib.go`, existing callers/tests of `createOrMigrate` and `proxyIOSetsFor`
- Modify: `go.mod`, `go.sum` (pin semconv at Task 1's pushed SHA)

(All paths are under `~/w/unbounded/jay-bu-client-info`.)

**Interfaces:**
- Consumes: `semconv.BroflakeDonorCountryKey` (Task 1)
- Produces:
  - `type clientInfo struct { DeviceID, Platform string; IsPro bool; CountryCode, Version string }` (untagged JSON, matching lantern-box's `clientcontext.ClientInfo`)
  - `func parseClientInfo(user, pass string) (clientInfo, bool)`
  - `func proxyIOSetsFor(donorCC string, client *clientInfo) *proxyIOSets`
  - `type consumerSession struct` with `func (s *consumerSession) attach(donorCC string, sets *atomic.Pointer[proxyIOSets])` and `func (s *consumerSession) identify(info clientInfo) bool`
  - `createOrMigrate(csid string, pconn net.PacketConn) (*quic.Conn, *quic.Transport, *consumerSession, error)`
  - `errorlessWebSocketPacketConn.ioSets` becomes `*atomic.Pointer[proxyIOSets]`

- [ ] **Step 1: Fixture.** Write `egress/testdata/clientinfo.json` with exactly this content, which Task 5 copies byte-for-byte:
  ```
  {"DeviceID":"9f1c2e4a-0b7d-4c1e-8a2f-3d5e6f708192","Platform":"android","IsPro":true,"CountryCode":"IR","Version":"9.0.12"}
  ```
- [ ] **Step 2: Write failing tests.**
  - `TestParseClientInfo_Fixture`: the password is the fixture and the username its DeviceID. It returns all five values and `true`.
  - `TestParseClientInfo_MalformedPasswordKeepsUsername`: `("dev-1", "not json")` returns `DeviceID=="dev-1"` with the other fields zero, and `true`.
  - `TestParseClientInfo_Empty`: `("", "")` returns `false`.
  - `TestProxyIOSetsFor_Unidentified`: `proxyIOSetsFor("DE", nil)`. The rx set has `proxy.protocol=unbounded`, `proxy.track=unbounded`, `broflake.donor_country=DE` and `network.io.direction=receive`, and has no `geo.country.iso_code` or `client.device_id`.
  - `TestProxyIOSetsFor_Identified`: built with the fixture. It adds `geo.country.iso_code=IR`, `client.device_id`, `client.platform=android`, `client.is_pro=true`, `client.version=9.0.12` and keeps `broflake.donor_country=DE`.
  - `TestProxyIOSetsFor_IdentifiedWithoutCountry`: with an empty CountryCode there is no `geo.country.iso_code`.
  - `TestConsumerSession_IdentifyFirstWins`: the second `identify` returns `false` and leaves the first info in place.
  - `TestConsumerSession_IdentifySwapsCurrentSets`: after `attach("DE", p)` and then `identify(fixture)`, `p.Load()` equals `proxyIOSetsFor("DE", &fixture)`.
  - `TestConsumerSession_AttachAfterIdentifyIsIdentified`: identify, then attach a fresh pointer with `"FR"`. The pointer holds identified sets with donor `FR`.
  - `TestCreateOrMigrate_KeepsSessionAcrossMigration`: two calls with the same csid return the same `*consumerSession`. Follow `migration_test.go`'s setup.
  - `TestErrorlessConn_CountsBeforeIdentification`: a conn whose pointer holds `proxyIOSetsFor("DE", nil)` records a read on `proxy.io` with `broflake.donor_country=DE`. Use `proxyio_test.go`'s manual-reader setup.
- [ ] **Step 3:** Run `go test ./egress -run 'ParseClientInfo|ProxyIOSetsFor|ConsumerSession|KeepsSession|CountsBefore'`. Expected: FAIL (undefined).
- [ ] **Step 4: Implement.**
  - `proxyIOSetsFor` adds attributes per the spec's contract, omitting `geo.country.iso_code` when there is no client CountryCode. Update its contract comment to name the new attributes.
  - `consumerSession` holds `mx`, `client *clientInfo`, `donorCC` and the current WebSocket's `sets` pointer. `identify` rebuilds the current pointer once, outside the hot path.
  - `connectionRecord` gains `session *consumerSession`, created with the record and kept across migration.
  - The read and write paths `Load()` the pointer (nil pointer or nil value means no record).
  - In `handleWebsocket`: build the pointer holding `proxyIOSetsFor(donorCC, nil)` when constructing `wspconn`, then call `session.attach(donorCC, wspconn.ioSets)` after `createOrMigrate`.
  - Replace `attrDonorCountry` with `string(semconv.BroflakeDonorCountryKey)` (or the key itself) everywhere.
- [ ] **Step 5:** Run `go test ./egress/... && go vet ./...`. Expected: PASS.
- [ ] **Step 6:** Commit and push.

---

### Task 4: egress authenticator and wiring

**Files:**
- Create: `egress/socks5auth.go`, `egress/socks5auth_test.go`
- Modify: `egress/egresslib.go` (Accept emits the session-carrying conn), `egress/cmd/sing-box/egress_sing_box.go`, `egress/cmd/socks5/egress_socks5.go`

**Interfaces:**
- Consumes: `consumerSession`, `parseClientInfo` (Task 3)
- Produces:
  - `type sessionStreamConn struct { common.QUICStreamNetConn; session *consumerSession }`
  - `type sessionCarrier interface { consumerSession() *consumerSession }`, implemented by `sessionStreamConn`
  - `type clientInfoAuthenticator struct{}` implementing `socks5.Authenticator` (`GetCode() uint8` returns `socks5.UserPassAuth`)
  - `func SOCKS5AuthMethods() []socks5.Authenticator` returns `{socks5.NoAuthAuthenticator{}, clientInfoAuthenticator{}}`

- [ ] **Step 1: Write failing tests.** Use a fake writer that implements `sessionCarrier` and records what is written to it.
  - `TestClientInfoAuthenticator_IdentifiesSession`: input `[1,len,"<fixture DeviceID>",len,<fixture>]`. The writer gets `[1,0]`, the session's client equals the fixture, and the returned `AuthContext.Method == socks5.UserPassAuth`.
  - `TestClientInfoAuthenticator_MalformedPasswordStillSucceeds`: `("dev-1","{")` gives `[1,0]` and a session DeviceID of `dev-1`.
  - `TestClientInfoAuthenticator_EmptyCredentialsSucceedUnidentified`: zero-length user and pass give `[1,0]` and leave the session unidentified.
  - `TestClientInfoAuthenticator_MaxLengthJunkSucceeds`: 255 bytes of `0xff` for both give `[1,0]`.
  - `TestClientInfoAuthenticator_WriterWithoutSessionSucceeds`: a plain `bytes.Buffer` writer gives `[1,0]` and no panic.
  - `TestClientInfoAuthenticator_BadVersionErrors`: a first byte of `0x05` returns an error.
  - `TestSOCKS5Server_ServesOldAndNewClients`: `socks5.New(&socks5.Config{AuthMethods: SOCKS5AuthMethods(), Dial: <fake>})` served over `net.Pipe`.
    - Greeting `[5,1,0]` gets the reply `[5,0]`, and CONNECT succeeds.
    - Greeting `[5,2,2,0]` gets `[5,2]`, then the subnegotiation and CONNECT succeed.
- [ ] **Step 2:** Run `go test ./egress -run 'ClientInfoAuthenticator|SOCKS5Server'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - The authenticator reads the RFC 1929 subnegotiation from `reader` and writes `[1,0]` to `writer`.
  - If `writer` is a `sessionCarrier` and `parseClientInfo` returns ok, it calls `identify`.
  - Its `AuthContext.Payload` carries `"Username"`.
  - `proxyListener` sends `sessionStreamConn{..., session}` on `l.connections`.
  - Both egress cmds set `AuthMethods: egress.SOCKS5AuthMethods()`.
- [ ] **Step 4:** Run `go test ./... && go vet ./...` at the repo root. Expected: PASS.
- [ ] **Step 5:** Commit, push, ensure the draft PR exists and its body (via `/write-tech`) covers clientcore + egress; watch CI green. Report the final SHA — Task 5 re-pins to it if it changed after Task 2.

---

### Task 5: lantern-box sends ClientInfo

**Files:**
- Create: `adapter/unbounded_credentials.go`
- Create: `tracker/clientcontext/unbounded.go`, `tracker/clientcontext/unbounded_test.go`, `tracker/clientcontext/testdata/clientinfo.json` (copy of the Task 3 fixture)
- Modify: `tracker/clientcontext/injector.go`, `tracker/clientcontext/injector_test.go`
- Modify: `protocol/unbounded/outbound.go` (where `CreateSOCKS5Dialer` is called)
- Modify: `go.mod`, `go.sum` (pin unbounded at the latest pushed `jay/bu-client-info` SHA)

(All paths are under `~/w/lantern-box/jay-bu-client-info`, a new worktree.)

**Interfaces:**
- Consumes: `UBClientcore.SOCKS5Credentials`, `UBClientcore.CreateSOCKS5DialerWithCredentials` (Task 2)
- Produces:
  - `type adapter.UnboundedCredentialsFn func() (user, pass string)`
  - `func unboundedCredentials(getInfo GetClientInfoFn) lAdapter.UnboundedCredentialsFn` in `tracker/clientcontext`
  - `Injector.Install` also runs `service.MustRegister[lAdapter.UnboundedCredentialsFn](ctx, unboundedCredentials(i.getInfo))`

`protocol/unbounded` must not import `tracker/clientcontext`. `clientcontext`'s internal tests import the root `lantern-box` package (`box.BaseContext`), which imports `protocol`, so that import cycles in tests.

- [ ] **Step 1: Write failing tests.**
  - `TestInstall_RegistersUnboundedCredentials`: after `Install(ctx)`, `service.FromContext[lAdapter.UnboundedCredentialsFn](ctx)()` returns the DeviceID and the JSON of what `getInfo` returns.
  - `TestUnboundedCredentials_MatchesEgressFixture`: build `ClientInfo` from the fixture's values. The user is the DeviceID and the password is byte-equal to `testdata/clientinfo.json` with its trailing newline trimmed.
  - `TestUnboundedCredentials_NilGetter`: returns nil.
  - `TestUnboundedCredentials_ZeroInfo`: a getter returning `ClientInfo{}` gives `("","")`.
- [ ] **Step 2:** Run `go test ./tracker/clientcontext -run 'Install|UnboundedCredentials'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - `NewOutbound` reads `service.FromContext[lbAdapter.UnboundedCredentialsFn](ctx)`, which is nil when no injector is installed.
  - It converts it to `UBClientcore.SOCKS5Credentials` and passes it to `CreateSOCKS5DialerWithCredentials`.
  - Leave `dialExit`/`listenExit` untouched.
- [ ] **Step 4:** Run `go build -o $TMPDIR/lb/ ./... && go test ./...`. Expected: PASS, and `go list -deps ./protocol/unbounded` does not list `tracker/clientcontext`.
- [ ] **Step 5:** If `test/e2e/unbounded-rig` runs locally per its README, run it. Expected: traffic flows. Report if it can't run in the sandbox.
- [ ] **Step 6:** Commit, push, open the draft PR (`/write-tech` body), watch CI green. Report the pushed SHA — Task 6 pins it.

---

### Task 6: radiance and lantern bumps

**Files:**
- Modify: `~/w/radiance/jay-bu-client-info/go.mod`, `go.sum`
- Modify: lantern's Go module file(s) that require radiance (find with `rg -l getlantern/radiance --glob go.mod` in `~/w/lantern/jay-bu-client-info`)

**Interfaces:**
- Consumes: lantern-box pushed SHA (Task 5); radiance pushed SHA (this task)

- [ ] **Step 1:** In radiance, `go get github.com/getlantern/lantern-box@<Task 5 SHA>`, `go mod tidy`, `go build -o $TMPDIR/r ./... && go test ./vpn/...`. Expected: PASS with no code change (`vpn/tunnel.go` already uses `NewInjector`/`Install`). If code changes are needed, stop and report.
- [ ] **Step 2:** Commit, push, draft PR `bump lantern-box` (`/write-tech` body), watch CI.
- [ ] **Step 3:** In lantern, pin radiance at the Step 2 SHA, tidy, run the repo's documented Go build/test for that module. Commit, push, draft PR `bump radiance` (`/write-tech` body), watch CI.

---

### Release steps (owner, after review; not worker tasks)

1. Mark the semconv PR ready, merge.
2. Re-pin unbounded to semconv `main`, mark ready, merge; tag and run the usual egress version bump.
3. Re-pin lantern-box to the unbounded tag, mark ready, merge; same down radiance → lantern.
4. In staging, check that BU `proxy.io` in SigNoz carries `client.device_id`, the user's `geo.country.iso_code` and `broflake.donor_country`, and that `stats.throughput_daily` counts BU devices.
