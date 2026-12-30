package lighting

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testBrightnessSource = "light.example_cans"
	testBrightnessTarget = "light.example_nook"
)

func TestBrightnessTracking_Behavior(t *testing.T) {
	tests := []struct {
		name     string
		readOnly bool
		source   string
		attrs    map[string]interface{}
		service  string // expected last command, empty for none
	}{
		{name: "on", source: "on", attrs: map[string]interface{}{"brightness": float64(100)}, service: "turn_on"},
		{name: "off", source: "off", service: "turn_off"},
		{name: "unavailable", source: "unavailable"},
		{name: "on without brightness", source: "on"},
		{name: "read only", readOnly: true, source: "on", attrs: map[string]interface{}{"brightness": float64(100)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := testutil.NewEnv(t)
			env.MockHA.SetState(testBrightnessSource, tt.source, tt.attrs)
			manager := NewManager(context.Background(), env.MockHA, env.StateMgr, &HueConfig{
				BrightnessTracking: &BrightnessTrackingConfig{
					SourceEntity: testBrightnessSource, TargetEntity: testBrightnessTarget,
				},
			}, env.Logger, tt.readOnly, nil)
			require.NoError(t, manager.Start())
			t.Cleanup(manager.Stop)

			calls := env.MockHA.GetServiceCalls()
			if tt.service == "" {
				assert.Empty(t, calls)
				return
			}
			require.NotEmpty(t, calls)
			assert.Equal(t, tt.service, calls[len(calls)-1].Service)
			assert.Equal(t, testBrightnessTarget, calls[len(calls)-1].Data["entity_id"])

			// Turning the target on by hand takes the source level; a source that is off leaves it.
			env.MockHA.SetState(testBrightnessTarget, "off", nil)
			env.MockHA.ClearServiceCalls()
			env.MockHA.SetState(testBrightnessTarget, "on", map[string]interface{}{"brightness": float64(7)})
			if tt.source == "off" {
				assert.Empty(t, env.MockHA.GetServiceCalls())
				return
			}
			calls = env.MockHA.GetServiceCalls()
			require.NotEmpty(t, calls)
			assert.Equal(t, 100, calls[0].Data["brightness"])

			// A color-only report from the source leaves a hand change alone.
			env.MockHA.ClearServiceCalls()
			env.MockHA.SetState(testBrightnessSource, "on", map[string]interface{}{
				"brightness": float64(100), "color_temp_kelvin": float64(2700),
			})
			assert.Empty(t, env.MockHA.GetServiceCalls())
		})
	}
}

func TestBrightnessTracking_ConfigValidation(t *testing.T) {
	tracking := func(target string) *BrightnessTrackingConfig {
		return &BrightnessTrackingConfig{SourceEntity: testBrightnessSource, TargetEntity: target}
	}
	assert.NoError(t, (&HueConfig{BrightnessTracking: tracking(testBrightnessTarget)}).validateBrightnessTracking())
	assert.Error(t, (&HueConfig{BrightnessTracking: tracking(testBrightnessSource)}).validateBrightnessTracking())
	assert.Error(t, (&HueConfig{BrightnessTracking: tracking("switch.example")}).validateBrightnessTracking())
	assert.Error(t, (&HueConfig{
		BrightnessTracking: tracking(testBrightnessTarget),
		ColorTracking:      &ColorTrackingConfig{TargetEntity: testBrightnessTarget},
	}).validateBrightnessTracking())
}

func TestLoadConfigRejectsBrightnessTrackingRoomShutoff(t *testing.T) {
	const fixture = `
brightness_tracking:
  source_entity: light.example_cans
  target_entity: light.example_nook
rooms:
  - hue_group: Example Room
    turn_off_entity_id: light.example_nook
`
	path := filepath.Join(t.TempDir(), "hue_config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(fixture), 0o600))
	_, err := LoadConfig(path)
	require.ErrorContains(t, err, `invalid brightness tracking config: target_entity "light.example_nook"`)
}
