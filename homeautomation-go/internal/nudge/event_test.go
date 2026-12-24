package nudge

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestEventJSON(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name, phase string
		seq         int
		fields      []zap.Field
		want        map[string]interface{}
	}{
		{"started", "started", 0, []zap.Field{
			zap.String("trigger_kind", "cans"), zap.Bool("commanded_on", true),
			zap.Float64("commanded_pct", 50), zap.Float64("actual_pct", 40.5),
			zap.Any("state", map[string]interface{}{"dayPhase": "dusk", "isHaveGuests": false}),
		}, map[string]interface{}{
			"trigger_kind": "cans", "commanded_on": true, "commanded_pct": 50.0, "actual_pct": 40.5,
			"state": map[string]interface{}{"dayPhase": "dusk", "isHaveGuests": false},
		}},
		{"sample", "sample", 1, []zap.Field{
			zap.Time("target_at", started), zap.Float64("curve_estimate_pct", 42.2), zap.Bool("outdoor_valid", false),
		}, map[string]interface{}{
			"target_at": "2026-01-02T03:04:05.000Z", "curve_estimate_pct": 42.2, "outdoor_valid": false,
		}},
		{"ended", "ended", 2, []zap.Field{
			zap.Float64("duration_seconds", 910.25), zap.Int("changes_while_held", 1), zap.Float64("settled_pct", 40.5),
		}, map[string]interface{}{"duration_seconds": 910.25, "changes_while_held": 1.0, "settled_pct": 40.5}},
		{"startup clear", "ended", 0, []zap.Field{
			zap.Bool("partial", true), zap.Bool("ended_while_down", true),
			zap.String("end_reason", "room not on at startup"), zap.Float64("duration_seconds", 3600),
		}, map[string]interface{}{
			"partial": true, "ended_while_down": true, "end_reason": "room not on at startup", "duration_seconds": 3600.0,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			config := zap.NewProductionEncoderConfig()
			config.EncodeTime = zapcore.ISO8601TimeEncoder
			logger := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(config), zapcore.AddSync(&out), zap.InfoLevel))
			Event{
				Phase: tc.phase, ID: "test-id", Seq: tc.seq, Domain: "lighting", Subject: "Example room",
				MeasurementEntity: "light.example_cans", StartedAt: started, Fields: tc.fields,
			}.Log(logger)
			var got map[string]interface{}
			require.NoError(t, json.Unmarshal(out.Bytes(), &got))
			require.IsType(t, "", got["ts"])
			delete(got, "ts")
			want := map[string]interface{}{
				"level": "info", "msg": "nudge", "nudge_schema": 1.0, "nudge_phase": tc.phase, "nudge_id": "test-id",
				"seq": float64(tc.seq), "domain": "lighting", "subject": "Example room",
				"measurement_entity": "light.example_cans", "started_at": "2026-01-02T03:04:05.000Z",
			}
			for k, v := range tc.want {
				want[k] = v
			}
			require.Equal(t, want, got)
		})
	}
}
