# Production Debugging

Read this when you debug production behavior, query Loki or InfluxDB, or verify the deployed version.


**Dashboard (view current state):** https://home-automation.featherback-mermaid.ts.net/

**SoCo-CLI HTTP API (Sonos speaker control):** https://soco-cli.featherback-mermaid.ts.net/

**View logs via Loki:** https://loki.featherback-mermaid.ts.net/

**Sensor history via InfluxDB:** https://influxdb.featherback-mermaid.ts.net/ (see "Sensor History (InfluxDB)" below)

Logs are centralized in Loki. It needs tailnet access and no token. Use the helper, which prints lines oldest-first as `<UTC time> <line>`:

```bash
scripts/loki-query.sh '<LogQL>' [since] [limit]     # since defaults to 1h, limit to 500
```

**Log streams** (select with the `service` label):
| Selector | Description |
|----------|-------------|
| `{service="home-automation"}` | Home automation Go application logs (JSON) |
| `{service="home-assistant"}` | Home Assistant entity state changes (excludes `sensor.*` entities - too noisy) |
| `{service="soco-cli"}` | SoCo-CLI HTTP API server logs (Tidal playback via Sonos) |
| `{service="ci-runner"}` | Self-hosted GitHub Actions runner logs |

**Version Verification (first debugging step):**

When debugging production issues, first confirm the running code matches what you expect:

```bash
scripts/loki-query.sh '{service="home-automation"} |= "Home Automation starting"' 24h
```

Example output:
```json
{"level":"info","ts":"2026-01-01T12:00:00.000Z","msg":"Home Automation starting","commit":"0123abcd...","branch":"main","build_time":"2026-01-01T00:00:00Z","dirty":"false"}
```

- **`commit`**: Compare against `git log` in this repo to verify the deployed version
- **`branch`**: Should be `main` in production
- **`build_time`**: When the binary was compiled
- **`dirty`**: If `true`, the binary was built from a working tree with uncommitted changes — the `commit` hash alone won't fully represent what's running

**Example queries:**
```bash
scripts/loki-query.sh '{service="home-automation"}' 1h                              # app logs
scripts/loki-query.sh '{service="home-assistant"}' 5m                               # HA state changes
scripts/loki-query.sh '{service="soco-cli"}' 30m                                    # SoCo-CLI logs
scripts/loki-query.sh '{service=~"home-automation|home-assistant"} |= "Example"' 2h # both sources
scripts/loki-query.sh '{service="home-automation"} | json | level="error"' 1h       # errors only
scripts/loki-query.sh '{service="home-automation"} | json | correlation_id="..."' 1h # one event chain
```

LogQL basics: `|=` contains, `!=` excludes, `|~` regex (`(?i)` for case-insensitive), `| json | field="value"` filters on a parsed JSON field. Add `| json | level=~"warn|error"` to see problems.

**Gotchas:**
- The leading time is when Loki ingested the line and can trail the app's `ts` by a few seconds. Order events by `ts` inside the line.
- If more than `limit` lines match, the helper keeps the newest `limit` and drops older ones. Raise `limit` or narrow `since` to see more.
- Retention is finite. Query soon after an incident.
- Under the hood this is `GET /loki/api/v1/query_range`; `LOKI_URL` overrides the server for the helper.
- CI agent jobs reach Loki and InfluxDB at the same default URLs as a developer. Leave `LOKI_URL` and `INFLUX_URL` unset there.

**Example output (home-automation):** Structured JSON logs from the Go application
```json
{"level":"info","ts":"2026-01-01T12:02:00.000Z","logger":"energy","msg":"Starting calibration cycle","device_count":3}
{"level":"info","ts":"2026-01-01T12:01:00.000Z","logger":"energy","msg":"Calibration cycle complete"}
{"level":"info","ts":"2026-01-01T12:00:00.000Z","logger":"energy","msg":"Determined battery energy level","percentage":83,"level":"green"}
```

**Example output (home-assistant):** Entity state changes from Home Assistant (excludes `sensor.*`)
```
2026-01-01T12:00:05Z light.example_room: on -> off
2026-01-01T12:00:40Z light.example_room_ceiling: off -> on
2026-01-01T12:05:00Z input_text.example_phase: phase_a -> phase_b
```

**Example output (soco-cli):** SoCo-CLI HTTP API server logs
```
2026-01-01T12:00:00Z SoCo-CLI: Starting SoCo-CLI HTTP API Server v0.4.82
2026-01-01T12:00:00Z SoCo-CLI: Macro: Attempting to (re)load macros from '/macros.txt'
```

## Sensor History (InfluxDB)

Loki's `home-assistant` stream leaves out `sensor.*` entities. InfluxDB keeps their history: temperature,
humidity, power, battery and similar numeric values. It needs tailnet access and no token, and it only
reads. Use the helper, which sends a Flux query and prints CSV:

```bash
scripts/influx-query.sh '<Flux>'
```

**Buckets:** `homeassistant` keeps full detail for 1 year. `homeassistant_longterm` keeps a downsampled
copy forever; use it for older data.

**Layout:** `entity_id` has no domain prefix (`example_humidity`, not `sensor.example_humidity`). `domain`
holds the domain (`sensor`, `binary_sensor`). `_measurement` is the unit (`%`, `°F`), not the sensor type.
`_field` is `value` for numbers.

**Example query:**
```bash
scripts/influx-query.sh 'from(bucket: "homeassistant")
  |> range(start: 2026-01-01T12:00:00Z, stop: 2026-01-01T13:00:00Z)
  |> filter(fn: (r) => r.entity_id == "example_humidity" and r._field == "value")'
```

**Gotchas:**
- Always give `range()` and a narrow `filter()`. The proxy stops a query after 60 seconds and returns 502.
  A `distinct()` over a whole bucket also returns 502; narrow it with `domain` or a short range first.
- `limit(n:)` counts per table. Add `|> group() |> limit(n: N)` to cap the whole result.
- Only numeric values are stored for sure. Check before you rely on text states.
- `INFLUX_URL` and `INFLUX_ORG` override the server and organization for the helper.

