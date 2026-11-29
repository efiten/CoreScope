package main

// Fork-only stopgap (not for upstream): readings that polling observers publish
// on meshcore/<iata>/<observer>/battery (v:1, openHop plugin and firmware) and
// .../telemetry (v:2, firmware), written to nodes.battery_mv and
// nodes.temperature_c. Remove when upstream #2502 settles a standard and
// CoreScope implements it.

import (
	"log"
	"math"
	"strings"
	"time"
)

const (
	pollReadingsMaxBatch = 64
	pollReadingsMaxAge   = 2 * time.Hour
	pollReadingsMaxAhead = 5 * time.Minute
	pollReadingsMaxMv    = 10000
	pollReadingsMinTempC = -60.0
	pollReadingsMaxTempC = 125.0
)

// PollReadingsConfig lists the observers whose poll readings are trusted. The
// readings are unauthenticated JSON, so only listed observers are accepted.
type PollReadingsConfig struct {
	Enabled   bool     `json:"enabled"`
	Observers []string `json:"observers"`
}

// PollReadingsObserverAllowed reports whether readings from this observer key
// are stored. Default false.
func (c *Config) PollReadingsObserverAllowed(observerID string) bool {
	if c.PollReadings == nil || !c.PollReadings.Enabled {
		return false
	}
	for _, o := range c.PollReadings.Observers {
		if strings.EqualFold(strings.TrimSpace(o), observerID) {
			return true
		}
	}
	return false
}

// isPollReadingsTopic matches meshcore/<iata>/<observer>/battery|telemetry.
func isPollReadingsTopic(parts []string) bool {
	return len(parts) == 4 && parts[0] == "meshcore" && parts[1] != "client" &&
		(parts[3] == "battery" || parts[3] == "telemetry")
}

type nodeTelemetryWriter interface {
	UpdateNodeTelemetry(pubKey string, batteryMv *int, temperatureC *float64) error
}

// handlePollReadings stores the valid readings of one message and returns how
// many it stored. The envelope must carry v 1 or 2 and an origin_id equal to
// the topic's observer; a bad reading is skipped, the rest still count.
func handlePollReadings(store nodeTelemetryWriter, tag, observerID string, msg map[string]interface{}, now time.Time) int {
	if v, _ := msg["v"].(float64); v != 1 && v != 2 {
		return 0
	}
	if origin, _ := msg["origin_id"].(string); !strings.EqualFold(origin, observerID) {
		return 0
	}
	readings, ok := msg["readings"].([]interface{})
	if !ok || len(readings) == 0 || len(readings) > pollReadingsMaxBatch {
		return 0
	}
	stored := 0
	for _, raw := range readings {
		r, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		nodeID, _ := r["node_id"].(string)
		nodeID = strings.ToLower(nodeID)
		if !targetPubkeyRe.MatchString(nodeID) || !pollSampleFresh(r["sampled_at"], now) {
			continue
		}
		mv := pollBatteryMv(r["battery_mv"])
		tc := pollTemperatureC(r["temperature_c"])
		if mv == nil && tc == nil {
			continue
		}
		if err := store.UpdateNodeTelemetry(nodeID, mv, tc); err != nil {
			log.Printf("MQTT [%s] poll reading for %.8s: %v", tag, nodeID, err)
			continue
		}
		stored++
	}
	return stored
}

func pollSampleFresh(v interface{}, now time.Time) bool {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return false
	}
	return now.Sub(t) <= pollReadingsMaxAge && t.Sub(now) <= pollReadingsMaxAhead
}

// pollBatteryMv is nil for an absent, zero (v:1 "no voltage"), fractional or
// out-of-range value.
func pollBatteryMv(v interface{}) *int {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || f <= 0 || f > pollReadingsMaxMv {
		return nil
	}
	mv := int(f)
	return &mv
}

func pollTemperatureC(v interface{}) *float64 {
	f, ok := v.(float64)
	if !ok || f < pollReadingsMinTempC || f > pollReadingsMaxTempC {
		return nil
	}
	return &f
}
