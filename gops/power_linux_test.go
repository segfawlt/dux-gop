//go:build linux

package gops

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writePowerSupply(t *testing.T, root, name string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(root, name)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for k, v := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, k), []byte(v+"\n"), 0o644))
	}
}

func newPowerTestGops(root string) *GopsUtil {
	g := NewGopsUtilWithProviders(nil, nil, nil, nil, nil, nil, nil, nil)
	g.powerSupplyRoot = root
	return g
}

func TestGetPower_UnavailableAndFiltering(t *testing.T) {
	t.Run("missing root", func(t *testing.T) {
		g := newPowerTestGops(filepath.Join(t.TempDir(), "missing"))
		info, err := g.GetPower()
		require.NoError(t, err)
		assert.Equal(t, &models.PowerInfo{Available: false}, info)
	})

	t.Run("ignores peripherals source-psy absent battery and mains-only", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
		writePowerSupply(t, root, "peripheral", map[string]string{"type": "Battery", "scope": "Device", "capacity": "50"})
		writePowerSupply(t, root, "hid-00:11:22-battery", map[string]string{"type": "Battery", "capacity": "80"})
		writePowerSupply(t, root, "hidpp_battery_0", map[string]string{"type": "Battery", "capacity": "90"})
		writePowerSupply(t, root, "wacom_battery_0", map[string]string{"type": "Battery", "capacity": "70"})
		writePowerSupply(t, root, "ucsi-source-psy-USBC000:001", map[string]string{"type": "USB_PD_DRP", "online": "1"})
		writePowerSupply(t, root, "source-psy-0", map[string]string{"type": "USB", "online": "1"})
		writePowerSupply(t, root, "BAT1", map[string]string{"type": "Battery", "present": "0", "capacity": "0"})

		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, &models.PowerInfo{Available: false}, info)
	})
}

func TestGetPower_SingleBatteryAndLineTypes(t *testing.T) {
	t.Run("charging with energy and power_now", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "ACAD", map[string]string{"type": "Mains", "online": "1"})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "present": "1", "status": "Charging",
			"energy_now": "39730000", "energy_full": "50000000", "power_now": "24560000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		require.True(t, info.Available)
		require.NotNil(t, info.ACOnline)
		assert.True(t, *info.ACOnline)
		assert.Equal(t, models.PowerStateCharging, info.State)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 79.5, *info.Capacity)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 24.56, *info.Watts)
	})

	t.Run("discharging via current_now x voltage_now with USB_PD_DRP offline", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "usbc-pd", map[string]string{"type": "USB_PD_DRP", "online": "0"})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging",
			"charge_now": "3000000", "charge_full": "4000000",
			"current_now": "1500000", "voltage_now": "12000000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		require.NotNil(t, info.ACOnline)
		assert.False(t, *info.ACOnline)
		assert.Equal(t, models.PowerStateDischarging, info.State)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 75.0, *info.Capacity)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 18.0, *info.Watts)
	})

	t.Run("wireless online and USB_PD_DRP online ignore source-psy", func(t *testing.T) {
		for _, typ := range []string{"Wireless", "USB_PD_DRP", "USB"} {
			t.Run(typ, func(t *testing.T) {
				root := t.TempDir()
				writePowerSupply(t, root, "ucsi-source-psy-0", map[string]string{"type": "USB_PD_DRP", "online": "0"})
				writePowerSupply(t, root, "chg0", map[string]string{"type": typ, "online": "1"})
				writePowerSupply(t, root, "BAT0", map[string]string{"type": "Battery", "status": "Not charging", "capacity": "80"})
				info, err := newPowerTestGops(root).GetPower()
				require.NoError(t, err)
				require.NotNil(t, info.ACOnline)
				assert.True(t, *info.ACOnline)
				assert.Equal(t, models.PowerStatePlugged, info.State)
				assert.Nil(t, info.Watts)
			})
		}
	})

	t.Run("omits unmeasured fields and rejects glitch > 500W", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains"})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging", "power_now": "650000000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.True(t, info.Available)
		assert.Nil(t, info.ACOnline)
		assert.Nil(t, info.Capacity)
		assert.Nil(t, info.Watts)
		assert.Equal(t, models.PowerStateDischarging, info.State)
	})

	t.Run("current_now without voltage_now omits watts", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging", "current_now": "1000000", "capacity": "105",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Nil(t, info.Watts)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 100.0, *info.Capacity)
	})

	t.Run("deadband clamps small watts to zero", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Charging", "power_now": "30000", "capacity": "100",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 0.0, *info.Watts)
		assert.Equal(t, models.PowerStateCharging, info.State)
	})

	t.Run("signed negative current with Unknown status is discharging", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Unknown", "current_now": "-1000000", "voltage_now": "12000000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStateDischarging, info.State)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 12.0, *info.Watts)
	})

	t.Run("full and contradictory not charging states", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
		writePowerSupply(t, root, "BAT0", map[string]string{"type": "Battery", "status": "Full", "power_now": "0"})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStateFull, info.State)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 0.0, *info.Watts)

		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "0"})
		writePowerSupply(t, root, "BAT0", map[string]string{"type": "Battery", "status": "Not charging"})
		info, err = newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStateUnknown, info.State)
	})

	t.Run("symlink entry works for GetPower and lightweight GetModules", func(t *testing.T) {
		realDir := t.TempDir()
		root := t.TempDir()
		writePowerSupply(t, realDir, "BAT0", map[string]string{"type": "Battery", "status": "Unknown"})
		require.NoError(t, os.Symlink(filepath.Join(realDir, "BAT0"), filepath.Join(root, "BAT0")))
		g := newPowerTestGops(root)
		info, err := g.GetPower()
		require.NoError(t, err)
		assert.True(t, info.Available)
		assert.Nil(t, info.Watts)
		assert.Nil(t, info.Capacity)
		assert.Nil(t, info.ACOnline)
		mods, err := g.GetModules()
		require.NoError(t, err)
		assert.Contains(t, mods.Available, "power")
	})

	t.Run("avg fallback when instant register is zero and NaN rejected", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging",
			"power_now": "0", "power_avg": "14000000", "capacity": "50",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 14.0, *info.Watts)

		nanRoot := t.TempDir()
		writePowerSupply(t, nanRoot, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging",
			"power_now": "NaN", "current_now": "1000000",
			"voltage_now": "0", "voltage_avg": "12000000", "capacity": "50",
		})
		info, err = newPowerTestGops(nanRoot).GetPower()
		require.NoError(t, err)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 12.0, *info.Watts)
	})

	t.Run("Unknown status on AC at >=99.5% with idle draw reports full", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Unknown", "capacity": "100", "power_now": "0",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStateFull, info.State)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 0.0, *info.Watts)
	})

	t.Run("Not charging with active draw omits watts instead of zeroing", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Not charging", "capacity": "80", "power_now": "15000000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStatePlugged, info.State)
		assert.Nil(t, info.Watts)
	})

	t.Run("Full with zero power_now ignores stale power_avg", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Full", "power_now": "0", "power_avg": "14000000", "capacity": "100",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStateFull, info.State)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 0.0, *info.Watts)
	})

	t.Run("measured zero capacity preserved", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging", "energy_now": "0", "energy_full": "50000000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 0.0, *info.Capacity)
	})
}

func TestGetPower_DualBatteryAggregation(t *testing.T) {
	t.Run("weighted energy capacity and net charging watts", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Charging",
			"energy_now": "12000000", "energy_full": "24000000", "power_now": "20000000",
		})
		writePowerSupply(t, root, "BAT1", map[string]string{
			"type": "Battery", "status": "Discharging",
			"energy_now": "72000000", "energy_full": "72000000", "power_now": "12500000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStateCharging, info.State)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 7.5, *info.Watts)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 87.5, *info.Capacity)
	})

	t.Run("mixed energy and charge with deadband net", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Charging",
			"energy_now": "12000000", "energy_full": "24000000", "power_now": "15000000",
		})
		writePowerSupply(t, root, "BAT1", map[string]string{
			"type": "Battery", "status": "Discharging",
			"charge_now": "2000000", "charge_full": "2000000", "voltage_min_design": "12000000", "power_now": "15030000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStatePlugged, info.State)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 0.0, *info.Watts)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 75.0, *info.Capacity)
	})

	t.Run("charge to energy weighting ignores live sagged voltage_now", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging",
			"energy_now": "12000000", "energy_full": "24000000", "power_now": "10000000",
		})
		writePowerSupply(t, root, "BAT1", map[string]string{
			"type": "Battery", "status": "Discharging",
			"charge_now": "4000000", "charge_full": "4000000",
			"voltage_min_design": "12000000", "voltage_now": "6000000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 83.3, *info.Capacity)

		require.NoError(t, os.Remove(filepath.Join(root, "BAT1", "voltage_min_design")))
		require.NoError(t, os.WriteFile(filepath.Join(root, "BAT1", "voltage_max_design"), []byte("12000000\n"), 0o644))
		info, err = newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 83.3, *info.Capacity)
	})

	t.Run("active battery missing watts omits aggregate watts", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Charging", "power_now": "20000000", "capacity": "50",
		})
		writePowerSupply(t, root, "BAT1", map[string]string{
			"type": "Battery", "status": "Discharging", "capacity": "50",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Nil(t, info.Watts)
		assert.Equal(t, models.PowerStateUnknown, info.State)
	})

	t.Run("unknown unmeasured secondary pack omits partial watts", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Charging", "power_now": "10000000", "capacity": "60",
		})
		writePowerSupply(t, root, "BAT1", map[string]string{
			"type": "Battery", "status": "Unknown", "capacity": "50",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Nil(t, info.Watts)
	})

	t.Run("independent instances do not share root state", func(t *testing.T) {
		emptyRoot := t.TempDir()
		batRoot := t.TempDir()
		writePowerSupply(t, batRoot, "BAT0", map[string]string{"type": "Battery", "status": "Full", "capacity": "100"})
		a, err := newPowerTestGops(emptyRoot).GetPower()
		require.NoError(t, err)
		b, err := newPowerTestGops(batRoot).GetPower()
		require.NoError(t, err)
		assert.False(t, a.Available)
		assert.True(t, b.Available)
	})
}

func TestGetPower_SlowReadNeverBlocksOrLeaks(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	g := newPowerTestGops(t.TempDir())
	g.powerReadWait = 20 * time.Millisecond
	g.powerRead = func(string) (*models.PowerInfo, error) {
		calls.Add(1)
		<-release
		return &models.PowerInfo{Available: true, State: models.PowerStateCharging, Capacity: new(64.2)}, nil
	}

	start := time.Now()
	info, err := g.GetPower()
	require.NoError(t, err)
	assert.Less(t, time.Since(start), time.Second)
	assert.False(t, info.Available)

	_, err = g.GetPower()
	require.NoError(t, err)
	assert.Equal(t, int32(1), calls.Load())

	close(release)
	require.Eventually(t, func() bool {
		got, err := g.GetPower()
		return err == nil && got.Available && got.Capacity != nil && *got.Capacity == 64.2
	}, 2*time.Second, 10*time.Millisecond)

	got, err := g.GetPower()
	require.NoError(t, err)
	*got.Capacity = 1.0
	again, err := g.GetPower()
	require.NoError(t, err)
	assert.Equal(t, 64.2, *again.Capacity, "mutating returned struct must not corrupt cached value")

	t.Run("concurrent second caller waits for fast first read", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		g := newPowerTestGops(t.TempDir())
		g.powerReadWait = 500 * time.Millisecond
		g.powerRead = func(string) (*models.PowerInfo, error) {
			close(started)
			<-release
			return &models.PowerInfo{Available: true, State: models.PowerStateFull, Capacity: new(99.0)}, nil
		}

		resCh := make(chan *models.PowerInfo, 2)
		go func() { p, _ := g.GetPower(); resCh <- p }()
		<-started
		go func() { p, _ := g.GetPower(); resCh <- p }()
		time.Sleep(15 * time.Millisecond)
		close(release)

		for range 2 {
			got := <-resCh
			require.NotNil(t, got)
			assert.True(t, got.Available)
		}
	})

	t.Run("nil nil injected reader degrades to unavailable", func(t *testing.T) {
		g := newPowerTestGops(t.TempDir())
		g.powerRead = func(string) (*models.PowerInfo, error) { return nil, nil }
		info, err := g.GetPower()
		require.NoError(t, err)
		assert.Equal(t, &models.PowerInfo{Available: false}, info)
	})
}

func TestGetModulesAndMetaPower(t *testing.T) {
	newWithPower := func(info *models.PowerInfo) *GopsUtil {
		g := NewGopsUtil()
		g.powerSupplyRoot = t.TempDir()
		g.powerRead = func(string) (*models.PowerInfo, error) { return info, nil }
		return g
	}

	t.Run("unavailable battery omitted from modules and all, kept when explicit", func(t *testing.T) {
		g := newWithPower(&models.PowerInfo{Available: false})
		mods, err := g.GetModules()
		require.NoError(t, err)
		assert.NotContains(t, mods.Available, "power")
		mods.Available[0] = "mutated"
		mods2, err := g.GetModules()
		require.NoError(t, err)
		assert.Equal(t, "cpu", mods2.Available[0], "GetModules must return a safe cloned slice")

		metaPower, err := g.GetMeta(context.Background(), []string{"power"}, MetaParams{})
		require.NoError(t, err)
		require.NotNil(t, metaPower.Power)
		assert.False(t, metaPower.Power.Available)

		metaAll, err := g.GetMeta(context.Background(), []string{"all"}, MetaParams{})
		require.NoError(t, err)
		assert.Nil(t, metaAll.Power)

		for _, req := range [][]string{{"all", "power"}, {"power", "all"}} {
			metaBoth, err := g.GetMeta(context.Background(), req, MetaParams{})
			require.NoError(t, err)
			require.NotNil(t, metaBoth.Power, "%v", req)
			assert.False(t, metaBoth.Power.Available)
		}

		allMetrics, err := g.GetAllMetricsWithCursors(SortByCPU, 1, false, "", "", true)
		require.NoError(t, err)
		assert.Nil(t, allMetrics.Power)
	})

	t.Run("available battery included in modules all and SystemMetrics", func(t *testing.T) {
		g := newWithPower(&models.PowerInfo{Available: true, State: models.PowerStateCharging, Capacity: new(55.5)})
		mods, err := g.GetModules()
		require.NoError(t, err)
		assert.True(t, slices.Contains(mods.Available, "power"))

		metaAll, err := g.GetMeta(context.Background(), []string{"all"}, MetaParams{})
		require.NoError(t, err)
		require.NotNil(t, metaAll.Power)
		assert.True(t, metaAll.Power.Available)

		allMetrics, err := g.GetAllMetricsWithCursors(SortByCPU, 1, false, "", "", true)
		require.NoError(t, err)
		require.NotNil(t, allMetrics.Power)
		assert.Equal(t, 55.5, *allMetrics.Power.Capacity)
	})
}

func TestGetPower_SequentialCallsReturnFreshSysfsState(t *testing.T) {
	root := t.TempDir()
	g := newPowerTestGops(root)

	writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
	writePowerSupply(t, root, "BAT0", map[string]string{
		"type": "Battery", "present": "1", "status": "Charging",
		"capacity": "60", "power_now": "24000000",
	})
	p, err := g.GetPower()
	require.NoError(t, err)
	require.True(t, p.Available)
	require.NotNil(t, p.ACOnline)
	assert.True(t, *p.ACOnline)
	assert.Equal(t, models.PowerStateCharging, p.State)
	require.NotNil(t, p.Capacity)
	assert.Equal(t, 60.0, *p.Capacity)
	require.NotNil(t, p.Watts)
	assert.Equal(t, 24.0, *p.Watts)

	writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "0"})
	writePowerSupply(t, root, "BAT0", map[string]string{
		"type": "Battery", "present": "1", "status": "Discharging",
		"capacity": "59", "power_now": "15000000",
	})
	p, err = g.GetPower()
	require.NoError(t, err)
	require.True(t, p.Available)
	require.NotNil(t, p.ACOnline)
	assert.False(t, *p.ACOnline)
	assert.Equal(t, models.PowerStateDischarging, p.State)
	require.NotNil(t, p.Capacity)
	assert.Equal(t, 59.0, *p.Capacity)
	require.NotNil(t, p.Watts)
	assert.Equal(t, 15.0, *p.Watts)

	writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
	writePowerSupply(t, root, "BAT0", map[string]string{
		"type": "Battery", "present": "1", "status": "Full",
		"capacity": "100", "power_now": "0",
	})
	p, err = g.GetPower()
	require.NoError(t, err)
	require.True(t, p.Available)
	require.NotNil(t, p.ACOnline)
	assert.True(t, *p.ACOnline)
	assert.Equal(t, models.PowerStateFull, p.State)
	require.NotNil(t, p.Capacity)
	assert.Equal(t, 100.0, *p.Capacity)
	require.NotNil(t, p.Watts)
	assert.Equal(t, 0.0, *p.Watts)
}

func TestGetPower_DualBatteryUnknownPackSubDeadbandNoise(t *testing.T) {
	root := t.TempDir()
	writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
	writePowerSupply(t, root, "BAT0", map[string]string{
		"type": "Battery", "present": "1", "status": "Charging",
		"capacity": "60", "power_now": "20000000",
	})
	writePowerSupply(t, root, "BAT1", map[string]string{
		"type": "Battery", "present": "1", "status": "Unknown",
		"capacity": "100", "power_now": "20000",
	})
	info, err := newPowerTestGops(root).GetPower()
	require.NoError(t, err)
	assert.Equal(t, models.PowerStateCharging, info.State)
	require.NotNil(t, info.Watts)
	assert.Equal(t, 20.0, *info.Watts)
}

func TestGetModules_SlowSupplyHonorsTimeoutGuard(t *testing.T) {
	root := t.TempDir()
	batDir := filepath.Join(root, "BAT0")
	require.NoError(t, os.MkdirAll(batDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(batDir, "type"), []byte("Battery\n"), 0o644))
	fifoPath := filepath.Join(batDir, "present")
	require.NoError(t, syscall.Mkfifo(fifoPath, 0o600))

	unblocked := false
	unblock := func() {
		if unblocked {
			return
		}
		unblocked = true
		f, err := os.OpenFile(fifoPath, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			_, _ = f.WriteString("1\n")
			_ = f.Close()
		}
	}
	t.Cleanup(unblock)

	g := newPowerTestGops(root)
	g.powerReadWait = 20 * time.Millisecond

	start := time.Now()
	mods, err := g.GetModules()
	elapsed := time.Since(start)
	require.NoError(t, err)
	assert.Less(t, elapsed, 500*time.Millisecond)
	assert.NotContains(t, mods.Available, "power")

	writeErr := make(chan error, 1)
	go func() {
		f, err := os.OpenFile(fifoPath, os.O_WRONLY, 0)
		if err != nil {
			writeErr <- err
			return
		}
		_, wErr := f.WriteString("1\n")
		cErr := f.Close()
		if wErr != nil {
			writeErr <- wErr
			return
		}
		writeErr <- cErr
	}()
	select {
	case err := <-writeErr:
		require.NoError(t, err)
		unblocked = true
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for GetModules reader to open present FIFO")
	}

	require.Eventually(t, func() bool {
		m, err := g.GetModules()
		return err == nil && slices.Contains(m.Available, "power")
	}, 2*time.Second, 10*time.Millisecond)
}

func TestGetPower_StuckZeroPowerNowFallsBackToCurrentTimesVoltage(t *testing.T) {
	t.Run("discharging with zero power_now uses current_now x voltage_now", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging",
			"power_now": "0", "current_now": "1500000", "voltage_now": "12000000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 18.0, *info.Watts)
	})

	t.Run("discharging with zero power_now and current_now without voltage omits watts", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging",
			"power_now": "0", "current_now": "1500000",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Nil(t, info.Watts)
	})

	t.Run("discharging with zero power_now and NaN current_now omits watts", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Discharging",
			"power_now": "0", "current_now": "NaN",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Nil(t, info.Watts)
	})

	t.Run("dual battery with stuck zero power_now and missing current_now omits partial watts", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Charging", "power_now": "0", "capacity": "50",
		})
		writePowerSupply(t, root, "BAT1", map[string]string{
			"type": "Battery", "status": "Charging", "power_now": "12000000", "capacity": "50",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStateCharging, info.State)
		assert.Nil(t, info.Watts)
	})

	t.Run("aggregateCapacity falls back from sum overflow instead of returning NaN", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Full", "energy_now": "1e308", "energy_full": "1e308",
		})
		writePowerSupply(t, root, "BAT1", map[string]string{
			"type": "Battery", "status": "Full", "energy_now": "1e308", "energy_full": "1e308",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 100.0, *info.Capacity)
	})
}

func TestGetPower_USBPDProgrammableOnline2(t *testing.T) {
	t.Run("sole_usb_pd_pps_online_2", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "USB0", map[string]string{
			"type": "USB_PD", "online": "2",
		})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "present": "1", "status": "Unknown",
			"energy_now": "50000000", "energy_full": "50000000", "power_now": "0",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.True(t, info.Available)
		require.NotNil(t, info.ACOnline)
		assert.True(t, *info.ACOnline)
		assert.Equal(t, models.PowerStateFull, info.State)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 0.0, *info.Watts)
		require.NotNil(t, info.Capacity)
		assert.Equal(t, 100.0, *info.Capacity)
	})

	t.Run("offline_barrel_plus_online_2_pps", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{
			"type": "Mains", "online": "0",
		})
		writePowerSupply(t, root, "USBC", map[string]string{
			"type": "USB_C", "online": "2",
		})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "present": "1", "status": "Not charging",
			"energy_now": "40000000", "energy_full": "50000000", "power_now": "0",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.True(t, info.Available)
		require.NotNil(t, info.ACOnline)
		assert.True(t, *info.ACOnline)
		assert.Equal(t, models.PowerStatePlugged, info.State)
	})
}

func TestGetPower_SignedNegativeDrawUnderFullOrNotCharging(t *testing.T) {
	for _, status := range []string{"Full", "Not charging"} {
		t.Run(status+" negative power_now", func(t *testing.T) {
			root := t.TempDir()
			writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
			writePowerSupply(t, root, "BAT0", map[string]string{
				"type": "Battery", "status": status, "power_now": "-18500000", "capacity": "80",
			})
			info, err := newPowerTestGops(root).GetPower()
			require.NoError(t, err)
			assert.Equal(t, models.PowerStateDischarging, info.State)
			require.NotNil(t, info.Watts)
			assert.Equal(t, 18.5, *info.Watts)
		})

		t.Run(status+" negative current_now x voltage_now", func(t *testing.T) {
			root := t.TempDir()
			writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
			writePowerSupply(t, root, "BAT0", map[string]string{
				"type": "Battery", "status": status, "current_now": "-1500000", "voltage_now": "12000000", "capacity": "80",
			})
			info, err := newPowerTestGops(root).GetPower()
			require.NoError(t, err)
			assert.Equal(t, models.PowerStateDischarging, info.State)
			require.NotNil(t, info.Watts)
			assert.Equal(t, 18.0, *info.Watts)
		})
	}

	t.Run("dual battery signed negative draw contributes to net watts", func(t *testing.T) {
		root := t.TempDir()
		writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "1"})
		writePowerSupply(t, root, "BAT0", map[string]string{
			"type": "Battery", "status": "Not charging", "power_now": "-12000000", "capacity": "80",
		})
		writePowerSupply(t, root, "BAT1", map[string]string{
			"type": "Battery", "status": "Charging", "power_now": "4000000", "capacity": "50",
		})
		info, err := newPowerTestGops(root).GetPower()
		require.NoError(t, err)
		assert.Equal(t, models.PowerStateDischarging, info.State)
		require.NotNil(t, info.Watts)
		assert.Equal(t, 8.0, *info.Watts)
	})
}

func TestGetPower_PerCallerWaitBudget(t *testing.T) {
	release := make(chan struct{})
	g := newPowerTestGops(t.TempDir())
	g.powerReadWait = 45 * time.Millisecond
	g.powerRead = func(string) (*models.PowerInfo, error) {
		<-release
		return &models.PowerInfo{Available: true, State: models.PowerStateCharging, Capacity: new(77.0)}, nil
	}

	resA := make(chan *models.PowerInfo, 1)
	go func() {
		info, _ := g.GetPower()
		resA <- info
	}()

	time.Sleep(35 * time.Millisecond)
	resB := make(chan *models.PowerInfo, 1)
	go func() {
		info, _ := g.GetPower()
		resB <- info
	}()

	time.Sleep(25 * time.Millisecond)
	close(release)

	gotA := <-resA
	gotB := <-resB
	assert.False(t, gotA.Available, "first caller should time out after 45ms")
	require.True(t, gotB.Available, "second caller gets its own wait budget and catches the completing read")
	require.NotNil(t, gotB.Capacity)
	assert.Equal(t, 77.0, *gotB.Capacity)
}

func TestGetPower_StaleCacheDropsAfterMaxStale(t *testing.T) {
	var now atomic.Int64
	t0 := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	now.Store(t0.UnixNano())

	release := make(chan struct{})
	var call atomic.Int32
	g := newPowerTestGops(t.TempDir())
	g.powerReadWait = 20 * time.Millisecond
	g.powerMaxStale = 15 * time.Second
	g.powerNow = func() time.Time { return time.Unix(0, now.Load()) }
	g.powerRead = func(string) (*models.PowerInfo, error) {
		if call.Add(1) == 1 {
			return &models.PowerInfo{Available: true, State: models.PowerStateDischarging, Watts: new(12.0)}, nil
		}
		<-release
		return &models.PowerInfo{Available: true, State: models.PowerStateCharging, Watts: new(28.0)}, nil
	}

	initial, err := g.GetPower()
	require.NoError(t, err)
	require.True(t, initial.Available)
	require.NotNil(t, initial.Watts)
	assert.Equal(t, 12.0, *initial.Watts)

	now.Store(t0.Add(5 * time.Second).UnixNano())
	freshEnough, err := g.GetPower()
	require.NoError(t, err)
	assert.True(t, freshEnough.Available)

	now.Store(t0.Add(16 * time.Second).UnixNano())
	stale, err := g.GetPower()
	require.NoError(t, err)
	assert.False(t, stale.Available, "wedged inflight read past maxStale must drop stale cache")

	close(release)
	require.Eventually(t, func() bool {
		got, err := g.GetPower()
		return err == nil && got.Available && got.Watts != nil && *got.Watts == 28.0
	}, 2*time.Second, 10*time.Millisecond)
}

func TestGetPower_IgnoredPeripheralPowerSupplies(t *testing.T) {
	ignored := []string{
		"ucsi_source_psy_0",
		"tcpm_source_psy_0",
		"bluez-battery-0",
		"bluez_battery_1",
		"controller-battery-0",
		"controller_battery_1",
		"nintendo_switch_joycon",
		"steam-controller-0",
		"steam_controller_1",
		"apple_mfi_fastcharge",
	}
	root := t.TempDir()
	writePowerSupply(t, root, "AC", map[string]string{"type": "Mains", "online": "0"})
	writePowerSupply(t, root, "macsmc-battery", map[string]string{
		"type": "Battery", "status": "Discharging", "power_now": "18500000", "capacity": "70",
	})
	for _, name := range ignored {
		writePowerSupply(t, root, name, map[string]string{"type": "Battery", "status": "Discharging", "capacity": "80"})
	}
	writePowerSupply(t, root, "ucsi_source_psy_pd", map[string]string{"type": "USB_PD_DRP", "online": "1"})
	writePowerSupply(t, root, "tcpm_source_psy_pd", map[string]string{"type": "USB_C", "online": "1"})

	info, err := newPowerTestGops(root).GetPower()
	require.NoError(t, err)
	require.True(t, info.Available)
	require.NotNil(t, info.ACOnline)
	assert.False(t, *info.ACOnline)
	assert.Equal(t, models.PowerStateDischarging, info.State)
	require.NotNil(t, info.Watts)
	assert.Equal(t, 18.5, *info.Watts)

	qcomRoot := t.TempDir()
	writePowerSupply(t, qcomRoot, "qcom-battmgr-bat", map[string]string{
		"type": "Battery", "status": "Charging", "power_now": "20000000", "capacity": "55",
	})
	qcom, err := newPowerTestGops(qcomRoot).GetPower()
	require.NoError(t, err)
	assert.True(t, qcom.Available)
	assert.Equal(t, models.PowerStateCharging, qcom.State)
}
