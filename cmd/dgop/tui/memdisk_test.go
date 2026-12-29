package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/duxlabs-dev/dux-gop/gops"
	"github.com/duxlabs-dev/dux-gop/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestTUIModel(power *models.PowerInfo) *ResponsiveTUIModel {
	m := &ResponsiveTUIModel{
		metrics: &models.SystemMetrics{
			Memory: &models.MemoryInfo{
				Total: 16 * 1024 * 1024, Used: 8 * 1024 * 1024, UsedPercent: 50,
				Available: 8 * 1024 * 1024, Cached: 2 * 1024 * 1024, Buffers: 1 * 1024 * 1024,
			},
			DiskMounts: []*models.DiskMountInfo{
				{Device: "/dev/nvme0n1p2", Mount: "/", Used: "100G", Size: "500G", Percent: "20%"},
			},
			Power: power,
		},
		cachedColors: models.DefaultColorPalette(),
	}
	return m
}

func TestPowerSection_HiddenWhenUnavailable(t *testing.T) {
	base := newTestTUIModel(nil).renderMemDiskPanel(24, 24)
	unavail := newTestTUIModel(&models.PowerInfo{Available: false}).renderMemDiskPanel(24, 24)
	assert.Equal(t, base, unavail)
	assert.NotContains(t, base, "POWER")
	assert.Equal(t, newTestTUIModel(nil).minMemDiskLines(), newTestTUIModel(&models.PowerInfo{Available: false}).minMemDiskLines())
}

func TestPowerSection_NotClippedBySensorOverflowAndUnwrapSafe(t *testing.T) {
	capPct := 100.0
	watts := 123.4
	ac := true
	m := newTestTUIModel(&models.PowerInfo{
		Available: true,
		ACOnline:  &ac,
		State:     models.PowerStateDischarging,
		Watts:     &watts,
		Capacity:  &capPct,
	})
	for i := range 6 {
		m.systemTemperatures = append(m.systemTemperatures, models.TemperatureSensor{
			Name: fmt.Sprintf("sensor_%d", i), Temperature: 45 + float64(i),
		})
	}

	leftWidth := minTerminalWidth * 40 / 100
	innerWidth := leftWidth - 4
	for _, line := range m.powerSection(leftWidth) {
		assert.LessOrEqual(t, lipgloss.Width(line), innerWidth, "line wraps at min width: %q", line)
	}

	rendered := m.renderMemDiskPanel(leftWidth, 12)
	assert.Contains(t, rendered, "POWER")
	assert.Contains(t, rendered, "100.0%")
	assert.Contains(t, rendered, "dischg 123.4W AC")
	assert.NotContains(t, rendered, "sensor_5")
}

func TestPowerSection_StatusLineCasesAndColors(t *testing.T) {
	m := newTestTUIModel(nil)
	colors := m.getColors()
	assert.Equal(t, colors.Status.Success, m.getPowerBarColor(10, models.PowerStateCharging))
	assert.Equal(t, colors.Status.Success, m.getPowerBarColor(100, models.PowerStateFull))
	assert.Equal(t, colors.Status.Info, m.getPowerBarColor(80, models.PowerStatePlugged))
	assert.Equal(t, colors.Status.Error, m.getPowerBarColor(15, models.PowerStateDischarging))
	assert.Equal(t, colors.Status.Warning, m.getPowerBarColor(30, models.PowerStateDischarging))
	assert.Equal(t, colors.Status.Success, m.getPowerBarColor(65, models.PowerStateDischarging))

	acOff := false
	bigW := 499.9
	cases := []*models.PowerInfo{
		{Available: true, State: models.PowerStateUnknown, ACOnline: &acOff},
		{Available: true, State: models.PowerStateUnknown, ACOnline: &acOff, Watts: &bigW},
		{Available: true},
	}
	for _, p := range cases {
		m.metrics.Power = p
		for _, line := range m.powerSection(24) {
			assert.LessOrEqual(t, lipgloss.Width(line), 20, "line=%q", line)
		}
	}
	assert.Equal(t, []string{"", m.titleStyle().Render("POWER")}, m.powerSection(24))
}

func TestApplyFetchData_PreservesAndUpdatesPower(t *testing.T) {
	capPct := 72.0
	m := newTestTUIModel(&models.PowerInfo{Available: true, State: models.PowerStateDischarging, Capacity: &capPct})
	m.applyFetchData(fetchDataMsg{
		metrics:    &models.SystemMetrics{},
		generation: m.fetchGeneration,
	})
	require.NotNil(t, m.metrics.Power)
	assert.True(t, m.metrics.Power.Available)
	assert.Equal(t, 72.0, *m.metrics.Power.Capacity)

	m.applyFetchData(fetchDataMsg{
		metrics:    &models.SystemMetrics{Power: &models.PowerInfo{Available: false}},
		generation: m.fetchGeneration,
	})
	require.NotNil(t, m.metrics.Power)
	assert.False(t, m.metrics.Power.Available)
	assert.False(t, strings.Contains(m.renderMemDiskPanel(24, 24), "POWER"))
}

func TestFetchDataIncludesPower(t *testing.T) {
	m := &ResponsiveTUIModel{
		gops:    gops.NewGopsUtil(),
		sortBy:  gops.SortByCPU,
		ready:   true,
		metrics: &models.SystemMetrics{},
	}
	msg, ok := m.fetchData()().(fetchDataMsg)
	require.True(t, ok)
	require.NoError(t, msg.err)
	require.NotNil(t, msg.metrics)
	assert.NotNil(t, msg.metrics.Power)
}

func TestView_PowerAcrossSizesAndFixtures(t *testing.T) {
	acOn := true
	acOff := false
	fixtures := []struct {
		name  string
		power *models.PowerInfo
		want  string
	}{
		{"desktop", &models.PowerInfo{Available: false}, ""},
		{"discharging", &models.PowerInfo{Available: true, ACOnline: &acOff, State: models.PowerStateDischarging, Watts: new(14.3), Capacity: new(78.0)}, "78.0%"},
		{"critical", &models.PowerInfo{Available: true, ACOnline: &acOff, State: models.PowerStateDischarging, Watts: new(11.2), Capacity: new(12.0)}, "12.0%"},
		{"charging", &models.PowerInfo{Available: true, ACOnline: &acOn, State: models.PowerStateCharging, Watts: new(32.0), Capacity: new(64.0)}, "32.0W"},
		{"plugged-unmeasured", &models.PowerInfo{Available: true, ACOnline: &acOn, State: models.PowerStatePlugged, Capacity: new(80.0)}, "plugged"},
	}

	sizes := [][2]int{{60, 20}, {80, 24}, {120, 40}}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		desktop := newTestTUIModel(&models.PowerInfo{Available: false})
		desktop.width, desktop.height, desktop.ready = w, h, true
		desktop.hardware = &models.SystemHardware{Hostname: "host", Distro: "Linux", Kernel: "6.12", Arch: "amd64"}
		desktopView := desktop.View()
		assert.NotContains(t, desktopView, "POWER", "size %dx%d", w, h)

		for _, fx := range fixtures {
			t.Run(fmt.Sprintf("%s_%dx%d", fx.name, w, h), func(t *testing.T) {
				m := newTestTUIModel(fx.power)
				m.width, m.height, m.ready = w, h, true
				m.hardware = &models.SystemHardware{Hostname: "host", Distro: "Linux", Kernel: "6.12", Arch: "amd64"}
				view := m.View()
				if fx.want == "" {
					assert.Equal(t, desktopView, view)
					return
				}
				for _, line := range strings.Split(view, "\n") {
					assert.LessOrEqual(t, lipgloss.Width(line), w, "overflow at %dx%d: %q", w, h, line)
				}
				if w >= 120 {
					assert.Contains(t, view, "POWER")
					assert.Contains(t, view, fx.want)
				}
			})
		}
	}
	for _, fx := range fixtures {
		if fx.want == "" {
			continue
		}
		t.Run("panel_min_width_"+fx.name, func(t *testing.T) {
			panel := newTestTUIModel(fx.power).renderMemDiskPanel(minTerminalWidth*40/100, 16)
			assert.Contains(t, panel, "POWER")
			assert.Contains(t, panel, fx.want)
		})
	}
}
