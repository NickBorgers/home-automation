# Running Tests and the Test Cache

Read this when you debug the test cache or need direct `go test` commands. The short rules live in the root `AGENTS.md`.

## Running Tests

**Use cached Makefile targets for tests** - they skip redundant runs when code hasn't changed:

```bash
# PREFERRED: Uses test caching (skips if code unchanged since last pass)
make unit-tests           # Unit tests with caching
make integration-tests    # Integration tests with caching

# No caching (runs every time)
make test-no-cache        # All tests with race detection (no cache)

# Cache management (see "Troubleshooting Test Cache" below)
make cache-status                # Check cache state
make cache-clear                 # Force re-run next time
make cache-clear-unit            # Clear unit test cache only
make cache-clear-integration     # Clear integration test cache only
```

**How caching works:** The `.githooks/test-cache.sh` script tracks a content-based hash of the codebase. If nothing changed since the last successful test run, tests are skipped entirely. This saves significant time during development. The cache computes a content-based hash of the entire working tree (using `git rev-parse HEAD^{tree}` for clean trees, or `git stash create` for dirty trees). Any code change automatically invalidates the cache.

**Troubleshooting Test Cache:**

```bash
# Check cache status
.githooks/test-cache.sh --status

# Clear cache if tests seem stale
.githooks/test-cache.sh --clear       # Clear all caches
.githooks/test-cache.sh --clear-one unit-tests  # Clear unit test cache only

# Debug cache misses
DEBUG_CACHE=1 make unit-tests
# Shows why cache missed (hash mismatch, file changes, etc.)
```

**When to clear cache:**
- After `git pull` (especially if others changed tests or committed code)
- When test fixtures or mock data change (including outside the Go source tree)
- When debugging inconsistent test results
- Never needed for normal development (cache auto-invalidates on code changes)

**Direct commands (for one-off debugging):**
```bash
cd homeautomation-go
go test -race ./...                           # Run tests directly
go test -coverprofile=coverage.out ./...      # Coverage report
go test -v -race ./test/integration/...       # Integration only
```

**Test Status:** All 11 integration tests passing ✅
