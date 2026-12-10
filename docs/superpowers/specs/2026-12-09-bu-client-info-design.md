# Client info on Browsers Unbounded egress

Issue: https://github.com/getlantern/engineering/issues/4091

## Intent

We can't count how many censored users Browsers Unbounded serves. The egress emits `proxy.io` per WebSocket session with protocol, track, direction and the *volunteer's* country — no `client.device_id`. Every other proxy in the fleet reports the client's `ClientInfo` on `proxy.io`, which is what the per-device rollup (`stats.throughput_daily`'s HLL device sketch, lantern-cloud#3786) counts. The goal is for BU users to show up in that rollup and in existing dashboards exactly the way users of other proxies do, with no BU special case in queries.

## Goals

- The unbounded egress reports the same client attributes on `proxy.io` that lantern-box proxies do (`tracker/metrics/tracker.go`): `client.device_id`, `client.platform`, `client.is_pro`, `client.version`, and the user's country on `geo.country.iso_code`.
- The volunteer's country stays on `proxy.io`, on `broflake.donor_country` — the key BU's other volunteer metrics and the SigNoz "Unbounded" dashboard already use.
- The volunteer relaying the traffic never sees any client info.
- Old clients keep working against a new egress, and new clients keep working against an old egress, so the repos can ship in any order.

## Non-goals

- Counting users whose traffic leaves through a volunteer's direct exit. That traffic never reaches the egress, and counting it there would expose client info to the volunteer. Direct exits aren't carrying meaningful traffic yet, so BU device counts are a lower bound for now (see Follow-ups).
- Per-stream or per-destination attribution on the egress.
- Verifying the client's claims. Other proxies trust the client's `ClientInfo` too.
- Changing `proxy.activations` (it keeps the volunteer's country on `geo.country.iso_code`; an activation is a volunteer event, and grant indicator 2.5 reads it that way) or any other volunteer-side metric.
- Migrating other metrics' keys.

## Anti-goals

- Anything visible to the volunteer's widget.
- Any handshake change that makes an old egress drop new clients or a new egress drop old clients.
- unbounded importing lantern-box (lantern-box already imports unbounded; that's a module cycle).

## Constraints

- The consumer reaches the egress through the volunteer over WebSocket, then QUIC+TLS end-to-end to the egress, and inside that each dial is a SOCKS5 CONNECT on its own QUIC stream (`clientcore/socks5.go`). The SOCKS5 bytes are only visible to the egress.
- The egress serves streams with `armon/go-socks5`. Its `Server.authenticate` picks the **first method in the client's list** that it supports, and calls `Authenticator.Authenticate(reader, writer)` with the stream conn as `writer`. Setting `Config.Credentials` without `AuthMethods` makes it accept username/password *only*, which would reject every existing client.
- `proxy.io` is counted at the WebSocket packet layer (`errorlessWebSocketPacketConn`, `egress/websocket.go`), using attribute sets built once per WebSocket by `proxyIOSetsFor(donorCC)`. A consumer session (`consumerSessionID`, `connectionRecord` in `egress/quic.go`) can migrate across WebSockets/volunteers.
- `proxyio.go` says the attribute set is a load-bearing contract and additions need cardinality scrutiny. `client.device_id` makes BU `proxy.io` one series per session, the same as every other proxy already is; `broflake.donor_country` adds nothing on top of that.
- SOCKS5 username and password are each at most 255 bytes (RFC 1929).
- Other proxies geolocate the connection's source IP for `geo.country.iso_code` (`lookupClient` in lantern-box `tracker/metrics/tracker.go`). The BU egress only sees the volunteer's IP, so the user's country it can report is the one radiance sends (`settings.CountryCodeKey`, itself set from the config server's IP lookup).
- lantern-box's unbounded outbound tries a volunteer's direct exit (`dialExit`/`listenExit`) before the SOCKS5 dialer. Traffic that leaves that way never reaches the egress.
- getlantern/semconv's rules forbid hardcoded attribute keys. `broflake.donor_country` is currently a string constant in `egress/egresslib.go`.

## Who reads BU country today

Checked BigQuery (views, materialized views, 30 days of jobs), SigNoz (dashboards, alerts, saved views), lantern-cloud, and the grant indicators. Superset/Preset exports couldn't be read directly (connector auth failed); their BigQuery queries were seen in job history.

- **Nothing reads BU `proxy.io` by country relying on it meaning the volunteer.** BU-specific `proxy.io` readers (VISION 1.1.2 GB indicator, `unbounded.unbounded_usage`, the Unbounded dashboard's "Consumers - Proxied traffic") ignore country.
- **Volunteer-country readers use other metrics, unaffected:** `indicators.bbb_2_5` (grant indicator 2.5; Superset chart 188 and a Preset chart) reads `proxy.activations`; the Unbounded dashboard's producer panels read `broflake.donor_country` on `concurrent-websockets` and `ingress-bytes`.
- **Fleet-wide readers that assume user country and currently get BU rows with volunteer country — this change fixes them:** BigQuery `teleport.dev_client_usage_post_semconv`, `teleport.dash_client_usage_post_semconv`, `metrics.proxied_bytes_post_aug2026`, `stats.attribution`; SigNoz "By Country", "Country Health (Iran)", "Protocol Performance".
- **Side effect:** the active SigNoz alert "Bandwidth Week-over-Week Drop" (IR/CN, no service filter) will see a one-time rise when BU traffic from IR/CN users starts counting there.
- **The lantern-cloud rollup** (`throughput_select.sql.tftpl`) needs no change: it reads every `proxy.io` row with no protocol, track or service filter, groups by `geo_country_iso_code`, and sketches devices from `client_device_id`.

## Approaches

1. **ClientInfo in the SOCKS5 username/password handshake (picked).** The client offers username/password auth ahead of no-auth and sends the client info in the credentials. Negotiation is built into SOCKS5, so mixed versions degrade to no-auth in both directions; cost is ~100 bytes per stream at handshake.
2. **lantern-box's client-info frame before the SOCKS greeting.** Reuses the exact frame other proxies get, but an old egress would read it as a malformed greeting and drop the stream, forcing egress-first rollout, and the egress would need lantern-box's frame reader (module cycle).
3. **Once per session on a dedicated control stream.** Best fit for per-session `proxy.io`, but it's a new stream type the listener must route away from go-socks5, old egresses see it as a failed SOCKS stream, and it's the most new code for little gain over (1).

Picked (1) for its free compatibility in both directions. Full `ClientInfo` rather than only device and country was picked for parity with the other proxies; the extra cost is a small shared wire format.

For the user's country, Freddie (which already geolocates consumers server-side and sees the session ID in signaling) could sign {session ID, country} for the egress. Not picked for now: it needs every volunteer client, including slow-updating web widgets, to forward it, while radiance's country already comes from a server-side IP lookup. Kept as a follow-up.

## Design

### Wire format

- **Username:** the device ID.
- **Password:** JSON of `ClientInfo` exactly as lantern-box's `clientcontext` marshals it for its client-info frame (`json.Marshal(ClientInfo)`, untagged field names: `DeviceID`, `Platform`, `IsPro`, `CountryCode`, `Version`). Reusing the frame's JSON means lantern-box adds no new encoder.
- The egress takes all fields from the password JSON; the username is there so the stream is self-describing in debugging and so a device ID survives a password that fails to parse.
- If either field would exceed 255 bytes, the client sends no credentials and offers only no-auth for that dial.
- unbounded keeps its own small decode-only copy of the struct. A shared fixture (one JSON payload in `testdata`, copied into both repos) is asserted by a test in each: lantern-box marshals to it, unbounded decodes it. That catches drift without a shared module.

### getlantern/semconv

- Add `broflake.donor_country` as a custom key, spelled exactly as today so existing queries keep working, with a comment that it is the BU volunteer's country.

### unbounded `clientcore`

- `CreateSOCKS5Dialer` gains a way to receive credentials: a getter called per dial returning `(user, pass string)`; empty means none. Per dial rather than once, so a device ID or country that changes after start is picked up.
- With credentials, the greeting offers `[0x02, 0x00]` (user/pass first, since go-socks5 takes the first supported method in the client's order). Without, it offers `[0x00]` as today.
- Handle whichever method the server picks: `0x00` proceeds to CONNECT as today (old egress); `0x02` runs the RFC 1929 subnegotiation (`VER=0x01, ULEN, UNAME, PLEN, PASSWD`, then read `VER, STATUS`) before CONNECT.
- The existing `ctx` deadline handling in `socks5Handshake` covers the extra round trip.
- `clientcore` treats the credentials as opaque strings; it knows nothing about `ClientInfo`.

### unbounded `egress`

- **Auth methods:** `socks5.Config.AuthMethods` = no-auth plus a custom user/pass authenticator. Old clients keep no-auth; new clients get the custom one.
- **Stream → session link:** streams handed to go-socks5 carry a pointer to their consumer session's state (a stream conn type wrapping today's `common.QUICStreamNetConn`). The custom authenticator type-asserts its `writer` to that type to reach the session.
- **Authenticator behavior:** reads the subnegotiation, always replies success (a malformed or missing payload must never cost the user their connection), decodes the password, and sets the session's client info if it isn't set yet. First authenticated stream wins; later ones are ignored.
- **Session state:** client info lives on the consumer session (`connectionRecord` or equivalent), not the WebSocket, so it survives migration to another volunteer.
- **proxy.io attributes:** once a session is identified, every later byte of that session, on its current WebSocket and any it migrates to, is recorded with the client attributes. The per-WebSocket sets become swappable (e.g. an `atomic.Pointer[proxyIOSets]` on the conn) and are rebuilt from donor country plus client info. Bytes before identification (QUIC handshake, the first stream's greeting) stay on the unidentified set.
- **proxy.io attribute contract after this change:**
  - always: `proxy.protocol`, `proxy.track`, `network.io.direction`, `broflake.donor_country` (volunteer country, from semconv)
  - identified sessions only: `geo.country.iso_code` (the client's `CountryCode`), `client.device_id`, `client.platform`, `client.is_pro`, `client.version`
  - unidentified sessions (old clients, pre-identification bytes): no `geo.country.iso_code`. The volunteer's country no longer appears there.
- **Hardcoded key:** the egress's `attrDonorCountry` constant switches to the semconv key, everywhere it's used.
- **`proxy.activations`** is unchanged.

### lantern-box

- Bump unbounded.
- The unbounded outbound (`protocol/unbounded/outbound.go`, where it calls `CreateSOCKS5Dialer`) supplies the credential getter: device ID as username, `json.Marshal(ClientInfo)` as password.
- The `ClientInfo` source is the same `GetClientInfoFn` radiance already gives `clientcontext.NewInjector`, not a new option, so there's one source of truth.
- `Injector.Install` builds the credentials (device ID and `ClientInfo` JSON) and registers them in the sing-box context's service registry as `adapter.UnboundedCredentialsFn func() (user, pass string)`, a type in lantern-box's `adapter` package. The unbounded outbound reads that type and passes it to `CreateSOCKS5DialerWithCredentials`.
- `protocol/unbounded` must not import `tracker/clientcontext`: `clientcontext`'s tests import the root `lantern-box` package, which imports `protocol`, so that import is a cycle.
- The direct-exit path must never carry `ClientInfo`: the volunteer terminates that tunnel.
- Add the shared fixture test on the marshal side, in `tracker/clientcontext`.

### radiance

- Bump lantern-box. radiance `main` already uses `clientcontext.NewInjector(getInfo, ...)` + `Install(ctx)` (`vpn/tunnel.go`). If lantern-box sources the getter from that injector, no other change.

## Rollout

semconv first (unbounded needs the key). After that, any order: egress ships through unbounded's usual egress version bump; clients ship lantern-box → radiance → app release. Until a client is new and its egress is new, that session reports exactly as before except that `geo.country.iso_code` moves to `broflake.donor_country` once the egress ships.

## Verification

- `clientcore`: handshake tests against a server that picks `0x00` (old egress), one that picks `0x02`, oversized credentials falling back to no-auth, and ctx cancellation during the subnegotiation.
- `egress`: authenticator tests (valid, malformed, empty payloads all succeed), old-client no-auth still served, first-stream-wins, client info surviving migration (alongside `migration_test.go`), and `proxy.io` attribute sets before/after identification (assert the recorded attribute sets, not logs).
- Cross-repo: the shared fixture test in both repos.
- End to end: lantern-box's `test/e2e/unbounded-rig`, then in staging, BU `proxy.io` in SigNoz carries `client.device_id`, the user's `geo.country.iso_code` and `broflake.donor_country`, and `stats.throughput_daily` counts BU devices (`service_name` distinguishes BU there).

## Follow-ups (not in this change)

- **Freddie-signed country:** Freddie stamps a signed {consumer session ID, IP-derived country} onto the relayed ICE message; volunteers forward it in the WebSocket subprotocol; the egress verifies it and prefers it over the client's claim. Gives server-observed country like other proxies.
- **Direct-exit users:** if direct exits start carrying real traffic, count them at Freddie (it sees every match, including direct exits, by session ID; it would need the device ID sent to it to count users rather than sessions, and a label for sessions that became direct exits).

## Calls made without the owner (check these)

- Password carries the full `ClientInfo` JSON; username duplicates the device ID.
- Unidentified sessions carry no `geo.country.iso_code` rather than the volunteer's country.
- Malformed client info is accepted silently; the session just stays unidentified.
- Target current `main` in all repos.

## Left to the builder

- Exact Go types and names for the stream wrapper, session state and credential getter.
- How the session's current WebSocket learns its sets changed (swap on the conn at identification vs. read through the session per packet), within the "no per-packet `attribute.NewSet`" constraint in `proxyio.go`.
