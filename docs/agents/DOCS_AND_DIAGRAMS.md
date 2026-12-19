# Documentation and Diagram Maintenance

Read this when you change plugin code, state variables or flows, or edit a Mermaid diagram.

## Documentation Maintenance

Update docs when making changes:
- New plugin → Update `docs/human/VISUAL_ARCHITECTURE.md`, `docs/architecture/ARCHITECTURE.md`, consider adding flow doc to `docs/flows/`
- New state variable → Update `docs/reference/migration_mapping.md`, `docs/human/VISUAL_ARCHITECTURE.md`
- Plugin logic change → Update relevant flow doc in `docs/flows/` (e.g., `DAY_PHASE_MODES.md`)
- Concurrency fix → Update `docs/reference/CONCURRENCY_LESSONS.md`

Validate Mermaid diagrams: `make validate-mermaid`

## Diagram Maintenance Protocol

**Mermaid diagrams in `docs/human/VISUAL_ARCHITECTURE.md` and `docs/flows/` must stay synchronized with code.**

A Claude Code hook (`.claude/hooks/check-diagrams.sh`) reminds you when plugin code changes or diagram files are edited. The hook is optimized to minimize context window usage:
- Shows full reminder only once per plugin per session
- Subsequent edits to the same plugin produce no output
- Reminds to run validation manually (doesn't auto-run `make validate-mermaid`)

**When to update diagrams:**

| Code Change | Diagram Section to Update |
|-------------|---------------------------|
| New plugin added | System Architecture, Plugin System Architecture |
| Plugin removed | System Architecture, Plugin System Architecture |
| New `Subscribe()` call | State Variable Dependency Graph |
| State variable added/removed | State Variable Dependency Graph |
| Plugin logic changed | Relevant logic flow diagram (Music, Lighting, Energy, etc.) or `docs/flows/` |
| Day phase/schedule changes | `docs/flows/DAY_PHASE_MODES.md` |

**Diagram update checklist:**
1. Identify affected diagrams using the table above
2. Update the Mermaid source in `docs/human/VISUAL_ARCHITECTURE.md` or relevant `docs/flows/*.md` file
3. Run `make validate-mermaid` to check syntax
4. Preview rendering (GitHub renders Mermaid natively, or use [Mermaid Live](https://mermaid.live/))
5. Commit diagram updates **in the same PR** as code changes

**Key diagram sections:**
- **System Architecture** - High-level component overview
- **Plugin System Architecture** - Plugin dependencies and data flow
- **State Variable Dependency Graph** - Which plugins read/write which variables
- **Individual Logic Flows** - Decision trees for Music, Lighting, Energy, etc.
- **Automation Flows** (`docs/flows/`) - Detailed behavior documentation with Mermaid diagrams

