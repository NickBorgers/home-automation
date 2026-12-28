package tesla

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	teslaapi "homeautomation/internal/tesla"

	"go.uber.org/zap"
)

const (
	proxyAggregates = "/aggregates"
	proxyCharge     = "/api/system_status/soe"
	proxyCapacity   = "/api/system_status"
	proxyGrid       = "/api/system_status/grid_status"
	proxyName       = "/api/site_info/site_name"
)

// Core polls use powerwallMu. Detail polls only need namesMu for a site name
// snapshot; proxy URLs, intervals and the HTTP client are immutable.
type proxyPowerwall struct {
	urls           []string
	sites          []teslaapi.EnergySite
	interval       time.Duration
	client         *http.Client
	detailInterval time.Duration
	namesMu        sync.RWMutex
}

func proxyPowerwallFromEnv(logger *zap.Logger) (*proxyPowerwall, error) {
	raw := strings.TrimSpace(os.Getenv("POWERWALL_PROXY_URLS"))
	if raw == "" {
		return nil, nil
	}
	p := &proxyPowerwall{
		interval:       time.Minute,
		detailInterval: 10 * time.Second,
		client: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if raw := strings.TrimSpace(os.Getenv("POWERWALL_PROXY_POLL_SECONDS")); raw != "" {
		seconds, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || seconds < 10 || seconds > (1<<63-1)/int64(time.Second) {
			return nil, fmt.Errorf("POWERWALL_PROXY_POLL_SECONDS must be a whole number of seconds of at least 10")
		}
		p.interval = time.Duration(seconds) * time.Second
	}
	if raw := strings.TrimSpace(os.Getenv("POWERWALL_DETAIL_POLL_SECONDS")); raw != "" {
		seconds, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || (seconds != 0 && seconds < 5) || seconds > (1<<63-1)/int64(time.Second) {
			logger.Warn("Invalid POWERWALL_DETAIL_POLL_SECONDS; using the default fast detail interval",
				zap.Duration("detailPollInterval", p.detailInterval))
		} else {
			p.detailInterval = time.Duration(seconds) * time.Second
		}
	}
	for i, part := range strings.Split(raw, ",") {
		base, err := url.Parse(strings.TrimSpace(part))
		if err != nil || (base.Scheme != "http" && base.Scheme != "https") ||
			base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
			return nil, fmt.Errorf("POWERWALL_PROXY_URLS entry %d must be an HTTP(S) base URL without credentials", i+1)
		}
		p.urls = append(p.urls, strings.TrimRight(base.String(), "/"))
		p.sites = append(p.sites, teslaapi.EnergySite{ID: int64(i + 1), ResourceType: "battery"})
	}
	return p, nil
}

func (p *proxyPowerwall) lookupNames(ctx context.Context, logger *zap.Logger) (changed bool, err error) {
	for i := range p.sites {
		site := &p.sites[i]
		if site.Name != "" {
			continue
		}
		var name struct {
			Name string `json:"site_name"`
		}
		if err := p.get(ctx, site.ID, proxyName, &name); err != nil {
			logger.Debug("Powerwall proxy site name lookup failed", zap.Int("proxy", i+1), zap.Error(err))
			continue
		}
		name.Name = strings.TrimSpace(name.Name)
		// A normalized name cannot include a minus sign.
		const fallbackID = -1
		slug := entitySlug(name.Name, fallbackID)
		if slug == "site_-1" {
			continue
		}
		conflict := false
		for j, other := range p.sites {
			if other.Name != "" && entitySlug(other.Name, fallbackID) == slug {
				err = fmt.Errorf("local Powerwall proxies %s and %s report colliding site names", p.urls[j], p.urls[i])
				conflict = true
				break
			}
		}
		if !conflict {
			p.namesMu.Lock()
			site.Name = name.Name
			p.namesMu.Unlock()
			changed = true
		}
	}
	return changed, err
}

func (p *proxyPowerwall) get(ctx context.Context, siteID int64, path string, value any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.urls[siteID-1]+path, nil)
	if err != nil {
		return fmt.Errorf("create proxy request for %s: %w", path, err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("read proxy %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("read proxy %s: HTTP %d", path, resp.StatusCode)
	}
	const maxBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("read proxy %s: %w", path, err)
	}
	if len(body) > maxBody {
		return fmt.Errorf("read proxy %s: oversized response", path)
	}
	// Decode only contract fields and never include a body or decode error in logs.
	if err := json.Unmarshal(body, &value); err != nil || value == nil {
		return fmt.Errorf("read proxy %s: expected a JSON object", path)
	}
	return nil
}

type proxyMeter struct {
	Power     *float64 `json:"instant_power"`
	Timestamp string   `json:"last_communication_time"`
}

// LiveStatus reads the four live-status endpoints for one proxy.
func (p *proxyPowerwall) LiveStatus(ctx context.Context, siteID int64) (*teslaapi.SiteLiveStatus, error) {
	var meters struct {
		Site    proxyMeter `json:"site"`
		Battery proxyMeter `json:"battery"`
		Load    proxyMeter `json:"load"`
		Solar   proxyMeter `json:"solar"`
	}
	var charge struct {
		Percentage *float64 `json:"percentage"`
	}
	var capacity struct {
		Wh *float64 `json:"nominal_full_pack_energy"`
	}
	if err := p.get(ctx, siteID, proxyAggregates, &meters); err != nil {
		return nil, err
	}
	if meters.Site.Power == nil || meters.Battery.Power == nil || meters.Load.Power == nil || meters.Solar.Power == nil {
		return nil, fmt.Errorf("read proxy %s: missing meter power", proxyAggregates)
	}
	if _, err := time.Parse(time.RFC3339, meters.Site.Timestamp); err != nil {
		return nil, fmt.Errorf("read proxy %s: invalid communication timestamp", proxyAggregates)
	}
	if err := p.get(ctx, siteID, proxyCharge, &charge); err != nil {
		return nil, err
	}
	if charge.Percentage == nil {
		return nil, fmt.Errorf("read proxy %s: missing percentage", proxyCharge)
	}
	if err := p.get(ctx, siteID, proxyCapacity, &capacity); err != nil {
		return nil, err
	}
	if capacity.Wh == nil {
		return nil, fmt.Errorf("read proxy %s: missing capacity", proxyCapacity)
	}
	grid, err := p.gridStatus(ctx, siteID)
	if err != nil {
		return nil, err
	}
	return &teslaapi.SiteLiveStatus{
		SolarPower:        *meters.Solar.Power,
		BatteryPower:      *meters.Battery.Power,
		LoadPower:         *meters.Load.Power,
		GridPower:         *meters.Site.Power,
		PercentageCharged: *charge.Percentage,
		TotalPackEnergy:   *capacity.Wh,
		EnergyLeft:        *charge.Percentage / 100 * *capacity.Wh,
		HasEnergyLeft:     true,
		GridStatus:        grid,
		Timestamp:         meters.Site.Timestamp,
	}, nil
}

func (p *proxyPowerwall) gridStatus(ctx context.Context, siteID int64) (string, error) {
	var grid struct {
		Status string `json:"grid_status"`
	}
	if err := p.get(ctx, siteID, proxyGrid, &grid); err != nil {
		return "", err
	}
	switch grid.Status {
	case "":
		return "", fmt.Errorf("read proxy %s: missing grid status", proxyGrid)
	case "SystemGridConnected":
		return "Active", nil
	case "SystemIslandedActive", "SystemIslandedReady":
		return "Inactive", nil
	default:
		return grid.Status, nil
	}
}
