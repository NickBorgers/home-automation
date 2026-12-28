package tesla

// Energy-level charging makes the car's charging follow currentEnergyLevel
// while it is plugged in at home: charge at full speed through the 50% minimum
// reserve when energy permits, then stop at red and yellow, charge slowly at
// green, and charge at white as fast as the measured solar surplus covers.
//
// A person can override it from the Tesla app. A charge limit above the usual
// 80%, or starting charging after the plugin stopped it, puts charging in the
// person's hands until the car is unplugged.
//
// A sleeping car is woken, within a daily cap, when the plugin has not yet seen
// it online since start, when it was last seen plugged in at home and should
// charge, or when it is below the 50% floor and was last seen unplugged or
// away. A restart forgets what the plugin saw, so it must look again.
//
// It is the one place this plugin sends commands on its own. Every command is
// billed, so commands go out only when the car's state differs from what the
// energy level asks for.

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

const (
	// energyChargingFloorPercent is the minimum battery level below which the
	// car always charges at full speed, regardless of the current energy level.
	energyChargingFloorPercent = 50

	// normalChargeLimitPercent is the charge limit the household keeps set. A
	// higher limit means a person wants more charge than the energy level
	// allows, so the plugin leaves charging alone.
	normalChargeLimitPercent = 80

	// chargingPollInterval limits overshoot while charging. Each online poll
	// costs two Fleet API requests, so idle cars retain the configured interval.
	chargingPollInterval = time.Minute
	// verifiedHoldSessionDrop is large enough to ignore normal SOC estimation
	// drift while recognizing that a drive may have happened between reads.
	verifiedHoldSessionDrop = 5

	// commandVerificationDelay gives the car time to apply a command before a
	// billed read-back verifies it.
	commandVerificationDelay = 15 * time.Second

	// reconciliationStatus values track whether the last command was verified.
	reconcileNotControlled       = "not controlled"
	reconcileVerifiedHeld        = "verified held"
	reconcileVerifiedAtReserve   = "verified charging at full speed through the 50% minimum reserve"
	reconcileVerifiedTowardLimit = "verified charging toward the configured limit"
	reconcilePendingStop         = "pending verification that charging stopped"
	reconcilePendingCurrent      = "pending verification of charging current"
	reconcilePendingState        = "pending verification of charging state"
	reconcileCommandFailed       = "command failed; vehicle state not reconciled"
	reconcileReadOnly            = "not verified: read-only mode"

	// greenChargeAmps is the slow charging speed used at green. It is also the
	// step size at white: coarse steps keep small changes in sun from sending
	// billed commands.
	greenChargeAmps = 8

	// raiseInterval is how long charging above the reserve keeps its current
	// before a larger surplus may raise it. A lower surplus acts at once.
	raiseInterval = 15 * time.Minute

	chargingSupplyVolts = 240

	// maxWakesPer24h caps how often a sleeping car is woken to resume
	// charging. Tesla bills wakes, and a car that keeps refusing to charge
	// would otherwise be woken on every poll.
	maxWakesPer24h = 3

	// homeRadiusMeters is how close to the house the car must be to count as
	// home. It covers GPS drift across a driveway, not the neighbor's house.
	homeRadiusMeters = 250

	// wakeSettleDelay is how long to wait after a wake before polling again. A
	// car takes several seconds to come online after a wake.
	wakeSettleDelay = 45 * time.Second
)

// chargeCommander is the part of the vehicle Commander that energy-level
// charging uses. It exists so tests can record commands instead of sending
// them.
type chargeCommander interface {
	Wake(ctx context.Context, vin string) error
	ChargeStart(ctx context.Context, vin string) error
	ChargeStop(ctx context.Context, vin string) error
	SetChargingAmps(ctx context.Context, vin string, amps int32) error
}

// levelReader reads state variables. The state manager satisfies it.
type levelReader interface {
	GetString(key string) (string, error)
}

type chargeAction int

const (
	leaveAlone chargeAction = iota
	chargeNow
	holdCharge
)

// chargePlan is what the energy level asks of the car. amps is zero when the
// charging speed should stay as it is.
type chargePlan struct {
	action chargeAction
	amps   int
	reason string
}

// planCharging maps the energy level, battery charge, and charge limit to a
// plan. maxAmps is the most the charger allows. It is zero when unknown, which
// leaves the speed alone.
func planCharging(level string, battery, limit, maxAmps int) chargePlan {
	if battery < energyChargingFloorPercent {
		return chargePlan{
			action: chargeNow,
			amps:   maxAmps,
			reason: fmt.Sprintf("battery %d%% is below the %d%% floor: charge at full speed",
				battery, energyChargingFloorPercent),
		}
	}
	if battery == energyChargingFloorPercent && (level == "green" || level == "white") {
		return chargePlan{
			action: chargeNow,
			amps:   maxAmps,
			reason: fmt.Sprintf("battery is at the %d%% minimum reserve: charge at full speed to progress beyond the floor",
				energyChargingFloorPercent),
		}
	}
	switch level {
	case "white":
		return chargePlan{action: chargeNow, amps: maxAmps,
			reason: fmt.Sprintf("energy level white: charge at up to full speed toward the %d%% charge limit", limit)}
	case "green":
		amps := greenChargeAmps
		if maxAmps > 0 && maxAmps < amps {
			amps = maxAmps
		}
		return chargePlan{action: chargeNow, amps: amps,
			reason: fmt.Sprintf("energy level green: charge slowly toward the %d%% charge limit", limit)}
	case "yellow", "red":
		return chargePlan{action: holdCharge, reason: "energy level " + level + ": hold charging"}
	default:
		return chargePlan{action: leaveAlone, reason: fmt.Sprintf("energy level %q is unknown: leave charging alone", level)}
	}
}

// powerwallReadAt returns when a Powerwall reading was measured. ok is false
// when there is no reading or it is too old to use.
func powerwallReadAt(pw shadowstate.TeslaPowerwall, now time.Time) (at time.Time, ok bool) {
	if pw.LastUpdate.IsZero() || now.Sub(pw.LastUpdate) > powerwallMaxReadingAge {
		return time.Time{}, false
	}
	if age, known := readingAge(pw.LastReading, now); known {
		return now.Add(-age), age <= powerwallMaxReadingAge
	}
	return pw.LastUpdate, true
}

// surplusAmps returns the current that the measured solar surplus covers,
// independently of the forecast. It is maxAmps when the surplus covers that,
// else a multiple of greenChargeAmps, and zero when the surplus is below one
// step or the reading is unusable. An unknown (zero) maxAmps allows one step.
func surplusAmps(pw shadowstate.TeslaPowerwall, now time.Time, maxAmps int, vehicleWatts float64) int {
	if _, ok := powerwallReadAt(pw, now); !ok {
		return 0
	}
	if maxAmps <= 0 {
		maxAmps = greenChargeAmps
	}
	otherLoad := max(0, pw.HomePower-vehicleWatts)
	covered := int(max(0, pw.SolarPower-otherLoad) / chargingSupplyVolts)
	if covered >= maxAmps {
		return maxAmps
	}
	return covered / greenChargeAmps * greenChargeAmps
}

// chargingPlan applies the measured surplus to the energy level's plan. The
// caller holds chargeMu.
func (m *Manager) chargingPlan(level string, cs chargeSnapshot) chargePlan {
	plan := planCharging(level, cs.battery, cs.limit, cs.maxAmps)
	if cs.battery <= energyChargingFloorPercent || plan.action != chargeNow {
		return plan
	}

	var vehicleWatts float64
	if cs.charging() && cs.chargerVolts > 0 && cs.chargerAmps > 0 {
		vehicleWatts = float64(cs.chargerVolts) * float64(cs.chargerAmps)
	}
	pw, now := m.GetShadowState().Outputs.Powerwall, m.clock()
	amps := surplusAmps(pw, now, plan.amps, vehicleWatts)

	chosen := m.charge.chosenAmps
	if plan.amps > 0 {
		chosen = min(chosen, plan.amps)
	}
	if chosen > 0 {
		// Until a reading measures the house with the new current, the car's
		// draw and the house load do not match, and their difference is wrong.
		readAt, fresh := powerwallReadAt(pw, now)
		unsettled := fresh && cs.charging() && cs.amps == m.charge.chosenAmps &&
			readAt.Before(m.charge.chosenAt.Add(commandVerificationDelay))
		raisedTooSoon := amps > chosen && now.Sub(m.charge.chosenAt) < raiseInterval
		if unsettled || raisedTooSoon {
			amps = chosen
		}
	}

	if amps == 0 {
		return chargePlan{action: holdCharge,
			reason: "waiting for fresh measured solar surplus to cover the slowest charging rate"}
	}
	if amps != plan.amps {
		plan.amps = amps
		plan.reason = fmt.Sprintf("energy level %s: charge at %dA from measured solar surplus toward the %d%% charge limit",
			level, amps, cs.limit)
	}
	return plan
}

// chargeMemory is what energy-level charging remembers between polls. A
// sleeping car answers no data requests, so the wake decision runs on what the
// last online poll saw.
type chargeMemory struct {
	seen    bool
	atHome  bool
	plugged bool
	battery int
	limit   int

	// heldVerified is true once a poll saw the car stopped while the plan was
	// to hold. Charging seen after that at a similar SOC was started by a person.
	heldVerified bool
	heldBattery  int // only valid when heldVerified is true
	// override is true while a person controls charging. reason says why.
	override       bool
	overrideReason string

	// chosenAmps is the current last commanded above the reserve, and chosenAt
	// is when it was set or charging was started at it.
	chosenAmps int
	chosenAt   time.Time

	wakes  []time.Time
	record shadowstate.TeslaEnergyCharging
}

// rememberCurrent records a commanded current. Reserve charging does not depend
// on the surplus, so its current is not remembered.
func (c *chargeMemory) rememberCurrent(battery, amps int, now time.Time) {
	if battery > energyChargingFloorPercent {
		c.chosenAmps, c.chosenAt = amps, now
	}
}

// distanceMeters returns the great-circle distance between two coordinates.
func distanceMeters(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadius = 6371000.0
	toRad := func(deg float64) float64 { return deg * math.Pi / 180 }
	dLat := toRad(lat2 - lat1)
	dLon := toRad(lon2 - lon1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(toRad(lat1))*math.Cos(toRad(lat2))*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthRadius * math.Asin(math.Sqrt(a))
}

func (m *Manager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// energyLevel returns currentEnergyLevel, or "" when it cannot be read.
func (m *Manager) energyLevel() string {
	level, err := m.levels.GetString("currentEnergyLevel")
	if err != nil {
		return ""
	}
	return level
}

// handleEnergyLevelChange re-polls when the energy level changes while the car
// was last seen plugged in at home. The poll applies the new plan, or wakes the
// car when it is asleep and should now charge.
func (m *Manager) handleEnergyLevelChange(_ string, _, newValue interface{}) {
	go func() {
		m.chargeMu.Lock()
		relevant := m.charge.seen && m.charge.atHome && m.charge.plugged
		m.chargeMu.Unlock()
		if !relevant {
			return
		}
		m.logger.Info("Energy level changed with the car plugged in at home, re-checking charging",
			zap.Any("energyLevel", newValue))
		m.Poll()
	}()
}

// controlCharging compares a fresh vehicle_data read with the energy level and
// sends whatever commands close the gap.
func (m *Manager) controlCharging(ctx context.Context, vin string, atHome, hasLocation bool, cs chargeSnapshot) {
	if m.charger == nil {
		return
	}
	level := m.energyLevel()

	m.chargeMu.Lock()
	defer m.chargeMu.Unlock()
	defer m.publishCharging()

	mem := &m.charge
	mem.seen = true
	mem.atHome = atHome
	mem.plugged = cs.plugged
	mem.battery = cs.battery
	mem.limit = cs.limit
	mem.record.EnergyLevel = level
	mem.record.BatteryPercent = cs.battery
	mem.record.LastVerifiedVehicleState = fmt.Sprintf("battery=%d%%, chargingState=%s, amps=%dA, chargerPower=%gkW",
		cs.battery, cs.chargingState, cs.amps, cs.chargerKW)
	mem.record.PlannedAction = "leave unchanged"
	mem.record.ReconciliationStatus = reconcileNotControlled
	mem.record.CommandResult = ""

	switch {
	case !hasLocation:
		mem.record.Decision = "location unavailable (the token may lack vehicle_location): leave charging alone"
		return
	case !atHome:
		mem.record.Decision = "away from home: leave charging alone"
	case !cs.plugged:
		mem.record.Decision = "not plugged in"
	case cs.chargingState == "Complete":
		mem.record.Decision = "charge limit reached"
	}
	if !atHome || !cs.plugged {
		// Unplugging or leaving ends a manual override.
		mem.override, mem.overrideReason, mem.heldVerified = false, "", false
	}
	// Write the post-unplug state first. The block below may set it true again
	// for a newly detected override this poll; both writes are intentional.
	mem.record.ManualOverride = mem.override
	if !atHome || !cs.plugged || cs.chargingState == "Complete" {
		return
	}

	charging := cs.charging()
	discardedStaleHold := mem.heldVerified && charging &&
		mem.heldBattery-cs.battery >= verifiedHoldSessionDrop
	if discardedStaleHold {
		mem.heldVerified = false
		m.logger.Info("Tesla charging session is ambiguous after a substantial battery drop; discarding previous hold",
			zap.Int("heldBatteryPercent", mem.heldBattery), zap.Int("batteryPercent", cs.battery))
	}
	if !mem.override {
		switch {
		case cs.limit > normalChargeLimitPercent:
			mem.override = true
			mem.overrideReason = fmt.Sprintf("charge limit %d%% is above the usual %d%%",
				cs.limit, normalChargeLimitPercent)
		case mem.heldVerified && charging:
			mem.override = true
			mem.overrideReason = "charging started after the plugin stopped it"
		}
		if mem.override {
			m.logger.Info("Tesla charging manual override: leaving charging alone until unplugged",
				zap.String("reason", mem.overrideReason))
		}
	}
	if mem.override {
		mem.record.ManualOverride = true
		mem.record.Decision = "manual override until unplugged: " + mem.overrideReason
		return
	}

	plan := m.chargingPlan(level, cs)

	mem.record.Decision = plan.reason
	if discardedStaleHold {
		mem.record.Decision = "previous verified hold discarded after substantial battery drop; " + plan.reason
	}
	mem.heldVerified = plan.action == holdCharge && !charging
	if mem.heldVerified {
		mem.heldBattery = cs.battery
	}
	switch plan.action {
	case holdCharge:
		mem.record.PlannedAction = "hold charging"
		if charging {
			if m.sendChargeCommand(ctx, "stop charging", func(ctx context.Context) error {
				return m.charger.ChargeStop(ctx, vin)
			}) {
				mem.record.ReconciliationStatus = reconcilePendingStop
				m.schedulePollAfter(commandVerificationDelay)
			}
		} else {
			mem.record.ReconciliationStatus = reconcileVerifiedHeld
		}
	case chargeNow:
		mem.record.PlannedAction = "charge"
		if plan.amps > 0 && cs.amps != plan.amps {
			amps := plan.amps
			if m.sendChargeCommand(ctx, fmt.Sprintf("set charging speed to %dA", amps), func(ctx context.Context) error {
				return m.charger.SetChargingAmps(ctx, vin, int32(amps))
			}) {
				mem.rememberCurrent(cs.battery, plan.amps, m.clock())
				mem.record.ReconciliationStatus = reconcilePendingCurrent
				m.schedulePollAfter(commandVerificationDelay)
			}
		} else if cs.chargingState == "Stopped" {
			if m.sendChargeCommand(ctx, "start charging", func(ctx context.Context) error {
				return m.charger.ChargeStart(ctx, vin)
			}) {
				mem.rememberCurrent(cs.battery, plan.amps, m.clock())
				mem.record.ReconciliationStatus = reconcilePendingState
				m.schedulePollAfter(commandVerificationDelay)
			}
		} else if charging && (plan.amps == 0 || cs.amps == plan.amps) {
			if cs.battery <= energyChargingFloorPercent {
				mem.record.ReconciliationStatus = reconcileVerifiedAtReserve
			} else {
				mem.record.ReconciliationStatus = reconcileVerifiedTowardLimit
			}
		}
	case leaveAlone:
		mem.record.PlannedAction = "leave unchanged"
		mem.record.ReconciliationStatus = reconcileNotControlled
	}
}

// chargeSnapshot is the slice of one vehicle_data read that charging control
// needs.
type chargeSnapshot struct {
	plugged       bool
	chargingState string
	battery       int
	limit         int
	amps          int
	maxAmps       int
	chargerKW     float64
	chargerVolts  int
	chargerAmps   int
}

func (cs chargeSnapshot) charging() bool {
	return cs.chargingState == "Charging" || cs.chargingState == "Starting"
}

// maybeWakeToCharge wakes a sleeping car (never an offline one) when one of
// these holds, and no manual override is in force:
//   - No online read since start. The plugin knows nothing, so it looks.
//   - The last read was plugged in at home, below its limit, and the energy
//     level says charge or the battery is below 50%.
//   - The last known battery is below 50% and the last read was not plugged in
//     at home. The car may have arrived and been plugged in unseen.
//
// Wakes are billed and capped per day.
func (m *Manager) maybeWakeToCharge(ctx context.Context, vin, vehicleState string) {
	if m.charger == nil || vehicleState != "asleep" {
		return
	}
	level := m.energyLevel()

	m.chargeMu.Lock()
	defer m.chargeMu.Unlock()

	mem := &m.charge
	if mem.override {
		return
	}
	var decision string
	switch {
	case !mem.seen:
		decision = "car is asleep and unseen since start: waking it to look"
	case mem.atHome && mem.plugged:
		if mem.battery >= mem.limit {
			return
		}
		plan := m.chargingPlan(level, chargeSnapshot{
			battery: mem.battery, limit: mem.limit, maxAmps: m.GetShadowState().Outputs.ChargeAmpsMax,
		})
		if plan.action != chargeNow {
			return
		}
		decision = "car is asleep: waking it to charge (" + plan.reason + ")"
	case mem.battery < energyChargingFloorPercent:
		decision = "car is asleep below the " + strconv.Itoa(energyChargingFloorPercent) +
			"% floor and was last seen unplugged or away: waking it to check for a plug-in"
	default:
		return
	}
	defer m.publishCharging()
	mem.record.EnergyLevel = level

	now := m.clock()
	m.pruneWakes(now)
	if len(mem.wakes) >= maxWakesPer24h {
		mem.record.Decision = "car is asleep and should be woken, but the daily wake limit is spent: " + decision
		return
	}
	mem.wakes = append(mem.wakes, now)
	mem.record.Decision = decision

	if !m.sendChargeCommand(ctx, "wake the car to charge", func(ctx context.Context) error {
		return m.charger.Wake(ctx, vin)
	}) {
		return
	}
	m.schedulePollAfter(wakeSettleDelay)
}

// pruneWakes drops wakes older than 24 hours. The caller holds chargeMu.
func (m *Manager) pruneWakes(now time.Time) {
	kept := m.charge.wakes[:0]
	for _, at := range m.charge.wakes {
		if now.Sub(at) < 24*time.Hour {
			kept = append(kept, at)
		}
	}
	m.charge.wakes = kept
}

func (m *Manager) schedulePollAfter(delay time.Duration) {
	if m.schedulePoll != nil {
		m.schedulePoll(delay)
		return
	}
	time.AfterFunc(delay, func() {
		if m.ctx.Err() == nil {
			m.Poll()
		}
	})
}

// sendChargeCommand sends one command and records the outcome. It reports
// whether the command went through. Read-only mode logs the command and
// reports false. The caller holds chargeMu.
func (m *Manager) sendChargeCommand(ctx context.Context, what string, send func(context.Context) error) bool {
	rec := &m.charge.record
	rec.LastActionAt = m.clock()

	if m.readOnly {
		m.logger.Info("Read-only mode: skipping Tesla charging command",
			zap.String("command", what), zap.String("reason", rec.Decision))
		rec.LastAction = "read-only: would " + what
		rec.CommandResult = "read-only: command not sent"
		rec.ReconciliationStatus = reconcileReadOnly
		return false
	}

	err := send(ctx)
	m.recordUsage()
	if err != nil {
		m.logger.Warn("Tesla charging command failed", zap.String("command", what), zap.Error(err))
		rec.LastAction = what + " failed: " + err.Error()
		rec.CommandResult = "failed: " + err.Error()
		rec.ReconciliationStatus = reconcileCommandFailed
		m.shadowTracker.UpdateLastError(err.Error())
		return false
	}

	m.logger.Info("Tesla charging command sent", zap.String("command", what), zap.String("reason", rec.Decision))
	rec.LastAction = what
	rec.CommandResult = "accepted by Tesla; verification pending"
	return true
}

// publishCharging copies the charging record into shadow state. The caller
// holds chargeMu.
func (m *Manager) publishCharging() {
	m.pruneWakes(m.clock())
	rec := m.charge.record
	rec.Enabled = true
	rec.WakesLast24h = len(m.charge.wakes)
	m.shadowTracker.UpdateEnergyCharging(rec)
}
