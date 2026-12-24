package core

import (
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/evcc-io/evcc/api"
	"github.com/evcc-io/evcc/core/types"
	"github.com/evcc-io/evcc/util"
	"github.com/evcc-io/evcc/util/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

var testLog = util.NewLogger("test")

// measurement returns a battery measurement, a capacity of 0 is unknown
func measurement(soc, minSoc, maxSoc, capacity float64) types.Measurement {
	m := types.Measurement{Soc: &soc, MinSoc: &minSoc, MaxSoc: &maxSoc}
	if capacity > 0 {
		m.Capacity = &capacity
	}
	return m
}

func TestDispatchBatteryPower(t *testing.T) {
	normal := api.BatteryNormal

	// the uncontrolled battery charges from its own pv only
	uncontrolled := func(soc, pv float64) dispatchBattery {
		return newDispatchBattery(testLog, measurement(soc, 10, 100, 10), normal, false, 10, 0, 5000, math.Inf(-1), 5000, pv)
	}
	controlled := func(soc, pv float64, mode api.BatteryMode) dispatchBattery {
		return newDispatchBattery(testLog, measurement(soc, 10, 100, 5), mode, true, 5, -1500, 800, math.Inf(-1), 800, pv)
	}
	controlledMaxSoc90 := func(soc, pv float64) dispatchBattery {
		return newDispatchBattery(testLog, measurement(soc, 10, 90, 5), normal, true, 5, -1500, 800, math.Inf(-1), 800, pv)
	}
	withMinPower := func(b dispatchBattery, p float64) dispatchBattery {
		b.minPower = p
		return b
	}

	for _, tc := range []struct {
		name  string
		reg   dispatchBattery
		bb    []dispatchBattery
		total float64
		res   []float64
	}{
		{"equal soc: discharge shared by capacity", uncontrolled(55, 0), []dispatchBattery{controlled(55, 0, normal)}, 900, []float64{300}},
		{"equal soc: charge from the uncontrolled battery's pv", uncontrolled(55, 1000), []dispatchBattery{controlled(55, 0, normal)}, 400, []float64{-200}},
		{"no consumption", uncontrolled(55, 0), []dispatchBattery{controlled(55, 0, normal)}, 0, []float64{0}},
		// scaled soc 0.5 and 0.6, mean 0.533: factors 6.67 and 8.33
		{"controlled fuller: discharges more", uncontrolled(55, 0), []dispatchBattery{controlled(64, 0, normal)}, 900, []float64{500}},
		{"controlled emptier: no discharge", uncontrolled(64, 0), []dispatchBattery{controlled(46, 0, normal)}, 900, []float64{0}},
		// factors 3.33 and 10
		{"controlled emptier: charges more", uncontrolled(64, 1500), []dispatchBattery{controlled(46, 0, normal)}, 300, []float64{-900}},
		{
			"uncontrolled output limited: controlled takes the rest",
			newDispatchBattery(testLog, measurement(55, 10, 100, 10), normal, false, 10, 0, 500, math.Inf(-1), 500, 0),
			[]dispatchBattery{controlled(55, 0, normal)}, 900, []float64{400},
		},
		{"uncontrolled empty: controlled covers the consumption", uncontrolled(10, 0), []dispatchBattery{controlled(65, 0, normal)}, 900, []float64{800}},
		{"uncontrolled at max soc: controlled takes the surplus", uncontrolled(99, 1500), []dispatchBattery{controlled(50, 0, normal)}, 300, []float64{-1200}},
		// at 100% above its max soc the uncontrolled battery is expected to discharge at max power
		{
			"uncontrolled at 100% above max soc: controlled charges at max power",
			newDispatchBattery(testLog, measurement(100, 10, 90, 10), normal, false, 10, 0, 5000, math.Inf(-1), 5000, 1500),
			[]dispatchBattery{controlled(50, 0, normal)}, 300, []float64{-1500},
		},
		{"uncontrolled at 100% with max soc 100%: own pv passes", uncontrolled(100, 1500), []dispatchBattery{controlled(50, 0, normal)}, 300, []float64{-1200}},
		{
			"uncontrolled in holdcharge: controlled takes the surplus",
			newDispatchBattery(testLog, measurement(50, 10, 100, 10), api.BatteryHoldCharge, false, 10, 0, 7000, math.Inf(-1), 7000, 2000),
			[]dispatchBattery{controlled(50, 0, normal)}, 500, []float64{-1500},
		},
		{
			"uncontrolled charge limit: pv beyond goes to the controlled battery",
			newDispatchBattery(testLog, measurement(55, 10, 100, 10), normal, false, 10, 0, 5000, -500, 5000, 1500),
			[]dispatchBattery{controlled(55, 0, normal)}, 400, []float64{-600},
		},
		{"uncontrolled nearly full: controlled charges at max power", uncontrolled(95, 3500), []dispatchBattery{controlled(50, 0, normal)}, 500, []float64{-1500}},
		// the uncontrolled battery's share of the surplus would be AC charging
		{"own pv beyond consumption is stored", uncontrolled(55, 0), []dispatchBattery{controlled(55, 1000, normal)}, 300, []float64{300}},
		{"own pv beyond max discharge is stored", uncontrolled(55, 0), []dispatchBattery{controlled(55, 1000, normal)}, 1300, []float64{800}},
		{"holddischarge passes own pv through", uncontrolled(50, 0), []dispatchBattery{controlled(65, 200, api.BatteryHoldDischarge)}, 900, []float64{200}},
		{"holddischarge allows charge", uncontrolled(64, 1500), []dispatchBattery{controlled(46, 0, api.BatteryHoldDischarge)}, 300, []float64{-900}},
		{"holdcharge passes own pv through", uncontrolled(64, 1600), []dispatchBattery{controlled(46, 400, api.BatteryHoldCharge)}, 800, []float64{400}},
		{"unknown mode treated as normal", uncontrolled(55, 0), []dispatchBattery{controlled(55, 0, api.BatteryUnknown)}, 900, []float64{300}},
		{
			"assumed capacity: equal weights",
			newDispatchBattery(testLog, measurement(55, 10, 100, 0), normal, false, 5, 0, 5000, math.Inf(-1), 5000, 0),
			[]dispatchBattery{controlled(55, 0, normal)}, 900, []float64{450},
		},
		{
			// 55% of 10..100 and 60% of 20..100 are both 0.5, usable capacities 9 and 4 kWh
			"usable capacity respects different limits",
			uncontrolled(55, 0),
			[]dispatchBattery{newDispatchBattery(testLog, measurement(60, 20, 100, 5), normal, true, 5, -1500, 800, math.Inf(-1), 800, 0)}, 900, []float64{276.9},
		},
		{"at max soc: own pv passed through", uncontrolled(90, 0), []dispatchBattery{controlledMaxSoc90(90, 300)}, 200, []float64{300}},
		// 300 pv + half of the 500W discharge the AC limit leaves
		{"above max soc: discharged on top of curtailed pv", uncontrolled(95, 0), []dispatchBattery{controlledMaxSoc90(95, 300)}, 300, []float64{550}},
		{"full: discharged at max power even if exported", uncontrolled(100, 2000), []dispatchBattery{controlledMaxSoc90(100, 0)}, 1100, []float64{800}},
		{"full with max soc 100%: not discharged", uncontrolled(100, 2000), []dispatchBattery{controlled(100, 0, normal)}, 1100, []float64{0}},
		{
			// its preferred discharge goes into the controlled battery, regulating to zero grid it covers that charge
			"uncontrolled above max soc: discharges into the controlled battery",
			newDispatchBattery(testLog, measurement(100, 10, 90, 12), normal, false, 12, 0, 5500, math.Inf(-1), 5500, 0),
			[]dispatchBattery{controlled(55, 0, normal)}, 900, []float64{-1500, 2400},
		},
		{
			// evcc cannot override the hold, the controlled battery covers what it can
			"uncontrolled above max soc in holddischarge: not counted as discharging",
			newDispatchBattery(testLog, measurement(100, 10, 90, 12), api.BatteryHoldDischarge, false, 12, 0, 5500, math.Inf(-1), 5500, 0),
			[]dispatchBattery{controlled(55, 0, normal)}, 900, []float64{800},
		},
		{
			"full in holddischarge: discharged at max power",
			uncontrolled(100, 0),
			[]dispatchBattery{newDispatchBattery(testLog, measurement(100, 10, 90, 5), api.BatteryHoldDischarge, true, 5, -1500, 800, math.Inf(-1), 800, 300)}, 300, []float64{800},
		},
		{"full with max soc 100% in holddischarge: own pv only", uncontrolled(100, 0), []dispatchBattery{controlled(100, 300, api.BatteryHoldDischarge)}, 300, []float64{300}},
		{"below min power: stopped", uncontrolled(55, 0), []dispatchBattery{withMinPower(controlled(55, 0, normal), 100)}, 200, []float64{0}},
		{"charge below min power: stopped", uncontrolled(55, 500), []dispatchBattery{withMinPower(controlled(55, 0, normal), 100)}, 300, []float64{0}},
		{"above min power: runs", uncontrolled(55, 0), []dispatchBattery{withMinPower(controlled(55, 0, normal), 100)}, 360, []float64{120}},
		{
			// 92 each would both be below min power
			"three batteries: small consumption runs one inverter",
			uncontrolled(50, 0),
			[]dispatchBattery{withMinPower(controlled(65, 0, normal), 100), withMinPower(controlled(65, 0, normal), 100)}, 200, []float64{0, 169.2},
		},
		{
			"three batteries: equal soc shared",
			uncontrolled(55, 0),
			[]dispatchBattery{withMinPower(controlled(55, 0, normal), 100), withMinPower(controlled(55, 0, normal), 100)}, 1200, []float64{300, 300},
		},
		{
			// scaled soc 0.5, 0.6 and 0.4, the fuller controlled battery's share of 1000 exceeds its max discharge
			"three batteries: beyond max power to the others",
			uncontrolled(55, 0),
			[]dispatchBattery{controlled(64, 0, normal), controlled(46, 0, normal)}, 2000, []float64{800, 0},
		},
		{
			"three batteries: emptier charges more",
			uncontrolled(55, 2000),
			[]dispatchBattery{controlled(54, 0, normal), controlled(56, 0, normal)}, 800, []float64{-333.3, -266.7},
		},
		{
			// the pinned battery charges 1000W from the grid, without soc it is not balanced
			"pinned battery keeps its power",
			uncontrolled(55, 0),
			[]dispatchBattery{controlled(55, 0, normal), pinnedDispatchBattery(testLog, types.Measurement{}, api.BatteryCharge, 5, 0, -1000)}, 900, []float64{633.3, -1000},
		},
		{
			"three batteries: held battery's share goes to the others",
			uncontrolled(55, 0),
			[]dispatchBattery{controlled(60, 0, api.BatteryHoldDischarge), controlled(55, 0, normal)}, 1200, []float64{0, 400},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dispatched := append(slices.Clone(tc.bb), tc.reg)

			res := dispatchBatteryPower(dispatched, tc.total)
			for i := range tc.res {
				assert.InDelta(t, tc.res[i], res[i], 1, "battery %d", i)
			}
		})
	}
}

func TestNewDispatchBattery(t *testing.T) {
	controlled := func(soc, pv float64, mode api.BatteryMode) dispatchBattery {
		return newDispatchBattery(testLog, measurement(soc, 10, 90, 5), mode, true, 5, -1500, 800, math.Inf(-1), 800, pv)
	}

	for _, tc := range []struct {
		name                    string
		b                       dispatchBattery
		scaled                  float64
		minAC, maxAC, preferred float64
		targetCharge            float64
	}{
		{"normal", controlled(50, 200, api.BatteryNormal), 0.5, -1500, 800, 200, 0},
		{"holddischarge passes pv", controlled(50, 200, api.BatteryHoldDischarge), 0.5, -1500, 200, 200, 0},
		{"holdcharge passes pv", controlled(50, 200, api.BatteryHoldCharge), 0.5, 200, 800, 200, 0},
		{"below min soc charges", controlled(5, 200, api.BatteryNormal), -0.0625, -1500, -650, -650, 850},
		{"at 0% at max charge", controlled(0, 200, api.BatteryNormal), -0.125, -1500, -1500, -1500, 1700},
		{"below min soc in holdcharge charges", controlled(5, 200, api.BatteryHoldCharge), -0.0625, -650, -650, -650, 850},
		{"above max soc in holddischarge discharges", controlled(95, 300, api.BatteryHoldDischarge), 1.0625, 550, 550, 550, -250},
		{"above max soc discharges", controlled(95, 300, api.BatteryNormal), 1.0625, 550, 800, 550, -250},
		{"at 100% at max power", controlled(100, 300, api.BatteryNormal), 1.125, 800, 800, 800, -500},
		{"pv beyond max discharge", controlled(50, 1000, api.BatteryNormal), 0.5, -1500, 800, 800, 0},
		{"charge at max charge, pv ignored", controlled(50, 200, api.BatteryCharge), 0.5, -1500, 0, -1500, 1700},
		{"charge below min soc", controlled(5, 200, api.BatteryCharge), -0.0625, -1500, -650, -1500, 1700},
		{"discharge at max discharge, pv ignored", controlled(50, 200, api.BatteryDischarge), 0.5, 0, 800, 800, -600},
		{"discharge with pv beyond max discharge", controlled(50, 1000, api.BatteryDischarge), 0.5, 0, 800, 800, 0},
		{"discharge above max soc", controlled(95, 300, api.BatteryDischarge), 1.0625, 550, 800, 800, -500},
		{"at 0% with min soc 0%: not charged", newDispatchBattery(testLog, measurement(0, 0, 80, 5), api.BatteryNormal, true, 5, -1500, 800, math.Inf(-1), 800, 200), 0, -1500, 200, 200, 0},
		{"at 100% with max soc 100%: not discharged", newDispatchBattery(testLog, measurement(100, 20, 100, 5), api.BatteryNormal, true, 5, -1500, 800, math.Inf(-1), 800, 300), 1, 300, 800, 300, 0},
		{"max soc above 100%: not discharged", newDispatchBattery(testLog, measurement(100, 20, 120, 4), api.BatteryNormal, true, 4, -1500, 800, math.Inf(-1), 800, 300), 0.8, -1500, 800, 300, 0},
		{"uncontrolled above max soc: prefers to discharge", newDispatchBattery(testLog, measurement(100, 10, 90, 5), api.BatteryNormal, false, 5, 0, 5500, math.Inf(-1), 5500, 0), 1.125, 0, 5500, 5500, -5500},
		{"uncontrolled above max soc in holddischarge: not discharged", newDispatchBattery(testLog, measurement(100, 10, 90, 5), api.BatteryHoldDischarge, false, 5, 0, 5500, math.Inf(-1), 5500, 0), 1.125, 0, 0, 0, 0},
		{"uncontrolled below min soc in holdcharge: not charged", newDispatchBattery(testLog, measurement(5, 10, 90, 5), api.BatteryHoldCharge, false, 5, 0, 3000, -3000, 3000, 1000), -0.0625, 1000, 1000, 1000, 0},
		{"at 0% at the battery charge limit", newDispatchBattery(testLog, measurement(0, 10, 90, 5), api.BatteryNormal, true, 5, -1500, 800, -1000, 800, 200), -0.125, -800, -800, -800, 1000},
		{"at 100% at the battery discharge limit", newDispatchBattery(testLog, measurement(100, 10, 90, 5), api.BatteryNormal, true, 5, -1500, 3000, math.Inf(-1), 500, 300), 1.125, 800, 800, 800, -500},
		{"hybrid below min soc prefers to store its pv", newDispatchBattery(testLog, measurement(5, 10, 90, 5), api.BatteryNormal, false, 5, 0, 3000, -2000, 3000, 1000), -0.0625, 0, 1000, 500, 500},
		{"hybrid: own pv on top of discharge", newDispatchBattery(testLog, measurement(50, 10, 90, 5), api.BatteryNormal, false, 5, 0, 7000, -3000, 3000, 4000), 0.5, 1000, 7000, 4000, 0},
		{"hybrid: AC limit", newDispatchBattery(testLog, measurement(50, 10, 90, 5), api.BatteryNormal, false, 5, 0, 5000, -3000, 3000, 4000), 0.5, 1000, 5000, 4000, 0},
		{"hybrid in holddischarge: own pv only", newDispatchBattery(testLog, measurement(50, 10, 90, 5), api.BatteryHoldDischarge, false, 5, 0, 7000, -3000, 3000, 4000), 0.5, 1000, 4000, 4000, 0},
		{"pv beyond the battery charge limit passes", newDispatchBattery(testLog, measurement(50, 10, 90, 5), api.BatteryNormal, false, 5, 0, 5000, -3000, 5000, 4000), 0.5, 1000, 5000, 4000, 0},
		{"pv beyond the charge limit and max discharge", newDispatchBattery(testLog, measurement(50, 10, 90, 5), api.BatteryNormal, false, 5, 0, 5000, -3000, 5000, 7000), 0.5, 4000, 5000, 5000, 0},
		{"pv beyond the charge limit in holddischarge", newDispatchBattery(testLog, measurement(50, 10, 90, 5), api.BatteryHoldDischarge, false, 5, 0, 5000, -3000, 5000, 4000), 0.5, 1000, 4000, 4000, 0},
		{"charges from own pv only", newDispatchBattery(testLog, measurement(50, 10, 90, 5), api.BatteryNormal, false, 5, 0, 800, math.Inf(-1), 800, 300), 0.5, 0, 800, 300, 0},
		{"charges from own pv only, full", newDispatchBattery(testLog, measurement(95, 10, 90, 5), api.BatteryNormal, false, 5, 0, 800, math.Inf(-1), 800, 300), 1.0625, 300, 800, 550, -250},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := tc.b
			assert.InDelta(t, tc.scaled, b.scaledSoc, 1e-9, "scaled")
			assert.Equal(t, tc.minAC, b.minAC, "min")
			assert.Equal(t, tc.maxAC, b.maxAC, "max")
			assert.Equal(t, tc.preferred, b.preferred(), "preferred")
			assert.Equal(t, tc.targetCharge, b.targetCharge, "target charge")
			assert.InDelta(t, 4.0, b.usableCapacity, 1e-9, "usable capacity")
		})
	}

	// unknown soc limits
	b := newDispatchBattery(testLog, types.Measurement{Soc: new(50.0)}, api.BatteryNormal, true, 3, -1500, 800, math.Inf(-1), 800, 0)
	assert.Equal(t, 3.0, b.usableCapacity)
	assert.Equal(t, 0.5, b.scaledSoc)
}

func TestMeasuredCapacity(t *testing.T) {
	for _, c := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		_, ok := measuredCapacity(measurement(50, 0, 100, c))
		assert.False(t, ok, "capacity %v", c)
	}

	c, ok := measuredCapacity(measurement(50, 0, 100, 4))
	assert.True(t, ok)
	assert.Equal(t, 4.0, c)
}

func TestNewDispatchBatteryInvalidSocLimits(t *testing.T) {
	m := types.Measurement{Soc: new(50.0), MinSoc: new(math.NaN()), MaxSoc: new(90.0)}
	b := newDispatchBattery(testLog, m, api.BatteryNormal, true, 3, -1500, 800, math.Inf(-1), 800, 0)
	assert.Equal(t, 0.5, b.scaledSoc)
	assert.Equal(t, 3.0, b.usableCapacity)
}

func TestDispatchBatteryString(t *testing.T) {
	b := newDispatchBattery(testLog, measurement(95, 10, 90, 5), api.BatteryNormal, true, 5, -1500, 800, math.Inf(-1), 800, 300)
	b.name = "battery"
	assert.Equal(t, "battery (normal): soc 106%, capacity 4.0kWh, pv 300W, target charge -250W, ac 550..800W", b.String())
}

func TestConsumptionPercentile(t *testing.T) {
	record := func(vals ...float64) *Site {
		site := &Site{}
		now := time.Now()
		for i, p := range vals {
			site.recordConsumption(now.Add(time.Duration(i)*time.Minute), p, math.Inf(1), math.Inf(-1))
		}
		return site
	}

	low, high := (&Site{}).consumptionPercentiles()
	assert.Zero(t, low)
	assert.Zero(t, high)

	// invalid samples are not recorded
	site := &Site{}
	site.recordConsumption(time.Now(), math.NaN(), 0, 0)
	site.recordConsumption(time.Now(), math.Inf(-1), 0, 0)
	site.recordConsumption(time.Now(), -100, 0, 0)
	site.recordConsumption(time.Now(), 100, math.NaN(), 0)
	site.recordConsumption(time.Now(), 100, 0, math.NaN())
	assert.Empty(t, site.consumptionWindow)

	// samples older than the window are dropped
	site = record(900, 300, 2500, 400, 350, 800, 600, 500, 700, 450, 3000, 650)
	assert.Len(t, site.consumptionWindow, 11)

	low, high = site.windowPercentiles(func(s consumptionSample) float64 { return s.power })
	assert.Equal(t, 350.0, low)
	assert.Equal(t, 2500.0, high)

	// at most the max lag from the latest 650W
	low, high = site.consumptionPercentiles()
	assert.Equal(t, 350.0, low)
	assert.Equal(t, 650.0+dispatchMaxLag, high)

	site = record(0, 0, 0, 200, 300)
	low, high = site.consumptionPercentiles()
	assert.Zero(t, low)
	assert.Equal(t, 300.0, high)

	// the latest sample beyond the percentiles acts at once
	site = record(900, 300, 2500, 400, 350, 800, 600, 500, 700, 450, 3000, 650, 4000)
	low, high = site.consumptionPercentiles()
	assert.Equal(t, 4000.0, high)
	assert.Equal(t, 4000.0-dispatchMaxLag, low, "low follows a load increase")

	site = record(900, 300, 2500, 400, 350, 800, 600, 500, 700, 450, 3000, 650, 100)
	low, high = site.consumptionPercentiles()
	assert.Equal(t, 100.0, low)
	assert.Equal(t, 100.0+dispatchMaxLag, high, "high follows a load drop")
}

func TestDispatchTotal(t *testing.T) {
	// preferred 200 and 800W own pv
	bb := []dispatchBattery{
		newDispatchBattery(testLog, measurement(55, 10, 100, 5), api.BatteryNormal, true, 5, -1500, 800, math.Inf(-1), 800, 200),
		newDispatchBattery(testLog, measurement(55, 10, 100, 10), api.BatteryNormal, false, 10, 0, 5800, math.Inf(-1), 5800, 800),
	}

	normal := func(low, high float64) float64 {
		return dispatchTotal(bb, api.BatteryNormal, low, high, 1000, -1000)
	}

	// grid limits don't act in normal mode
	assert.Equal(t, 1500.0, normal(1500, 2500), "deficit: low consumption")
	assert.Equal(t, 600.0, normal(300, 600), "surplus: high consumption")
	assert.Equal(t, 1000.0, normal(300, 1800), "fluctuating: preferred")

	// below min soc charging 850W of the 200W pv and 1500W AC charge, preferred -650W, preferred 150W together
	bb[0] = newDispatchBattery(testLog, measurement(5, 10, 100, 5), api.BatteryNormal, true, 5, -1500, 800, math.Inf(-1), 800, 200)
	assert.Equal(t, 1500.0, normal(1500, 2500), "deficit: the other covers the target charge too")
	assert.Equal(t, []float64{-650, 2150}, dispatchBatteryPower(bb, 1500))
	assert.Equal(t, 100.0, normal(0, 100), "surplus: high consumption")

	// above max soc discharging 250W next to its 300W pv, preferred 550W, into a battery that can take it
	full := []dispatchBattery{
		newDispatchBattery(testLog, measurement(95, 10, 90, 5), api.BatteryNormal, true, 5, -1500, 800, math.Inf(-1), 800, 300),
		newDispatchBattery(testLog, measurement(50, 10, 100, 5), api.BatteryNormal, true, 5, -1500, 800, math.Inf(-1), 800, 0),
	}
	assert.Equal(t, 300.0, dispatchTotal(full, api.BatteryNormal, 100, 300, 1000, -1000), "surplus: target discharge to the other")
	assert.Equal(t, []float64{550, -250}, dispatchBatteryPower(full, 300))
}

func TestDispatchTotalForced(t *testing.T) {
	inf := math.Inf(1)

	// charging -1500..0W next to a battery pinned charging 1000W
	charge := []dispatchBattery{
		newDispatchBattery(testLog, measurement(50, 10, 100, 5), api.BatteryCharge, true, 5, -1500, 800, math.Inf(-1), 800, 200),
		pinnedDispatchBattery(testLog, types.Measurement{}, api.BatteryCharge, 5, 0, -1000),
	}

	for _, tc := range []struct {
		name      string
		maxImport float64
		res       float64
	}{
		{"unlimited: max charge", inf, -2500},
		{"limit beyond max charge", 4000, -2500},
		{"limit within charge range", 2500, -1500},
		{"over limit: stopped", 500, -1000},
	} {
		assert.Equal(t, tc.res, dispatchTotal(charge, api.BatteryCharge, 500, 1000, tc.maxImport, -inf), "charge: "+tc.name)
	}

	// discharging 0..800W
	discharge := []dispatchBattery{
		newDispatchBattery(testLog, measurement(50, 10, 100, 5), api.BatteryDischarge, true, 5, -1500, 800, math.Inf(-1), 800, 200),
	}

	for _, tc := range []struct {
		name      string
		maxExport float64
		res       float64
	}{
		{"unlimited: max discharge", -inf, 800},
		{"limit beyond max discharge", -600, 800},
		{"limit within discharge range", -200, 500},
		{"import required: stopped", 400, 0},
	} {
		assert.Equal(t, tc.res, dispatchTotal(discharge, api.BatteryDischarge, 300, 1000, inf, tc.maxExport), "discharge: "+tc.name)
	}
}

func TestDispatchDirection(t *testing.T) {
	const (
		normal    = api.BatteryNormal
		hold      = api.BatteryHoldDischarge
		charge    = api.BatteryCharge
		discharge = api.BatteryDischarge
	)

	for _, tc := range []struct {
		modes []api.BatteryMode
		res   api.BatteryMode
	}{
		{nil, normal},
		{[]api.BatteryMode{normal, hold}, normal},
		{[]api.BatteryMode{charge}, charge},
		{[]api.BatteryMode{charge, hold, normal}, charge},
		{[]api.BatteryMode{discharge, api.BatteryHoldCharge}, discharge},
		{[]api.BatteryMode{charge, discharge}, normal},
	} {
		assert.Equal(t, tc.res, dispatchDirection(tc.modes), "%v", tc.modes)
	}

	assert.Equal(t, charge, directedMode(charge, charge))
	assert.Equal(t, normal, directedMode(charge, normal))
	assert.Equal(t, normal, directedMode(discharge, charge))
	assert.Equal(t, hold, directedMode(hold, charge))
}

func TestGridLimits(t *testing.T) {
	inf := math.Inf(1)

	for _, tc := range []struct {
		name                 string
		exportLimit          float64
		circuit              bool
		meterless            bool
		maxPower, maxCurrent float64
		currents             []float64
		maxImport, maxExport float64
	}{
		{name: "unlimited", maxImport: inf, maxExport: -inf},
		{name: "export limit", exportLimit: 4000, maxImport: inf, maxExport: -4000},
		{name: "circuit power", circuit: true, maxPower: 10000, maxImport: 10000, maxExport: -inf},
		{name: "meterless circuit ignored", circuit: true, meterless: true, maxPower: 10000, maxCurrent: 25, currents: []float64{10, 20, -5}, maxImport: inf, maxExport: -inf},
		// import headroom 5A on L2, export headroom 20A on L3 from 3000W
		{name: "phase currents", circuit: true, maxCurrent: 25, currents: []float64{10, 20, -5}, maxImport: 4150, maxExport: -1600},
		{name: "phase currents within power limits", circuit: true, exportLimit: 1000, maxPower: 4000, maxCurrent: 25, currents: []float64{10, 20, -5}, maxImport: 4000, maxExport: -1000},
		{name: "over current: discharge", circuit: true, maxCurrent: 16, currents: []float64{20, 0, 0}, maxImport: 2080, maxExport: -680},
		{name: "phase currents unknown", circuit: true, maxPower: 10000, maxCurrent: 25, maxImport: 10000, maxExport: -inf},
		{name: "invalid phase current", circuit: true, maxCurrent: 25, currents: []float64{10, math.NaN(), 0}, maxImport: inf, maxExport: -inf},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := &Site{log: testLog, gridExportLimit: tc.exportLimit}

			if tc.circuit {
				circuit := api.NewMockCircuit(gomock.NewController(t))
				circuit.EXPECT().HasMeter().Return(!tc.meterless).AnyTimes()
				circuit.EXPECT().EffectiveMaxPower().Return(tc.maxPower).AnyTimes()
				circuit.EXPECT().GetMaxCurrent().Return(tc.maxCurrent).AnyTimes()
				site.circuit = circuit
			}

			maxImport, maxExport := site.gridLimits(3000, tc.currents)
			assert.Equal(t, tc.maxImport, maxImport, "import")
			assert.Equal(t, tc.maxExport, maxExport, "export")
		})
	}
}

func TestGridLimitPercentiles(t *testing.T) {
	site := &Site{}
	now := time.Now()
	for i, p := range []float64{4000, 3000, 9000, 5000, 6000} {
		site.recordConsumption(now.Add(time.Duration(i)*time.Second), 500, p, -p)
	}
	site.recordConsumption(now.Add(time.Minute), 500, math.Inf(1), math.Inf(-1))

	// the narrow end: low percentile of import, high percentile of export
	maxImport, maxExport := site.gridLimitPercentiles()
	assert.Equal(t, 3000.0, maxImport)
	assert.Equal(t, -3000.0, maxExport)

	// a latest sample beyond, e.g. a phase over its current limit, acts at once
	site.recordConsumption(now.Add(2*time.Minute), 500, 1000, 200)
	maxImport, maxExport = site.gridLimitPercentiles()
	assert.Equal(t, 1000.0, maxImport)
	assert.Equal(t, 200.0, maxExport)
}

type dispatchMeter struct {
	api.Meter
	pv, minPower float64
	set          []float64
	err          error
}

func (m *dispatchMeter) SetBatteryPower(power float64) error {
	m.set = append(m.set, power)
	return m.err
}

func (m *dispatchMeter) BatteryPvPower() (float64, error) {
	return m.pv, nil
}

func (m *dispatchMeter) MinBatteryPower() float64 {
	return m.minPower
}

func (m *dispatchMeter) GetPowerLimits() (float64, float64, error) {
	return 1500, 800, nil
}

// pick returns the elements at the given indices
func pick[T any](s []T, idx []int) []T {
	res := make([]T, 0, len(idx))
	for _, i := range idx {
		res = append(res, s[i])
	}
	return res
}

func TestDispatchBatteries(t *testing.T) {
	inf := math.Inf(1)

	// usable capacities 4.5 each for the controlled batteries, 9 and 6 for the average of 5, 10 and 5 kWh,
	// the 800W pv not from a controlled battery is shared by the uncontrolled ones: 480 and 320W
	setup := func(consumption float64) (*Site, *dispatchMeter, *dispatchMeter, *dispatchMeter) {
		ctrl := &dispatchMeter{Meter: &mockMeter{}, pv: 200}
		noSoc := &dispatchMeter{Meter: &mockMeter{}}
		other := &dispatchMeter{Meter: &mockMeter{}}

		site := &Site{
			log:                util.NewLogger("test"),
			batteryMode:        api.BatteryNormal,
			batteryModeApplied: map[string]api.BatteryMode{},
		}
		site.batteryMeters = []config.Device[api.Meter]{
			config.NewStaticDevice[api.Meter](config.Named{Name: "ctrl"}, ctrl),
			config.NewStaticDevice[api.Meter](config.Named{Name: "uncontrolled"}, &mockBatteryPowerLimiter{Meter: &mockMeter{}, charge: 5000, discharge: 5000}),
			config.NewStaticDevice[api.Meter](config.Named{Name: "unknown"}, &mockMeter{}),
			config.NewStaticDevice[api.Meter](config.Named{Name: "nosoc"}, noSoc),
			config.NewStaticDevice[api.Meter](config.Named{Name: "other"}, other),
		}
		site.pvPower = 1000
		site.battery.Devices = []types.Measurement{
			measurement(55, 10, 100, 5),
			measurement(55, 10, 100, 10),
			measurement(55, 10, 100, 0),
			{},
			measurement(55, 10, 100, 5),
		}
		site.recordConsumption(time.Now(), consumption, inf, -inf)

		return site, ctrl, noSoc, other
	}

	// withGridLimits replaces the window by a single sample
	withGridLimits := func(site *Site, consumption, maxImport, maxExport float64) {
		site.consumptionWindow = nil
		site.recordConsumption(time.Now(), consumption, maxImport, maxExport)
	}

	t.Run("unknown capacity is the average", func(t *testing.T) {
		site, ctrl, noSoc, other := setup(2000)
		site.dispatchBatteries()

		if assert.Len(t, ctrl.set, 1) {
			assert.InDelta(t, 200+1000*4.5/24, ctrl.set[0], 1e-6)
		}
		if assert.Len(t, other.set, 1) {
			assert.InDelta(t, 1000*4.5/24, other.set[0], 1e-6)
		}
		assert.Empty(t, noSoc.set, "no soc")
		assert.True(t, site.batteryDispatched["ctrl"])
	})

	t.Run("no consumption: pv surplus split by capacity", func(t *testing.T) {
		site, ctrl, _, _ := setup(0)
		site.dispatchBatteries()

		if assert.Len(t, ctrl.set, 1) {
			assert.InDelta(t, 200-1000*4.5/24, ctrl.set[0], 1e-6)
		}
	})

	t.Run("no uncontrolled battery: other pv covers consumption", func(t *testing.T) {
		// 800W pv not from the controlled batteries leaves 300W surplus, the emptier battery takes it
		site, ctrl, _, other := setup(500)
		keep := []int{0, 3, 4}
		site.batteryMeters = pick(site.batteryMeters, keep)
		site.battery.Devices = pick(site.battery.Devices, keep)
		site.dispatchBatteries()

		if assert.Len(t, ctrl.set, 1) && assert.Len(t, other.set, 1) {
			assert.InDelta(t, -300, ctrl.set[0]+other.set[0], 1e-6)
		}
	})

	t.Run("uncontrolled battery passes pv beyond its charge limit", func(t *testing.T) {
		// with 300W limits it stores 300W of its 480W pv at most and outputs 300W at most: 180..300W.
		// Its preferred 300W less its 307.5W share of the 820W surplus is below 180W, the others take the 187.5W rest.
		site, ctrl, _, _ := setup(0)
		site.batteryMeters[1] = config.NewStaticDevice[api.Meter](config.Named{Name: "uncontrolled"}, &mockBatteryPowerLimiter{Meter: &mockMeter{}, charge: 300, discharge: 300})
		site.dispatchBatteries()

		if assert.Len(t, ctrl.set, 1) {
			assert.InDelta(t, 200-820*4.5/24-187.5*4.5/15, ctrl.set[0], 1e-6)
		}
	})

	t.Run("uncontrolled battery stores up to the larger limit", func(t *testing.T) {
		// with 300W charge and 5000W discharge limits it is assumed to store all of its 480W pv
		site, ctrl, _, _ := setup(0)
		site.batteryMeters[1] = config.NewStaticDevice[api.Meter](config.Named{Name: "uncontrolled"}, &mockBatteryPowerLimiter{Meter: &mockMeter{}, charge: 300, discharge: 5000})
		site.dispatchBatteries()

		if assert.Len(t, ctrl.set, 1) {
			assert.InDelta(t, 200-1000*4.5/24, ctrl.set[0], 1e-6)
		}
	})

	t.Run("battery without soc passes its pv", func(t *testing.T) {
		// its measured 300W pv is pinned and not shared again with the uncontrolled batteries, 700W remain beyond pv
		site, ctrl, noSoc, _ := setup(2000)
		noSoc.pv = 300
		site.pvPower = 1300
		site.dispatchBatteries()

		if assert.Len(t, ctrl.set, 1) {
			assert.InDelta(t, 200+700*4.5/24, ctrl.set[0], 1e-6)
		}
		assert.Empty(t, noSoc.set)
	})

	t.Run("fluctuating consumption: own pv only", func(t *testing.T) {
		// consumption 800..1200W around the 1000W pv
		site, ctrl, _, _ := setup(1200)
		site.recordConsumption(time.Now(), 800, inf, -inf)
		site.dispatchBatteries()

		if assert.Len(t, ctrl.set, 1) {
			assert.InDelta(t, 200, ctrl.set[0], 1e-6)
		}
	})

	t.Run("charge: max charge without grid limit", func(t *testing.T) {
		// the battery not in charge mode keeps its preferred power
		site, ctrl, _, other := setup(2000)
		site.batteryModeApplied["other"] = api.BatteryCharge
		site.dispatchBatteries()

		assert.Equal(t, []float64{-1500}, other.set)
		assert.Equal(t, []float64{200}, ctrl.set)
	})

	t.Run("charge: grid import limit", func(t *testing.T) {
		// the others cover 1000W, 800W charge reaches 1800W import
		site, ctrl, _, other := setup(2000)
		site.batteryModeApplied["other"] = api.BatteryCharge
		withGridLimits(site, 2000, 1800, -inf)
		site.dispatchBatteries()

		if assert.Len(t, other.set, 1) {
			assert.InDelta(t, -800, other.set[0], 1e-6)
		}
		assert.Equal(t, []float64{200}, ctrl.set)
	})

	t.Run("charge: headroom shared with a forced uncontrolled battery", func(t *testing.T) {
		// the uncontrolled battery charges 2000W from the grid and passes its 480W pv, -1520W pinned,
		// the unknown battery passes 320W, 2500W charge in total reach 3000W import
		site, ctrl, _, _ := setup(500)
		site.batteryModeApplied["ctrl"] = api.BatteryCharge
		site.batteryModeApplied["uncontrolled"] = api.BatteryCharge
		site.battery.Devices[1].Power = -2000
		withGridLimits(site, 500, 3000, -inf)
		site.dispatchBatteries()

		if assert.Len(t, ctrl.set, 1) {
			assert.InDelta(t, -1300, ctrl.set[0], 1e-6)
		}
	})

	t.Run("discharge: grid export limit", func(t *testing.T) {
		// the others feed in 1000W, 100W discharge reach 600W export
		site, ctrl, _, other := setup(500)
		site.batteryModeApplied["other"] = api.BatteryDischarge
		withGridLimits(site, 500, inf, -600)
		site.dispatchBatteries()

		if assert.Len(t, other.set, 1) {
			assert.InDelta(t, 100, other.set[0], 1e-6)
		}
		assert.Equal(t, []float64{200}, ctrl.set)
	})

	t.Run("discharge: max discharge without grid limit", func(t *testing.T) {
		site, _, _, other := setup(500)
		site.batteryModeApplied["other"] = api.BatteryDischarge
		site.dispatchBatteries()

		assert.Equal(t, []float64{800}, other.set)
	})

	t.Run("charge and discharge: normal", func(t *testing.T) {
		site, ctrl, _, other := setup(2000)
		site.batteryModeApplied["ctrl"] = api.BatteryCharge
		site.batteryModeApplied["other"] = api.BatteryDischarge
		site.dispatchBatteries()

		if assert.Len(t, ctrl.set, 1) && assert.Len(t, other.set, 1) {
			assert.InDelta(t, 200+1000*4.5/24, ctrl.set[0], 1e-6)
			assert.InDelta(t, 1000*4.5/24, other.set[0], 1e-6)
		}
	})

	t.Run("nothing controlled", func(t *testing.T) {
		site, ctrl, _, other := setup(1000)
		site.battery.Devices[0].Soc = nil
		site.battery.Devices[4].Soc = nil
		site.dispatchBatteries()

		assert.Empty(t, ctrl.set)
		assert.Empty(t, other.set)
		assert.Empty(t, site.batteryDispatched)
	})

	t.Run("stopped once when leaving the dispatch", func(t *testing.T) {
		site, ctrl, _, _ := setup(2000)
		site.dispatchBatteries()
		require.Len(t, ctrl.set, 1)

		site.battery.Devices[0].Soc = nil
		site.dispatchBatteries()
		site.dispatchBatteries()

		assert.Equal(t, []float64{0}, ctrl.set[1:])
		assert.False(t, site.batteryDispatched["ctrl"])
	})

	t.Run("not stopped when leaving in a forced mode", func(t *testing.T) {
		site, ctrl, _, _ := setup(2000)
		site.dispatchBatteries()
		require.Len(t, ctrl.set, 1)

		site.batteryModeApplied["ctrl"] = api.BatteryCharge
		site.battery.Devices[0].Soc = nil
		site.dispatchBatteries()

		assert.Len(t, ctrl.set, 1)
		assert.False(t, site.batteryDispatched["ctrl"])
	})

	t.Run("stopped without recent consumption", func(t *testing.T) {
		site, ctrl, _, _ := setup(2000)
		site.dispatchBatteries()

		site.consumptionWindow[0].ts = time.Now().Add(-dispatchWindow - time.Second)
		site.dispatchBatteries()

		assert.Equal(t, []float64{0}, ctrl.set[1:])
		assert.Empty(t, site.consumptionWindow)
	})

	t.Run("retried if stopping fails", func(t *testing.T) {
		site, ctrl, _, _ := setup(2000)
		site.dispatchBatteries()

		ctrl.err = errors.New("offline")
		site.battery.Devices[0].Soc = nil
		site.dispatchBatteries()
		assert.True(t, site.batteryDispatched["ctrl"])

		ctrl.err = nil
		site.dispatchBatteries()
		assert.False(t, site.batteryDispatched["ctrl"])
	})
}

func TestDispatchBatteryPowerProperties(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	between := func(lo, hi float64) float64 { return lo + rnd.Float64()*(hi-lo) }
	modes := []api.BatteryMode{api.BatteryNormal, api.BatteryHoldCharge, api.BatteryHoldDischarge, api.BatteryCharge, api.BatteryDischarge}

	for range 10000 {
		bb := make([]dispatchBattery, 1+rnd.IntN(4))
		for i := range bb {
			var maxCharge float64
			if rnd.IntN(3) > 0 {
				maxCharge = between(100, 3000)
			}

			capacity := between(1, 15)
			m := measurement(between(0, 100), between(0, 30), between(70, 100), capacity)
			minDC := math.Inf(-1)
			if rnd.IntN(2) > 0 {
				minDC = -between(100, 3000)
			}

			bb[i] = newDispatchBattery(testLog, m, modes[rnd.IntN(len(modes))], maxCharge > 0, capacity, -maxCharge, between(100, 3000), minDC, between(100, 3000), between(0, 2000))

			switch rnd.IntN(6) {
			case 0:
				bb[i] = pinnedDispatchBattery(testLog, m, api.BatteryCharge, capacity, between(0, 2000), between(-3000, 3000))
			case 1:
				bb[i] = pinnedDispatchBattery(testLog, types.Measurement{}, api.BatteryNormal, capacity, 0, between(0, 2000))
			case 2, 3, 4:
				bb[i].minPower = between(50, 200)
			}
		}

		total := between(-2000, 8000)
		ac := dispatchBatteryPower(bb, total)
		require.Len(t, ac, len(bb))

		var sum, sumMin, sumMax float64
		for i, b := range bb {
			require.True(t, isFinite(ac[i]), "finite")

			// only inverters with min power are stopped, the others share the total
			if b.minPower > 0 && ac[i] == 0 {
				continue
			}

			require.GreaterOrEqual(t, ac[i], b.minAC-1e-6, "min %v", b)
			require.LessOrEqual(t, ac[i], b.maxAC+1e-6, "max %v", b)

			if b.minPower > 0 {
				require.GreaterOrEqual(t, math.Abs(ac[i]), b.minPower-1e-6, "min power %v", b)
			}

			sum += ac[i]
			sumMin += b.minAC
			sumMax += b.maxAC
		}

		require.InDelta(t, max(sumMin, min(sumMax, total)), sum, 1e-6, "total")
	}
}
