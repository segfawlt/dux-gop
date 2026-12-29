package models

const (
	PowerStateCharging    = "charging"
	PowerStateDischarging = "discharging"
	PowerStatePlugged     = "plugged"
	PowerStateFull        = "full"
	PowerStateUnknown     = "unknown"
)

type PowerInfo struct {
	Available bool     `json:"available" doc:"True when at least one system battery is present."`
	ACOnline  *bool    `json:"acOnline,omitempty" doc:"True when an AC, USB, or wireless charger is online; omitted if no line supply reports online state."`
	State     string   `json:"state,omitempty" doc:"charging, discharging, plugged, full, or unknown."`
	Watts     *float64 `json:"watts,omitempty" doc:"Net charge or discharge rate in watts (0.01 precision, 0.0 within 0.05 W deadband); omitted if unmeasured or implausible."`
	Capacity  *float64 `json:"capacity,omitempty" doc:"Aggregate battery charge percentage (0-100, 0.1 precision); omitted if unmeasured."`
}
