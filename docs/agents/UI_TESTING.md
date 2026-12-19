# Testing UI Changes

Read this when you change the dashboard or other UI, or capture screenshots for a PR.


The Go application includes a dashboard at `/dashboard` for viewing shadow state. To test UI changes without requiring a real Home Assistant instance, use **DEV_MODE**.

## Quick Start: Local UI Testing

```bash
# Start the app with mock Home Assistant data
make dev-ui

# Dashboard available at: http://localhost:8080/dashboard
# API endpoint at:        http://localhost:8080/api/shadow
```

DEV_MODE starts a mock Home Assistant WebSocket server with realistic sample data for all plugins. Changes to HTML/CSS in `homeautomation-go/internal/api/templates/` require restarting `make dev-ui`.

## Capturing Screenshots with Playwright

Use Playwright to capture screenshots for PR documentation or visual regression testing.

**Quick Method (using Playwright skill if installed):**
```bash
make dev-ui
# Ask Codex to capture a screenshot with Playwright
# (any AI CLI — Claude Code, Codex, etc. — can drive this)
```

**Manual Method (requires Node.js):**

**1. Start the dev server:**
```bash
make dev-ui
```

**2. Install Playwright:**
```bash
npm install -D @playwright/test playwright
```

**3. Capture a screenshot (laptop resolution example):**
```bash
cat > /tmp/capture-dashboard.js << 'EOF'
const { chromium } = require('playwright');

(async () => {
  const browser = await chromium.launch();
  const page = await browser.newPage();

  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('http://localhost:8080/dashboard', { waitUntil: 'networkidle' });

  await page.screenshot({
    path: 'docs/screenshots/dashboard.png',
    fullPage: true
  });

  console.log('Screenshot saved to docs/screenshots/dashboard.png');
  await browser.close();
})();
EOF

node /tmp/capture-dashboard.js
```

**4. Responsive testing (multiple viewports):**
```bash
cat > /tmp/capture-responsive.js << 'EOF'
const { chromium } = require('playwright');

const viewports = [
  { name: 'desktop', width: 1920, height: 1080 },
  { name: 'laptop', width: 1280, height: 800 },
  { name: 'tablet', width: 768, height: 1024 },
  { name: 'mobile', width: 375, height: 667 }
];

(async () => {
  const browser = await chromium.launch();
  const page = await browser.newPage();

  for (const vp of viewports) {
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await page.goto('http://localhost:8080/dashboard', { waitUntil: 'networkidle' });
    await page.waitForTimeout(300);

    await page.screenshot({
      path: `docs/screenshots/dashboard-${vp.name}.png`,
      fullPage: true
    });

    console.log(`Captured ${vp.name} (${vp.width}x${vp.height})`);
  }

  await browser.close();
})();
EOF

node /tmp/capture-responsive.js
```

## Dashboard UI Details

**Location:** `homeautomation-go/internal/api/templates/dashboard.html`

**Key features:**
- Responsive grid: 2 columns on laptop+, 1 column on mobile (< 640px)
- Auto-refresh: Polls `/api/shadow` every 30 seconds
- Collapsible plugin cards with inputs/outputs/metadata sections
- Stale data indicators (warning at 5 min, error at 15 min)

**Sample data (DEV_MODE):** Configured in `homeautomation-go/internal/devserver/devserver.go`

## Adding Screenshots to PRs

When making UI changes, capture and commit screenshots:

```bash
# 1. Start dev server and capture
make dev-ui &
sleep 3
# (run playwright script)

# 2. Commit the screenshot
git add docs/screenshots/your-screenshot.png
git commit -m "docs: Add screenshot of [feature]"

# 3. Reference in PR comment with raw GitHub URL
# ![Description](https://raw.githubusercontent.com/OWNER/REPO/BRANCH/docs/screenshots/your-screenshot.png)
```

