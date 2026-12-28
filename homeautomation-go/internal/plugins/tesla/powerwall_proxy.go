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

	proxyRequestTimeout  = 10 * time.Second
	maxDetailPollSeconds = int64((detailStaleAfter-2*proxyRequestTimeout)/time.Second) - 1
)

type proxyPowerwall struct {
	urls           []string
	sites          []teslaapi.EnergySite
	nameMu         sync.RWMutex
	interval       time.Duration
	detailInterval time.Duration
	client         *http.Client
}

func proxyPowerwallFromEnv() (*proxyPowerwall, error) {
	raw := strings.TrimSpace(os.Getenv("POWERWALL_PROXY_URLS"))
	if raw == "" {
		return nil, nil
	}
	p := &proxyPowerwall{
		interval:       time.Minute,
		detailInterval: 10 * time.Second,
		client: &http.Client{
			Timeout:       proxyRequestTimeout,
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
		if err != nil || seconds != 0 && (seconds < 5 || seconds > maxDetailPollSeconds) {
			return nil, fmt.Errorf("POWERWALL_DETAIL_POLL_SECONDS must be 0 or a whole number from 5 to %d",
				maxDetailPollSeconds)
		}
		p.detailInterval = time.Duration(seconds) * time.Second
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
			p.nameMu.Lock()
			site.Name = name.Name
			p.nameMu.Unlock()
			changed = true
		}
	}
	return changed, err
}

func (p *proxyPowerwall) siteName(siteID int64) string {
	p.nameMu.RLock()
	defer p.nameMu.RUnlock()
	return p.sites[siteID-1].Name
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
	Power      *float64        `json:"instant_power"`
	Timestamp  string          `json:"last_communication_time"`
	Imported   json.RawMessage `json:"energy_imported"`
	Exported   json.RawMessage `json:"energy_exported"`
	Disclaimer json.RawMessage `json:"disclaimer"`
}

// LiveStatus reads the four live-status endpoints for one proxy.
func (p *proxyPowerwall) LiveStatus(ctx context.Context, siteID int64) (*teslaapi.SiteLiveStatus, error) {
	return p.liveStatus(ctx, siteID, nil, time.Time{})
}

func (p *proxyPowerwall) liveStatus(ctx context.Context, siteID int64, detail map[string]detailValue,
	now time.Time) (*teslaapi.SiteLiveStatus, error) {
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
	var gridRead bool
	if detail != nil {
		defer func() {
			if !gridRead {
				if status, err := p.gridStatus(ctx, siteID); err == nil {
					detail["grid_status"] = detailValue{state: status}
				}
			}
		}()
	}
	if err := p.get(ctx, siteID, proxyAggregates, &meters); err != nil {
		return nil, err
	}
	if detail != nil {
		if age, ok := readingAge(meters.Site.Timestamp, now); ok && age <= powerwallMaxReadingAge {
			meters.Site.energy(detail, "grid_energy_imported", "grid_energy_exported")
			meters.Solar.energy(detail, "", "solar_energy")
			meters.Battery.energy(detail, "battery_energy_charged", "battery_energy_discharged")
			meters.Load.energy(detail, "home_energy", "")
		}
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
	gridRead = true
	grid, err := p.gridStatus(ctx, siteID)
	if err != nil {
		return nil, err
	}
	if detail != nil {
		detail["grid_status"] = detailValue{state: grid}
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

func (meter proxyMeter) energy(values map[string]detailValue, imported, exported string) {
	disclaimer := jsonField[string](meter.Disclaimer)
	if disclaimer == nil || !strings.Contains(*disclaimer, "energy from gateway local API") {
		return
	}
	if number := jsonField[float64](meter.Imported); imported != "" && number != nil {
		values[imported] = numericDetail(imported, *number/1000)
	}
	if number := jsonField[float64](meter.Exported); exported != "" && number != nil {
		values[exported] = numericDetail(exported, *number/1000)
	}
}

type localPowerwallReading struct {
	status *teslaapi.SiteLiveStatus
	err    error
	detail map[string]detailValue
}

func (m *Manager) readLocalPowerwalls(ctx context.Context, sites []teslaapi.EnergySite) []localPowerwallReading {
	results := make([]localPowerwallReading, len(sites))
	var reads sync.WaitGroup
	for index, site := range sites {
		reads.Add(1)
		go func() {
			defer reads.Done()
			detail := make(map[string]detailValue)
			status, err := m.proxyPowerwall.liveStatus(ctx, site.ID, detail, m.clock())
			results[index] = localPowerwallReading{status, err, detail}
			m.offerDetail(detailSample{site.ID, detailSlowCore, m.clock(), detail})
		}()
	}
	reads.Wait()
	if len(results) > 1 {
		m.offerDetail(detailSample{0, detailSlowCore, m.clock(), sumLocalDetail(results)})
	}
	return results
}

func sumLocalDetail(results []localPowerwallReading) map[string]detailValue {
	total := make(map[string]detailValue)
	for _, suffix := range powerwallEnergySuffixes {
		var sum float64
		count := 0
		for _, result := range results {
			if value, ok := result.detail[suffix]; ok {
				sum += value.number
				count++
			}
		}
		if count == len(results) {
			total[suffix] = numericDetail(suffix, sum)
		}
	}
	grid := "Active"
	for _, result := range results {
		value, ok := result.detail["grid_status"]
		if !ok {
			return total
		}
		if grid == "Active" {
			grid = value.state
		}
	}
	total["grid_status"] = detailValue{state: grid}
	return total
}
