package core

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/evcc-io/evcc/api"
	"github.com/evcc-io/evcc/core/types"
	"github.com/evcc-io/evcc/util"
	"github.com/evcc-io/evcc/util/config"
	"github.com/evcc-io/evcc/util/grid"
)

const (
	// dispatchWindow is the consumption history the dispatched power is derived from
	dispatchWindow = 10 * time.Minute
	// dispatchPercentile of consumption within the window, low and high, so short peaks neither cause export nor import
	dispatchPercentile = 0.1
	// dispatchMaxLag in W is how far the low and high consumption may stay from the latest, so load changes are followed quickly
	dispatchMaxLag = 500
	// dispatchBalanceSpread is the scaled soc difference at which balancing reaches full effect
	dispatchBalanceSpread = 0.1
	// dispatchDefaultPower is the inverter charge and discharge limit in W assumed if unknown
	dispatchDefaultPower = 800
	// dispatchDefaultCapacity is the capacity in kWh assumed if no battery's capacity is known
	dispatchDefaultCapacity = 1
)

// dispatchBattery is a battery prepared for the power dispatch, powers are AC side in W, positive = discharge
type dispatchBattery struct {
	name           string
	mode           api.BatteryMode
	scaledSoc      float64 // 0 at min soc, 1 at max soc
	usableCapacity float64 // kWh between min and max soc
	pv             float64 // own pv passing through the AC side
	targetCharge   float64 // charge below min soc, negative = discharge above max soc, from or to the other batteries first, then the grid
	minAC          float64
	maxAC          float64
	minPower       float64 // the inverter stops below
}

// newDispatchBattery prepares a battery with soc for the dispatch. Powers in W, positive = discharge:
// minAC..maxAC is the inverter's AC range including the own pv, minAC 0 if the battery charges from its own pv only,
// minDC..maxDC the battery's range, minDC -Inf if unknown. Beyond the battery's range the own pv passes to the AC side.
// Beyond the soc limits the battery charges or discharges at the most both ranges allow.
// Only if controlled, evcc sets its power, this bounds its range, otherwise it is a preference.
func newDispatchBattery(log *util.Logger, m types.Measurement, mode api.BatteryMode, controlled bool, capacity, minAC, maxAC, minDC, maxDC, pv float64) dispatchBattery {
	b := dispatchBattery{name: measurementName(m), mode: mode, pv: pv}

	soc, minSoc, maxSoc := *m.Soc, 0.0, 100.0
	if m.MinSoc != nil && m.MaxSoc != nil && isFinite(*m.MinSoc) && isFinite(*m.MaxSoc) && *m.MinSoc < *m.MaxSoc {
		minSoc, maxSoc = *m.MinSoc, *m.MaxSoc
	} else {
		log.TRACE.Printf("battery dispatch: %s soc limits unknown, assuming 0..100%%", b.name)
	}

	b.scaledSoc = (soc - minSoc) / (maxSoc - minSoc)
	b.usableCapacity = capacity * (maxSoc - minSoc) / 100

	// below min soc charging protects the battery, above max soc discharging keeps a curtailing battery's pv reading right
	maxBatteryCharge := min(-minDC, pv-minAC)
	maxBatteryDischarge := max(0, min(maxDC, maxAC-pv))

	// full rate at 0 or 100%, a min soc of 0 or max soc of 100% disables the protection
	var charge, discharge float64
	switch {
	case soc >= minSoc:
	case soc <= 0:
		charge = maxBatteryCharge
	default: // 0 < soc < minSoc
		charge = maxBatteryCharge * (minSoc - soc) / minSoc
	}
	switch {
	case soc <= maxSoc:
	case soc >= 100:
		discharge = maxBatteryDischarge
	default: // maxSoc < soc < 100
		discharge = maxBatteryDischarge * (soc - maxSoc) / (100 - maxSoc)
	}
	b.targetCharge = charge - discharge

	// only a set point makes a battery charge or discharge beyond its soc limits, otherwise it's a preference
	target := pv
	if controlled {
		target -= b.targetCharge
	}

	// the battery's discharge on top of the own pv, within the AC limit
	output := min(maxAC, pv+maxDC)

	b.minAC, b.maxAC = minAC, output
	if mode == api.BatteryHoldDischarge || b.scaledSoc <= 0 {
		b.maxAC = min(output, target)
	}
	if mode == api.BatteryHoldCharge || b.scaledSoc >= 1 {
		b.minAC = max(minAC, min(b.maxAC, target))
	}
	b.minAC = max(b.minAC, min(b.maxAC, pv+minDC))

	// forced modes prefer their AC limit, the grid headroom may only reduce it down to 0. The own pv is ignored:
	// the limits mix AC and battery power, separate limits would tell how much pv the battery can take beyond the AC charge.
	switch mode {
	case api.BatteryCharge:
		b.maxAC = max(b.minAC, min(b.maxAC, 0))
		b.targetCharge = pv - b.minAC // preferred is minAC
	case api.BatteryDischarge:
		b.minAC = min(b.maxAC, max(b.minAC, 0))
		b.targetCharge = pv - b.maxAC // preferred is maxAC
	}

	// only what is reachable within the limits, beyond the pv the battery passes anyway
	b.targetCharge = max(minAC, min(output, pv)) - b.preferred()

	return b
}

// pinnedDispatchBattery prepares a battery fixed at ac, its soc only takes part in the balancing if known
func pinnedDispatchBattery(log *util.Logger, m types.Measurement, mode api.BatteryMode, capacity, pv, ac float64) dispatchBattery {
	b := dispatchBattery{name: measurementName(m), mode: mode, pv: pv}
	if hasSoc(m) {
		b = newDispatchBattery(log, m, mode, false, capacity, 0, 0, math.Inf(-1), 0, pv)
	}
	b.minAC, b.maxAC, b.targetCharge = ac, ac, 0
	return b
}

// measurementName returns the battery's title or name
func measurementName(m types.Measurement) string {
	if m.Title != "" {
		return m.Title
	}
	return m.Name
}

// hasSoc returns if the battery's soc is known
func hasSoc(m types.Measurement) bool {
	return m.Soc != nil && isFinite(*m.Soc)
}

// measuredCapacity returns the battery's capacity if known
func measuredCapacity(m types.Measurement) (float64, bool) {
	if m.Capacity != nil && isFinite(*m.Capacity) && *m.Capacity > 0 {
		return *m.Capacity, true
	}
	return 0, false
}

// isFinite returns if f is neither NaN nor infinite
func isFinite(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

// preferred returns the power the battery feeds in by itself: its own pv minus the target charge within its limits
func (b dispatchBattery) preferred() float64 {
	return max(b.minAC, min(b.maxAC, b.pv-b.targetCharge))
}

// String returns the dispatch values for logging
func (b dispatchBattery) String() string {
	return fmt.Sprintf("%s (%s): soc %.0f%%, capacity %.1fkWh, pv %.0fW, target charge %.0fW, ac %.0f..%.0fW",
		b.name, b.mode, 100*b.scaledSoc, b.usableCapacity, b.pv, b.targetCharge, b.minAC, b.maxAC)
}

// dispatchBatteryPower returns the AC power per battery covering total.
// Inverters below min power are stopped one by one, their share goes to the others.
func dispatchBatteryPower(bb []dispatchBattery, total float64) []float64 {
	stopped := make([]bool, len(bb))

	for {
		ac := distributeBatteryPower(bb, stopped, total)

		// stop the battery furthest below its min power
		worst, margin := -1, 0.0
		for i, b := range bb {
			if stopped[i] {
				continue
			}

			if m := math.Abs(ac[i]) - b.minPower; worst < 0 || m < margin {
				worst, margin = i, m
			}
		}

		if worst < 0 || margin >= 0 {
			return ac
		}
		stopped[worst] = true
	}
}

// distributeBatteryPower splits total between the batteries not stopped, starting from their preferred power.
// The difference is weighted by usable capacity, shifted such that the socs converge.
func distributeBatteryPower(bb []dispatchBattery, stopped []bool, total float64) []float64 {
	var capacity, socAcc float64
	for _, b := range bb {
		capacity += b.usableCapacity
		socAcc += b.scaledSoc * b.usableCapacity
	}
	meanSoc := socAcc / capacity

	ac := make([]float64, len(bb))

	var free []int
	diff := total
	for i, b := range bb {
		if stopped[i] {
			continue
		}
		ac[i] = b.preferred()
		diff -= ac[i]
		if b.minAC < b.maxAC {
			free = append(free, i)
		}
	}

	// each round either distributes everything or pins at least one battery to its limit
	for len(free) > 0 && diff != 0 {
		factor := make([]float64, len(bb))
		var sum float64
		for _, i := range free {
			b := bb[i]
			balance := max(-1, min(1, (b.scaledSoc-meanSoc)/dispatchBalanceSpread))
			if diff < 0 {
				balance = -balance
			}
			factor[i] = b.usableCapacity * (1 + balance)
			sum += factor[i]
		}

		// all at the far end of the balance
		if sum == 0 {
			for _, i := range free {
				factor[i] = bb[i].usableCapacity
				sum += factor[i]
			}
		}

		var rest float64
		var next []int
		for _, i := range free {
			p := ac[i] + diff*factor[i]/sum
			ac[i] = max(bb[i].minAC, min(bb[i].maxAC, p))

			if ac[i] != p {
				rest += p - ac[i]
			} else {
				next = append(next, i)
			}
		}

		diff, free = rest, next
	}

	return ac
}

type consumptionSample struct {
	ts                   time.Time
	power                float64
	maxImport, maxExport float64 // grid power range possible at the time, export negative, infinite if unlimited
}

// recordConsumption adds a consumption sample with the grid power range possible at the time
// to the dispatch window and drops samples older than the window
func (site *Site) recordConsumption(now time.Time, power, maxImport, maxExport float64) {
	if !isFinite(power) || power < 0 || math.IsNaN(maxImport) || math.IsNaN(maxExport) {
		return
	}

	site.consumptionWindow = append(site.consumptionWindow, consumptionSample{now, power, maxImport, maxExport})
	site.pruneConsumption(now)
}

// gridLimits returns the grid power range possible at the moment, export negative, infinite if unlimited.
// Beyond the power limits, the phase with the least current headroom limits the change from gridPower:
// a single-phase battery may be connected to any phase.
func (site *Site) gridLimits(gridPower float64, currents []float64) (float64, float64) {
	maxImport, maxExport := math.Inf(1), math.Inf(-1)

	if limit := site.GetGridExportLimit(); limit > 0 {
		maxExport = -limit
	}

	// a meterless circuit's limits apply to its loadpoints only
	if site.circuit == nil || !site.circuit.HasMeter() {
		return maxImport, maxExport
	}

	if limit := site.circuit.EffectiveMaxPower(); limit > 0 {
		maxImport = limit
	}

	maxCurrent := site.circuit.GetMaxCurrent()
	if maxCurrent <= 0 || len(currents) == 0 || !isFinite(gridPower) {
		return maxImport, maxExport
	}

	importHeadroom, exportHeadroom := math.Inf(1), math.Inf(1)
	for _, i := range currents {
		if !isFinite(i) {
			return maxImport, maxExport
		}
		importHeadroom = min(importHeadroom, (maxCurrent-i)*grid.Voltage)
		exportHeadroom = min(exportHeadroom, (maxCurrent+i)*grid.Voltage)
	}

	return min(maxImport, gridPower+importHeadroom), max(maxExport, gridPower-exportHeadroom)
}

// pruneConsumption drops samples older than the window
func (site *Site) pruneConsumption(now time.Time) {
	site.consumptionWindow = slices.DeleteFunc(site.consumptionWindow, func(s consumptionSample) bool {
		return now.Sub(s.ts) > dispatchWindow
	})
}

// windowPercentiles returns the low and high percentile of a sample value within the window,
// widened to the latest sample so a change beyond them acts in the next cycle
func (site *Site) windowPercentiles(value func(consumptionSample) float64) (float64, float64) {
	if len(site.consumptionWindow) == 0 {
		return 0, 0
	}

	vals := make([]float64, 0, len(site.consumptionWindow))
	for _, s := range site.consumptionWindow {
		vals = append(vals, value(s))
	}
	slices.Sort(vals)

	latest := value(site.consumptionWindow[len(site.consumptionWindow)-1])
	n := float64(len(vals) - 1)
	return min(latest, vals[int(math.Floor(dispatchPercentile*n))]), max(latest, vals[int(math.Ceil((1-dispatchPercentile)*n))])
}

// consumptionPercentiles returns the low and high percentile of consumption within the window,
// at most dispatchMaxLag from the latest consumption
func (site *Site) consumptionPercentiles() (float64, float64) {
	low, high := site.windowPercentiles(func(s consumptionSample) float64 { return s.power })
	if n := len(site.consumptionWindow); n > 0 {
		latest := site.consumptionWindow[n-1].power
		low, high = max(low, latest-dispatchMaxLag), min(high, latest+dispatchMaxLag)
	}
	return low, high
}

// gridLimitPercentiles returns the grid power range possible within the window, the narrow end of the percentiles
func (site *Site) gridLimitPercentiles() (float64, float64) {
	maxImport, _ := site.windowPercentiles(func(s consumptionSample) float64 { return s.maxImport })
	_, maxExport := site.windowPercentiles(func(s consumptionSample) float64 { return s.maxExport })
	return maxImport, maxExport
}

// dispatchTotal returns the AC power the batteries cover together for the low and high consumption.
// Forced charge or discharge aims for the max grid import or export, the grid covers the consumption.
// Otherwise, beyond their preferred power they only discharge if even the low consumption is a deficit
// and only charge if even the high consumption is a surplus. A target charge or discharge is thereby
// exchanged with the other batteries first, then with the grid.
func dispatchTotal(bb []dispatchBattery, direction api.BatteryMode, low, high, maxImport, maxExport float64) float64 {
	var preferred, minAC, maxAC float64
	for _, b := range bb {
		preferred += b.preferred()
		minAC += b.minAC
		maxAC += b.maxAC
	}

	switch {
	case direction == api.BatteryCharge:
		return max(minAC, min(maxAC, high-maxImport))
	case direction == api.BatteryDischarge:
		return max(minAC, min(maxAC, low-maxExport))
	case low > preferred:
		return low
	case high < preferred:
		return high
	default:
		return preferred
	}
}

// dispatchMode returns the battery's mode and if it is a forced charge or discharge
func (site *Site) dispatchMode(dev config.Device[api.Meter]) (api.BatteryMode, bool) {
	mode := site.batteryModeApplied[dev.Config().Name]
	if mode == api.BatteryUnknown {
		mode = site.GetBatteryMode()
	}

	return mode, isForcedMode(mode)
}

// isForcedMode returns if the mode charges from or discharges to the grid
func isForcedMode(mode api.BatteryMode) bool {
	return mode == api.BatteryCharge || mode == api.BatteryDischarge
}

// dispatchDirection returns charge or discharge if only one of them is applied, otherwise normal
func dispatchDirection(modes []api.BatteryMode) api.BatteryMode {
	charge := slices.Contains(modes, api.BatteryCharge)
	discharge := slices.Contains(modes, api.BatteryDischarge)

	switch {
	case charge && !discharge:
		return api.BatteryCharge
	case discharge && !charge:
		return api.BatteryDischarge
	default:
		return api.BatteryNormal
	}
}

// directedMode returns the mode the battery is dispatched in: a forced mode only acts in its direction
func directedMode(mode, direction api.BatteryMode) api.BatteryMode {
	if isForcedMode(mode) && mode != direction {
		return api.BatteryNormal
	}
	return mode
}

// dispatchBatteries applies power setpoints to batteries that accept them and stops those that left the dispatch
func (site *Site) dispatchBatteries() {
	site.releaseBatteries(site.applyBatteryDispatch(time.Now()))
}

// releaseBatteries stops batteries dispatched before but not anymore, unless a forced mode owns them now
func (site *Site) releaseBatteries(dispatched map[string]bool) {
	if dispatched == nil {
		dispatched = make(map[string]bool)
	}

	for _, dev := range site.batteryMeters {
		name := dev.Config().Name
		if !site.batteryDispatched[name] || dispatched[name] {
			continue
		}

		// a forced mode keeps the power its mode applied
		if _, forced := site.dispatchMode(dev); forced {
			continue
		}

		ctrl, ok := api.Cap[api.BatteryPowerController](dev.Instance())
		if !ok {
			continue
		}

		if err := ctrl.SetBatteryPower(0); err != nil && !errors.Is(err, api.ErrNotAvailable) {
			site.log.ERROR.Printf("battery dispatch: %s stop: %v", deviceTitleOrName(dev), err)
			// retry next cycle
			dispatched[name] = true
			continue
		}

		site.log.DEBUG.Printf("battery dispatch: %s left, stopped", deviceTitleOrName(dev))
	}

	site.batteryDispatched = dispatched
}

// applyBatteryDispatch applies power setpoints and returns the batteries it set
func (site *Site) applyBatteryDispatch(now time.Time) map[string]bool {
	state := site.state()
	devices := state.battery.Devices
	if len(devices) != len(site.batteryMeters) {
		return nil
	}

	// without recent consumption, e.g. while meters fail, there is nothing to dispatch from
	site.pruneConsumption(now)
	if len(site.consumptionWindow) == 0 {
		return nil
	}

	// first pass: pv not measured by a battery's own controller belongs to the uncontrolled ones
	ctrls := make([]api.BatteryPowerController, len(devices))
	pvs := make([]float64, len(devices))
	measured := make([]bool, len(devices))

	var additionalPv float64
	if isFinite(state.pvPower) {
		additionalPv = max(0, state.pvPower)
	}

	var knownCapacity, uncontrolledCapacity float64
	var known, uncontrolledUnknown int
	var foundControlled bool

	for i, dev := range site.batteryMeters {
		c, ok := measuredCapacity(devices[i])
		if ok {
			knownCapacity += c
			known++
		}

		ctrl, ok := api.Cap[api.BatteryPowerController](dev.Instance())
		if !ok {
			if c > 0 {
				uncontrolledCapacity += c
			} else {
				uncontrolledUnknown++
			}
			continue
		}

		measured[i] = true
		if p, err := ctrl.BatteryPvPower(); err != nil {
			site.log.ERROR.Printf("battery dispatch: %s pv power: %v", deviceTitleOrName(dev), err)
		} else if !isFinite(p) {
			site.log.ERROR.Printf("battery dispatch: %s pv power: invalid value %v", deviceTitleOrName(dev), p)
		} else {
			pvs[i] = max(0, p)
			additionalPv -= pvs[i]
		}

		if hasSoc(devices[i]) {
			ctrls[i] = ctrl
			foundControlled = true
		}
	}

	if !foundControlled {
		return nil
	}

	modes := make([]api.BatteryMode, len(devices))
	for i, dev := range site.batteryMeters {
		modes[i], _ = site.dispatchMode(dev)
	}
	direction := dispatchDirection(modes)

	low, high := site.consumptionPercentiles()
	maxImport, maxExport := site.gridLimitPercentiles()

	defaultCapacity := float64(dispatchDefaultCapacity)
	if known > 0 {
		defaultCapacity = knownCapacity / float64(known)
	}
	uncontrolledCapacity += float64(uncontrolledUnknown) * defaultCapacity
	additionalPv = max(0, additionalPv)

	var estimatedPvPerCapacity float64
	if uncontrolledCapacity == 0 {
		// no battery can pass this pv, so it comes from pv inverters without battery
		low -= additionalPv
		high -= additionalPv
	} else {
		estimatedPvPerCapacity = additionalPv / uncontrolledCapacity
	}

	// second pass: prepare all batteries alike
	var bb []dispatchBattery
	var idx []int

	for i, dev := range site.batteryMeters {
		m := devices[i]
		mode, forced := site.dispatchMode(dev)

		capacity, ok := measuredCapacity(m)
		if !ok {
			capacity = defaultCapacity
			site.log.DEBUG.Printf("battery dispatch: %s capacity unknown, assuming %.1fkWh", deviceTitleOrName(dev), capacity)
		}

		pv := pvs[i]
		if !measured[i] {
			pv = estimatedPvPerCapacity * capacity
		}

		var b dispatchBattery
		switch {
		case forced && ctrls[i] == nil:
			// a forced mode owns the device, the others take its current power as given
			ac := pv
			if isFinite(m.Power) {
				ac += m.Power
			}
			b = pinnedDispatchBattery(site.log, m, mode, capacity, pv, ac)

		case !hasSoc(m):
			// nothing to balance, assumed to pass its pv through
			b = pinnedDispatchBattery(site.log, m, mode, capacity, pv, pv)

		default:
			maxCharge, maxDischarge := float64(dispatchDefaultPower), float64(dispatchDefaultPower)
			var limitsKnown bool
			if bpl, ok := api.Cap[api.BatteryPowerLimiter](dev.Instance()); ok {
				if c, d, err := bpl.GetPowerLimits(); err == nil && isFinite(c) && isFinite(d) && c > 0 && d > 0 {
					maxCharge, maxDischarge, limitsKnown = c, d, true
				}
			}
			if !limitsKnown {
				site.log.DEBUG.Printf("battery dispatch: %s power limits unknown, assuming %dW", deviceTitleOrName(dev), dispatchDefaultPower)
			}

			// NOTE: the configured charge and discharge limits don't tell AC and battery (DC) power apart.
			// Assumed: a controlled battery's limits are AC limits, its battery discharges at the AC discharge
			// limit and stores any amount of its own pv. An uncontrolled hybrid charges from its own pv only,
			// its AC limit is the discharge limit and its battery stores up to the larger of both limits.
			// Done properly this needs four configured values: AC min and max, battery (DC) min and max power.
			minAC, maxAC, minDC, maxDC := -maxCharge, maxDischarge, math.Inf(-1), maxDischarge
			if ctrls[i] == nil {
				minAC = 0
				if limitsKnown {
					minDC = -max(maxCharge, maxDischarge)
				}
			}

			b = newDispatchBattery(site.log, m, directedMode(mode, direction), ctrls[i] != nil, capacity, minAC, maxAC, minDC, maxDC, pv)
			if ctrls[i] != nil {
				b.minPower = ctrls[i].MinBatteryPower()
			}

			// only the batteries in the forced direction take up the grid headroom
			if direction != api.BatteryNormal && b.mode != direction {
				p := b.preferred()
				b.minAC, b.maxAC = p, p
			}
		}

		site.log.DEBUG.Printf("battery dispatch: %v", b)

		bb = append(bb, b)
		idx = append(idx, i)
	}

	// the uncontrolled batteries are not set, they take whatever is left
	total := dispatchTotal(bb, direction, low, high, maxImport, maxExport)
	site.log.DEBUG.Printf("battery dispatch: %s, consumption %.0f..%.0fW, grid %.0f..%.0fW, total %.0fW", direction, low, high, maxExport, maxImport, total)

	dispatched := make(map[string]bool)

	for k, p := range dispatchBatteryPower(bb, total) {
		i := idx[k]
		if ctrls[i] == nil {
			continue
		}

		// also after an error, so the battery is stopped once it leaves the dispatch
		dispatched[site.batteryMeters[i].Config().Name] = true

		if err := ctrls[i].SetBatteryPower(p); err != nil {
			if !errors.Is(err, api.ErrNotAvailable) {
				site.log.ERROR.Printf("battery dispatch: %s setpoint: %v", bb[k].name, err)
			}
			continue
		}

		site.log.DEBUG.Printf("battery dispatch: %s AC power setpoint %.0fW", bb[k].name, p)
	}

	return dispatched
}
