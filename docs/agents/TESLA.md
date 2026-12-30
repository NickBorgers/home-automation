# Testing Tesla Fleet API Changes

Read this when you change the Tesla plugin or the Fleet API client, or debug the Tesla integration.


The Tesla plugin (`homeautomation-go/internal/plugins/tesla/`) and the Fleet API client (`homeautomation-go/internal/tesla/`) talk to Tesla directly. The only Home Assistant involvement is that the plugin publishes Powerwall live-status sensors through the Home Assistant REST API (see "Powerwall" below).

**Every Fleet API request costs money.** Tesla bills per request against a small monthly credit. Prefer the shadow state endpoint, which is free, over anything that reaches Tesla.

## Read-only checks (free)

The shadow state endpoint reports what the last poll found. It does not call Tesla.

```bash
curl -s https://home-automation.featherback-mermaid.ts.net/api/shadow/tesla | jq
```

Fields worth knowing:

| Field | Meaning |
|-------|---------|
| `configured` | Credentials were found in the environment |
| `authorized` | Someone completed the browser authorization |
| `vehicleState` | Tesla's own word: `online`, `asleep`, or `offline` |
| `requestCount` | Fleet API requests this process has spent |
| `commandCount` | Commands this process has attempted |
| `lastError` | Most recent failure, empty when healthy |

`configured: true` with `authorized: false` is the usual reason the integration looks dead. It means nobody has run the login flow since the token file was lost.

## Authorizing

Tesla rejects a redirect host that does not resolve in public DNS, so a tailnet hostname does not work. Reach the callback through an SSH tunnel:

```bash
ssh -L 8081:localhost:8081 dockergeneric
```

Then open `http://localhost:8081/api/tesla/login` in a browser and sign in. The callback writes the tokens to `TESLA_TOKEN_STORE` and answers with a plain-text confirmation.

Tesla rotates the refresh token on every refresh. If the token file is lost, this flow has to be repeated.

A token carries the scopes that were requested when it was issued, and those never change afterwards. A deployment authorized before Powerwall support was added holds a token without `energy_cmds`, so the reserve endpoint fails until this flow is run again.

## Powerwall

Setting the backup reserve is the one Powerwall operation with no local path. The gateway API on the house LAN only reads, so the command goes through Tesla's cloud.

**No endpoint changes the reserve.** `Manager.SetBackupReserve` is a capability, like the vehicle `Commander`, and nothing reaches it over HTTP. This system decides its own behavior, so the reserve is for an automation to set. `READ_ONLY=true` refuses the change and logs what it would have sent.

One endpoint exists, and it only reads. It costs a billed request, so call it when you need a site id, not on a timer.

```bash
curl -s http://localhost:8081/api/tesla/energy/sites | jq
```

A property can have several systems, so a caller of the reserve capability names one per call.

**Live status.** The plugin reads each site's power flows from local pypowerwall proxies or the Tesla Fleet API and publishes them to Home
Assistant through its REST API (`POST /api/states`). Home Assistant records them in its history and in InfluxDB like
any other sensor. The `tesla_fleet` prefix keeps them apart from entities a Powerwall integration would create:

| Entity | Unit | Sign |
|--------|------|------|
| `sensor.tesla_fleet_powerwall_solar_power` | W | |
| `sensor.tesla_fleet_powerwall_home_power` | W | |
| `sensor.tesla_fleet_powerwall_battery_power` | W | Positive while discharging |
| `sensor.tesla_fleet_powerwall_grid_power` | W | Positive while importing |
| `sensor.tesla_fleet_powerwall_charge` | % | |

- With Fleet live status, each read is one billed request per site. `TESLA_ENERGY_POLL_MINUTES` sets the interval (default 15, `0` turns it
  off).
- For Fleet live status, the plugin looks the sites up once at start and reads every battery site. With none, it reads nothing and looks
  again after 24 hours. `TESLA_ENERGY_SITE_ID` takes one site id or a comma-separated list, and skips the lookup.
- With several sites, the entities above show the whole property: power values are summed, and charge is total remaining energy divided
  by total capacity. If any site omits remaining energy or lacks positive capacity, charge is the arithmetic mean
  of the reported site percentages. Each site also gets the same five entities, named from its Tesla site name the way Home Assistant
  names entities. For example, a site named "Garage - East" (a made-up name) gets
  `sensor.tesla_fleet_powerwall_garage_east_solar_power`. On the Fleet path, configured sites and sites without a usable name use
  `site_<id>`. Colliding names get a site ID suffix. If any site's read fails, nothing is published, because a partial sum would be wrong.
- A failed read publishes no number, so a zero never enters history. A reading that is missing a value, or that Tesla
  dated more than 30 minutes ago, counts as a failed read. After three failed reads in a row, including while the
  account is not authorized, the sensors become `unavailable`. They return at the next good read.
- Per-site sensors carry their own `last_reading` timestamp when supplied. Aggregate sensors use the oldest
  parseable reading timestamp when combining sites.
- The charge entities omit `device_class` because low Powerwall charge is normal operation.
  These entities belong to no device, so the `monitoring_ignore` label cannot exclude them.
  Sensor health skips Fleet Powerwall charge at discovery, including when Home Assistant still holds
  the previous battery class after an app-only restart.
- Home Assistant does not keep these entities across its own restart. They come back at the next read.
- Each read also sets `isGridAvailable` from the sites' grid states. One site without the grid is an outage. Load shedding
  depends on it: see [ENERGY_MANAGEMENT.md](../flows/ENERGY_MANAGEMENT.md#grid-availability).
- `READ_ONLY=true` suppresses Powerwall sensor writes. It still publishes the computed `input_boolean.grid_available`
  helper. Shadow state still shows the values under `powerwall`.

### Local pypowerwall live status

Set `POWERWALL_PROXY_URLS` to comma-separated base URLs with one entry per Powerwall system.
The plugin polls them every 60 seconds by default. Set `POWERWALL_PROXY_POLL_SECONDS` to a whole number
of seconds, at least 10. Local mode ignores `TESLA_ENERGY_POLL_MINUTES` and `TESLA_ENERGY_SITE_ID`.
It needs no Fleet credentials for live status. Vehicle polling, reserve site lookup and reserve changes
continue to use the Fleet API when configured.

Each local poll uses unauthenticated GET requests for power flows, scaled charge, capacity and grid status.
It uses the gateway's communication timestamp for staleness and weighted charge on the same scale as the Tesla app.
Each request has a 10-second timeout and the entire read has a 60-second deadline. Connection failures, invalid
JSON, missing required values and stale timestamps all count as failed reads. A single site failure suppresses
the whole update, except that another site can still report a grid outage. After three consecutive failures the Powerwall entities become `unavailable`,
including retained per-site entities whose proxies cannot report their names after an app restart.

The plugin caches each proxy's first usable site name and retries missing names on later polls. With multiple
systems, an unnamed proxy contributes to the aggregate and gets per-site entities once it has a usable name.
Duplicate names or names with the same entity slug are startup errors. A collision first discovered
after startup counts as a failed poll. The existing entity IDs, units and
statistics carry over when the Fleet entities use the same site names.

### Local Powerwall detail

Each proxy has its own GET worker for `/vitals`. The power and charge poll does not wait for it.
`POWERWALL_DETAIL_POLL_SECONDS` defaults to 10 seconds. It accepts whole numbers from 5 to 39 seconds.
The limit leaves time for a slow read and a fast read before the 60-second freshness window closes.
Set it to `0` to stop fast reads. Retained fast readings still expire.
The worker still reads alerts and temperatures at the core poll interval.
Without proxy URLs, the plugin does not read or publish local detail.

For one site, add the suffix below to `sensor.tesla_fleet_powerwall_`.
For multiple sites, add the site slug and an underscore before the suffix.
Only grid status and energy counters also have whole-property entities.
An energy total needs that counter from every site in the same poll.

| Fast suffixes | Unit | Device class | Meaning |
|---|---|---|---|
| `grid_voltage_l1`, `grid_voltage_l2` | V | `voltage` | Grid side of the backup switch |
| `home_voltage_l1`, `home_voltage_l2` | V | `voltage` | Home side of the backup switch |
| `meter_voltage_l1`, `meter_voltage_l2` | V | `voltage` | Meter voltage. On a Powerwall 3 it can be leg to ground. |
| `inverter_voltage_l1`, `inverter_voltage_l2`, `inverter_voltage` | V | `voltage` | Leader inverter leg and output voltages |
| `grid_frequency`, `home_frequency`, `inverter_frequency` | Hz | `frequency` | Grid, home and leader inverter frequencies |
| `meter_current_l1`, `meter_current_l2` | A | `current` | Current magnitude per leg |
| `meter_real_power_l1`, `meter_real_power_l2` | W | `power` | Signed real power per leg |
| `meter_reactive_power_l1`, `meter_reactive_power_l2` | var | `reactive_power` | Signed reactive power per leg |
| `grid_state`, `grid_connection`, `inverter_state` | — | — | State text without the proxy prefix |
| `string_<x>_voltage`, `string_<x>_current`, `string_<x>_power` | V, A, W | `voltage`, `current`, `power` | Leader string readings for `a` to `f` |
| `string_<x>_state`, `string_<x>_connected` | — | — | State text without `Pv_` and the proxy's `true` or `false` flag |

| Slow suffixes | Unit | Device class | Meaning |
|---|---|---|---|
| `grid_status` | — | — | The total uses the first non-`Active` status. |
| `alerts` | — | — | Count of distinct alerts. The `alerts` attribute lists the sorted names. |
| `ambient_temperature`, `heatsink_temperature` | °C | `temperature` | Leader inverter temperatures |
| `pack_temperature_min`, `pack_temperature_max` | °C | `temperature` | Leader pack temperatures |
| `grid_energy_imported`, `grid_energy_exported` | kWh | `energy` | Cumulative grid import and export |
| `solar_energy`, `home_energy` | kWh | `energy` | Cumulative production and consumption |
| `battery_energy_discharged`, `battery_energy_charged` | kWh | `energy` | Cumulative battery discharge and charge |

Slow sensors follow the core poll interval, which defaults to 60 seconds.
Sensor health skips leader inverter heatsink readings when it discovers sensors for temperature lockup alerts.
Home Assistant still receives these readings. They have no device on which to set `monitoring_ignore`.
Use the device label as usual for sensors that belong to a device.
Fast sensors omit `last_reading` so an unchanged value does not add history.
Measurements use `state_class: measurement`. Voltage and current use two decimals. Frequency uses three.
Real and reactive power use whole units. State text and alert counts have no unit or state class.
The plugin publishes energy only when the meter section identifies it as gateway data.
It converts Wh to kWh with three decimals and sets `state_class: total_increasing`.
The plugin skips drops under 1 kWh in `home_energy`. It treats drops of 1 kWh or more as resets.

A missing or null value does not publish zero. If a string's state is absent, null or `Unknown`, the plugin skips the whole string.
When the state is known, the proxy can send zero for an absent signal. The plugin cannot tell that zero from a measured zero.
An unused input can report active and connected. Neither flag shows that an input is in use.
Parallel strings stay separate. Check production in daylight on inputs you expect to produce.
The string entities cover only the leader. Their powers need not add up to `solar_power`, which can include followers.
A failed follower string does not appear in these entities.

Fast readings become `unavailable` after 60 seconds without a good value. Slow readings check that age after a missed sample.
The proxy can replay its last good response for 30 seconds. A lost gateway can take about 90 seconds to show as unavailable.
The plugin does not treat the proxy's reply timestamp as the gateway's measurement time.
It logs changes in grid status, grid state, grid connection, inverter state and alert names with the latest leg voltages.

The default fast poll samples about every 7 to 10 seconds. It can miss a sag shorter than one interval.
The proxy reports no minimum, maximum or waveform. A flat chart does not prove that the voltage never sagged.
`READ_ONLY=true` suppresses Powerwall sensor writes. Local polls can still write the computed grid helper.

### Simulator

From `homeautomation-go/`, run this example with two made-up site names.

```bash
go run ./cmd/powerwall-sim -site "Garage - East=:18675" -site "Garage - West=:18676"
export POWERWALL_PROXY_URLS=http://localhost:18675,http://localhost:18676
```

Start the plugin with that environment. Add `-curve` to vary solar power, string production and charge through the day.
Tests use the same simulator in-process. To change the fault for a running site, send JSON to its simulator port.

```bash
curl -X POST http://localhost:18676/_sim/fault -H 'Content-Type: application/json' \
  -d '{"fault":"gateway_lost"}'
```

Use `stale`, `missing_value`, `slow` or `gateway_lost` to test a failed read and `clear` to recover.
Use `grid_down` to test a grid outage.
Use `grid_sag` to lower both leg voltages without disconnecting from the grid.
Use `string_open` to set one string's voltage, current and power to zero without changing the others.
These faults simulate symptoms. They do not identify the cause of a real incident.
The `refused` fault closes the site's listener. Restart the simulator to reopen that port.
From the repository root, run `scripts/powerwall-contract-check.sh <base-url>` on a machine that can reach a
real proxy to compare response keys against the sample fixtures. The samples are trimmed, so extra keys are expected.
The script shows only device types in `/vitals` paths. It does not show device identifiers or values.

## Checking the logs

```bash
scripts/loki-query.sh '{service="home-automation"} | json | logger="tesla"' 1h
```

## Local testing

The unit tests cover the whole client against a fake Tesla, so no credentials are needed:

```bash
make unit-tests
make integration-tests
```

With both `TESLA_CLIENT_ID` and `POWERWALL_PROXY_URLS` unset the plugin stays idle.

## Key implementation details

- **Poll shape:** Each cycle reads the vehicle list first, which is one request and reports the sleep state. `vehicle_data` follows only when the car is already online. The plugin wakes a sleeping car (never an `offline` one) only for a stated reason: no online read since start, a plugged-in car that must charge, or a battery below 50% with no sighting plugged in at home. It wakes at most 3 times per 24 hours. See `docs/flows/TESLA_ENERGY_CHARGING.md`. Waking is billed separately.
- **Retries:** One retry, 500ms apart. On the Fleet API path only transport failures are retried, because a response Tesla already sent has already been billed. The token endpoint is not billed, so a 5xx there is retried too; a 4xx is not.
- **Token storage:** Written atomically at mode 0600 — temp file, chmod, rename. A process that dies mid-write leaves the previous tokens intact.
- **Command signing:** Cars built since 2021 reject unsigned commands. The EC key is loaded once and cached. The car must also have the virtual key paired, which is a one-time step in the Tesla phone app.
- **Energy-level charging:** The plugin starts, stops, and throttles charging to follow `currentEnergyLevel` while the car is plugged in at home. It is always on when the home location is configured. Its wakes (see "Poll shape") serve this behavior and are its only other autonomous action. A charge limit above 80%, or starting charging after the plugin stopped it, overrides it until the car is unplugged. Logic is in `internal/plugins/tesla/charging.go`; behavior is in `docs/flows/TESLA_ENERGY_CHARGING.md`. Check `energyCharging.decision` in shadow state to see why it did or did not act.
- **Otherwise read-only:** Apart from energy-level charging, the plugin issues no commands on its own. Its only
  writes to Home Assistant are the `sensor.tesla_fleet_powerwall_*` entities and `input_boolean.grid_available`. `Commander` and the reserve capability are only reachable by callers acting on a person's request. `READ_ONLY=true` blocks every command, including energy-level charging, and logs what it would have sent.
- **Energy vs vehicle commands:** Energy commands need no signing and no virtual key. They are plain authenticated REST, and only need a token carrying `energy_cmds`.
