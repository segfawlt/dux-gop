//go:build linux

package gops

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
)

const (
	defaultPowerSupplyRoot = "/sys/class/power_supply"
	defaultPowerReadWait   = 100 * time.Millisecond
	defaultPowerMaxStale   = 15 * time.Second
	powerDeadbandW         = 0.05
	maxPlausibleW          = 500.0
)

type batteryReading struct {
	status          string
	hasEnergy       bool
	energyNowUWh    float64
	energyFullUWh   float64
	hasCharge       bool
	chargeNowUAh    float64
	chargeFullUAh   float64
	designVoltageUV float64
	capacity        *float64
	hasPower        bool
	powerGlitch     bool
	powerAmbiguous  bool
	signedWatts     float64
	absWatts        float64
}

func (self *GopsUtil) resolvedPowerRoot() string {
	if self.powerSupplyRoot == "" {
		return defaultPowerSupplyRoot
	}
	return self.powerSupplyRoot
}

func waitForDone(done <-chan struct{}, wait time.Duration) {
	if done == nil || wait <= 0 {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

// GetPower reads /sys/class/power_supply via a single-flight async read so a
// stalled EC or I2C supply never blocks callers or piles up goroutines.
func (self *GopsUtil) GetPower() (*models.PowerInfo, error) {
	root := self.resolvedPowerRoot()
	read := self.powerRead
	if read == nil {
		read = readPowerSupplies
	}
	wait := self.powerReadWait
	if wait <= 0 {
		wait = defaultPowerReadWait
	}
	maxStale := self.powerMaxStale
	if maxStale <= 0 {
		maxStale = defaultPowerMaxStale
	}
	now := self.powerNow
	if now == nil {
		now = time.Now
	}

	self.power.Lock()
	if !self.power.inflight {
		self.power.inflight = true
		done := make(chan struct{})
		self.power.done = done
		go func() {
			info, err := read(root)
			finishedAt := now()
			self.power.Lock()
			self.power.last = clonePowerInfo(info)
			self.power.err = err
			self.power.readAt = finishedAt
			self.power.haveRead = true
			self.power.inflight = false
			self.power.Unlock()
			close(done)
		}()
	}
	done := self.power.done
	self.power.Unlock()

	waitForDone(done, wait)
	checkAt := now()

	self.power.Lock()
	defer self.power.Unlock()
	if !self.power.haveRead || (self.power.last == nil && self.power.err == nil) {
		return &models.PowerInfo{Available: false}, nil
	}
	if self.power.inflight && checkAt.Sub(self.power.readAt) > maxStale {
		return &models.PowerInfo{Available: false}, nil
	}
	return clonePowerInfo(self.power.last), self.power.err
}

func (self *GopsUtil) hasSystemBattery() bool {
	p, err := self.GetPower()
	return err == nil && p != nil && p.Available
}

func isSystemSupplyEntry(root, name string) (dir, typ string, ok bool) {
	if isIgnoredPowerSupplyName(name) {
		return "", "", false
	}
	dir = filepath.Join(root, name)
	if strings.EqualFold(readTrimmed(filepath.Join(dir, "scope")), "Device") {
		return "", "", false
	}
	return dir, readTrimmed(filepath.Join(dir, "type")), true
}

func readPowerSupplies(root string) (*models.PowerInfo, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return &models.PowerInfo{Available: false}, nil
	}

	var batteries []batteryReading
	hasLineOnline := false
	anyLineOnline := false

	for _, entry := range entries {
		dir, typ, ok := isSystemSupplyEntry(root, entry.Name())
		if !ok {
			continue
		}
		switch {
		case strings.EqualFold(typ, "Battery"):
			if bat, ok := readBattery(dir); ok {
				batteries = append(batteries, bat)
			}
		case isLinePowerType(typ):
			switch readTrimmed(filepath.Join(dir, "online")) {
			case "1", "2":
				hasLineOnline = true
				anyLineOnline = true
			case "0":
				hasLineOnline = true
			}
		}
	}

	if len(batteries) == 0 {
		return &models.PowerInfo{Available: false}, nil
	}

	info := &models.PowerInfo{
		Available: true,
		Capacity:  aggregateCapacity(batteries),
	}
	if hasLineOnline {
		info.ACOnline = new(anyLineOnline)
	}

	info.State, info.Watts = aggregateStateAndPower(batteries, info.ACOnline)
	return info, nil
}

func isIgnoredPowerSupplyName(name string) bool {
	lower := strings.ToLower(name)
	for _, token := range []string{
		"wacom",
		"source-psy",
		"source_psy",
		"bluez-battery",
		"bluez_battery",
		"controller-battery",
		"controller_battery",
		"joycon",
		"steam-controller",
		"steam_controller",
		"apple_mfi_fastcharge",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return strings.HasPrefix(lower, "hid-") || strings.HasPrefix(lower, "hidpp_")
}

func isLinePowerType(typ string) bool {
	switch strings.ToUpper(typ) {
	case "MAINS", "USB", "USB_DCP", "USB_CDP", "USB_ACA", "USB_C", "USB_PD", "USB_PD_DRP", "BRICKID", "WIRELESS":
		return true
	default:
		return false
	}
}

func readBattery(dir string) (batteryReading, bool) {
	if readTrimmed(filepath.Join(dir, "present")) == "0" {
		return batteryReading{}, false
	}

	b := batteryReading{
		status: readTrimmed(filepath.Join(dir, "status")),
	}

	if en, ok := readNonNegFloat(filepath.Join(dir, "energy_now")); ok {
		if ef, ok := readPosFloat(filepath.Join(dir, "energy_full")); ok {
			b.hasEnergy = true
			b.energyNowUWh = en
			b.energyFullUWh = ef
		}
	}

	if cn, ok := readNonNegFloat(filepath.Join(dir, "charge_now")); ok {
		if cf, ok := readPosFloat(filepath.Join(dir, "charge_full")); ok {
			b.hasCharge = true
			b.chargeNowUAh = cn
			b.chargeFullUAh = cf
		}
	}

	if !b.hasEnergy && b.hasCharge {
		if designV, ok := readFirstPosFloat(dir, "voltage_min_design", "voltage_max_design"); ok {
			b.designVoltageUV = designV
		}
	}

	if !b.hasEnergy && !b.hasCharge {
		if capVal, ok := readFiniteFloat(filepath.Join(dir, "capacity")); ok {
			b.capacity = new(clamp(capVal, 0, 100))
		}
	}

	activeState := strings.EqualFold(b.status, "Charging") || strings.EqualFold(b.status, "Discharging")
	skipZero := !strings.EqualFold(b.status, "Full") && !strings.EqualFold(b.status, "Not charging")
	pRaw, pOk := readFirstFiniteFloat(dir, skipZero, "power_now", "power_avg")
	if pOk && (!skipZero || pRaw != 0) {
		applyBatteryWatts(&b, pRaw/1e6)
	} else {
		cRaw, cOk := readFirstFiniteFloat(dir, skipZero, "current_now", "current_avg")
		switch {
		case cOk && (cRaw != 0 || !pOk):
			if liveV, vOk := readFirstPosFloat(dir, "voltage_now", "voltage_avg"); vOk {
				applyBatteryWatts(&b, (cRaw*liveV)/1e12)
			}
		case pOk && (cOk || !activeState):
			applyBatteryWatts(&b, 0)
		}
	}

	return b, true
}

func applyBatteryWatts(b *batteryReading, rawWatts float64) {
	if math.Abs(rawWatts) > maxPlausibleW {
		b.powerGlitch = true
		return
	}
	b.hasPower = true
	b.absWatts = math.Abs(rawWatts)
	switch {
	case strings.EqualFold(b.status, "Charging"):
		b.signedWatts = b.absWatts
	case strings.EqualFold(b.status, "Discharging"):
		b.signedWatts = -b.absWatts
	case strings.EqualFold(b.status, "Full"), strings.EqualFold(b.status, "Not charging"):
		if rawWatts < -powerDeadbandW {
			// Signed drivers report active discharge as negative power or current
			// even while status stays Full or Not charging.
			b.signedWatts = rawWatts
			return
		}
		if b.absWatts > powerDeadbandW {
			b.powerGlitch = true
			return
		}
		b.signedWatts = 0
	case rawWatts < 0:
		// Signed drivers report negative current or power while discharging.
		b.signedWatts = rawWatts
	case b.absWatts <= powerDeadbandW:
		b.signedWatts = 0
	default:
		b.powerAmbiguous = true
	}
}

func aggregateStateAndPower(batteries []batteryReading, acOnline *bool) (string, *float64) {
	var (
		hasCharging    bool
		hasDischarging bool
		hasNotCharging bool
		allFull        = true
	)
	for _, b := range batteries {
		switch {
		case strings.EqualFold(b.status, "Charging"):
			hasCharging = true
			allFull = false
		case strings.EqualFold(b.status, "Discharging"):
			hasDischarging = true
			allFull = false
		case strings.EqualFold(b.status, "Full"):
		case strings.EqualFold(b.status, "Not charging"):
			hasNotCharging = true
			allFull = false
		default:
			if acOnline == nil || !*acOnline || !strings.EqualFold(b.status, "Unknown") || !isPackFullish(b) || (b.hasPower && b.absWatts > powerDeadbandW) {
				allFull = false
			}
		}
	}

	var (
		netWatts            float64
		measuredCount       int
		powerValid          = true
		ambiguousSingleOnAC bool
		ambiguousWatts      float64
	)

	for _, b := range batteries {
		if b.powerGlitch {
			powerValid = false
			continue
		}
		if !b.hasPower {
			idle := strings.EqualFold(b.status, "Full") || strings.EqualFold(b.status, "Not charging") ||
				(acOnline != nil && *acOnline && strings.EqualFold(b.status, "Unknown") && isPackFullish(b))
			if !idle {
				powerValid = false
			}
			continue
		}

		measuredCount++
		if b.powerAmbiguous {
			if acOnline != nil && !*acOnline {
				netWatts -= b.absWatts
				continue
			}
			if len(batteries) == 1 {
				ambiguousSingleOnAC = true
				ambiguousWatts = b.absWatts
				continue
			}
			powerValid = false
			continue
		}
		netWatts += b.signedWatts
	}

	var watts *float64
	hasDirection := false
	if powerValid && measuredCount > 0 {
		switch {
		case ambiguousSingleOnAC:
			if ambiguousWatts <= powerDeadbandW {
				watts = new(0.0)
			} else {
				watts = new(round2(ambiguousWatts))
			}
		case math.Abs(netWatts) <= maxPlausibleW:
			hasDirection = true
			if math.Abs(netWatts) <= powerDeadbandW {
				watts = new(0.0)
			} else {
				watts = new(round2(math.Abs(netWatts)))
			}
		}
	}

	switch {
	case hasDirection && netWatts > powerDeadbandW:
		return models.PowerStateCharging, watts
	case hasDirection && netWatts < -powerDeadbandW:
		return models.PowerStateDischarging, watts
	case hasCharging && !hasDischarging:
		return models.PowerStateCharging, watts
	case hasDischarging && !hasCharging:
		return models.PowerStateDischarging, watts
	case hasCharging && hasDischarging:
		if hasDirection && acOnline != nil && *acOnline {
			return models.PowerStatePlugged, watts
		}
		return models.PowerStateUnknown, watts
	case allFull:
		return models.PowerStateFull, watts
	case hasNotCharging && (acOnline == nil || *acOnline):
		return models.PowerStatePlugged, watts
	default:
		return models.PowerStateUnknown, watts
	}
}

func aggregateCapacity(batteries []batteryReading) *float64 {
	var energyNow, energyFull float64
	allEnergy := true
	for _, b := range batteries {
		switch {
		case b.hasEnergy:
			energyNow += b.energyNowUWh
			energyFull += b.energyFullUWh
		case b.hasCharge && b.designVoltageUV > 0:
			energyNow += (b.chargeNowUAh * b.designVoltageUV) / 1e6
			energyFull += (b.chargeFullUAh * b.designVoltageUV) / 1e6
		default:
			allEnergy = false
		}
	}
	if allEnergy && energyFull > 0 {
		if ratio := energyNow / energyFull * 100; !math.IsNaN(ratio) && !math.IsInf(ratio, 0) {
			return new(round1(clamp(ratio, 0, 100)))
		}
	}

	var chargeNow, chargeFull float64
	allCharge := true
	for _, b := range batteries {
		if !b.hasCharge {
			allCharge = false
			break
		}
		chargeNow += b.chargeNowUAh
		chargeFull += b.chargeFullUAh
	}
	if allCharge && chargeFull > 0 {
		if ratio := chargeNow / chargeFull * 100; !math.IsNaN(ratio) && !math.IsInf(ratio, 0) {
			return new(round1(clamp(ratio, 0, 100)))
		}
	}

	var sum float64
	count := 0
	for _, b := range batteries {
		switch {
		case b.hasEnergy:
			if ratio := b.energyNowUWh / b.energyFullUWh * 100; !math.IsNaN(ratio) && !math.IsInf(ratio, 0) {
				sum += clamp(ratio, 0, 100)
				count++
			}
		case b.hasCharge:
			if ratio := b.chargeNowUAh / b.chargeFullUAh * 100; !math.IsNaN(ratio) && !math.IsInf(ratio, 0) {
				sum += clamp(ratio, 0, 100)
				count++
			}
		case b.capacity != nil:
			sum += *b.capacity
			count++
		}
	}
	if count == 0 {
		return nil
	}
	return new(round1(clamp(sum/float64(count), 0, 100)))
}

func isPackFullish(b batteryReading) bool {
	if b.hasEnergy {
		return b.energyNowUWh/b.energyFullUWh*100 >= 99.5
	}
	if b.hasCharge {
		return b.chargeNowUAh/b.chargeFullUAh*100 >= 99.5
	}
	return b.capacity != nil && *b.capacity >= 99.5
}

func readFirstFiniteFloat(dir string, skipZero bool, names ...string) (float64, bool) {
	sawZero := false
	for _, name := range names {
		v, ok := readFiniteFloat(filepath.Join(dir, name))
		if !ok {
			continue
		}
		if v != 0 || !skipZero {
			return v, true
		}
		sawZero = true
	}
	if sawZero {
		return 0, true
	}
	return 0, false
}

func readFirstPosFloat(dir string, names ...string) (float64, bool) {
	for _, name := range names {
		if v, ok := readPosFloat(filepath.Join(dir, name)); ok {
			return v, true
		}
	}
	return 0, false
}

func readFiniteFloat(path string) (float64, bool) {
	v, err := strconv.ParseFloat(readTrimmed(path), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func readNonNegFloat(path string) (float64, bool) {
	v, ok := readFiniteFloat(path)
	if !ok || v < 0 {
		return 0, false
	}
	return v, true
}

func readPosFloat(path string) (float64, bool) {
	v, ok := readFiniteFloat(path)
	if !ok || v <= 0 {
		return 0, false
	}
	return v, true
}

func clamp(v, lo, hi float64) float64 {
	return min(max(v, lo), hi)
}

func round1(v float64) float64 {
	r := math.Round(v*10) / 10
	if r == 0 {
		return 0
	}
	return r
}

func round2(v float64) float64 {
	r := math.Round(v*100) / 100
	if r == 0 {
		return 0
	}
	return r
}

func clonePowerInfo(src *models.PowerInfo) *models.PowerInfo {
	if src == nil {
		return nil
	}
	dst := *src
	if src.ACOnline != nil {
		dst.ACOnline = new(*src.ACOnline)
	}
	if src.Watts != nil {
		dst.Watts = new(*src.Watts)
	}
	if src.Capacity != nil {
		dst.Capacity = new(*src.Capacity)
	}
	return &dst
}
