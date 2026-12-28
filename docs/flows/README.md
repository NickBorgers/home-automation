# Automation Flows

This directory contains the current user-visible behavior of the home automation system, primarily using Mermaid
diagrams. Start with the relevant flow when determining what an automation should do. For command paths and evidence
authority, see [Current Behavior and Authority](../CURRENT_BEHAVIOR.md).

## Purpose

These documents provide visual understanding of the current Go implementation through:

- **Mermaid diagrams** showing decision trees, state transitions, and data flows
- **Mapping tables** connecting inputs to outputs
- **Sequence diagrams** showing temporal behavior

## Documents

### Core Flows

| Document | Plugin | Description |
|----------|--------|-------------|
| [STATE_TRACKING.md](./STATE_TRACKING.md) | statetracking | Derived presence/sleep states, arrival announcements |
| [MUSIC_PLAYBACK.md](./MUSIC_PLAYBACK.md) | music | Whole-home audio based on day phase and presence |
| [LIGHTING_CONTROL.md](./LIGHTING_CONTROL.md) | lighting | Scene automation based on day phase and sleep |
| [LUX_LIGHTING.md](./LUX_LIGHTING.md) | lighting | Lux-target ceiling cans and manual hold (Living active) |
| [TV_BRIGHTNESS.md](./TV_BRIGHTNESS.md) | tv | TV picture and Hue Sync box brightness follow the Living target lux |
| [TV_AUDIO_OUTPUT.md](./TV_AUDIO_OUTPUT.md) | tv | Bravia audio-system selection at the start of TV playback |
| [SLEEP_HYGIENE.md](./SLEEP_HYGIENE.md) | sleephygiene | Wake-up sequences, bedtime reminders |
| [SECURITY.md](./SECURITY.md) | security | Lockdown, garage, doorbell notifications |
| [ENERGY_MANAGEMENT.md](./ENERGY_MANAGEMENT.md) | energy | Battery/solar monitoring, indicator lights |
| [LOAD_SHEDDING.md](./LOAD_SHEDDING.md) | loadshedding | HVAC control based on energy levels |
| [TESLA_ENERGY_CHARGING.md](./TESLA_ENERGY_CHARGING.md) | tesla | Car charging based on energy levels |
| [PICO_BUTTONS.md](./PICO_BUTTONS.md) | picos | Lutron Pico buttons step pantry and kitchen lights |
| [EARLY_WAKE.md](./EARLY_WAKE.md) | earlywake | Common areas wake while a bedroom sleeps |
| [SLEEP_AND_GUESTS.md](./SLEEP_AND_GUESTS.md) | state, picos, earlywake, music | When the house sleeps, guests, night walk, Soundbar |
| [VACUUM.md](./VACUUM.md) | vacuum | Dirty-room scheduler: who would hear the robot, small batches that fit the battery, what stops a run |

### Reference

| Document | Description |
|----------|-------------|
| [DAY_PHASE_MODES.md](./DAY_PHASE_MODES.md) | Day phase calculation, schedules, and mode relationships |

## When to Update

Update these documents when:

1. **Plugin logic changes** - Any modification to decision-making in plugins
2. **New state variables** - Adding or removing state variables that affect flows
3. **New plugins** - Adding new plugins that have user-visible behavior
4. **Configuration changes** - Modifying how configs affect behavior

## Validation

All Mermaid diagrams in this directory are validated:

1. **Syntax validation**: `make validate-mermaid` checks diagram syntax
2. **GitHub rendering**: The Claude docs-review pipeline uses Playwright to verify diagrams render correctly on GitHub

## Creating New Flow Documents

When documenting a new automation flow:

1. Start with a high-level overview diagram
2. Break down complex logic into focused sub-diagrams
3. Include mapping tables for quick reference
4. Reference the relevant plugin source files
5. Run `make validate-mermaid` before committing

## Related Documentation

- [VISUAL_ARCHITECTURE.md](../human/VISUAL_ARCHITECTURE.md) - System-wide architecture diagrams
- [ARCHITECTURE.md](../architecture/ARCHITECTURE.md) - Technical architecture details
- [PLUGIN_SYSTEM.md](../reference/PLUGIN_SYSTEM.md) - Plugin interfaces and lifecycle
