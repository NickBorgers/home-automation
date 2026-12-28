package energy

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadGridConfig(t *testing.T) {
	t.Parallel()
	const entry = "grid:\n  sensors:\n    - entity_id: sensor.example\n      on_grid_state: up\n"
	tests := []struct {
		name    string
		content string // empty means the file is absent
		want    []GridSensor
		wantErr bool
	}{
		{name: "missing file"},
		{name: "comments only", content: "---\n# grid:\n"},
		{name: "full", content: entry + "      off_grid_state: down\n",
			want: []GridSensor{{EntityID: "sensor.example", OnGridState: "up", OffGridState: "down"}}},
		{name: "missing state", content: entry, wantErr: true},
		{name: "same state twice", content: entry + "      off_grid_state: up\n", wantErr: true},
		{name: "malformed", content: "grid: [\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tt.content != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, GridConfigFileName), []byte(tt.content), 0o600))
			}
			got, err := LoadGridConfig(dir)
			assert.Equal(t, tt.wantErr, err != nil)
			assert.Equal(t, tt.want, got.Sensors)
		})
	}
}

func TestGridSensors_SetGridAvailability(t *testing.T) {
	t.Parallel()
	sensorA := GridSensor{EntityID: "sensor.example_a", OnGridState: "up", OffGridState: "down"}
	sensorB := GridSensor{EntityID: "sensor.example_b", OnGridState: "up", OffGridState: "down"}
	tests := []struct {
		name    string
		a, b    string
		initial bool
		want    bool
	}{
		{name: "both up", a: "up", b: "up", want: true},
		{name: "one down is enough", a: "down", b: "up", initial: true, want: false},
		{name: "a sensor without a state has no vote", a: "unavailable", b: "up", want: true},
		{name: "no votes keeps up", a: "unknown", b: "unavailable", initial: true, want: true},
		{name: "no votes keeps down", a: "unknown", b: "unavailable", initial: false, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := testutil.NewEnv(t)
			env.MockHA.SetState(sensorA.EntityID, tt.a, nil)
			env.MockHA.SetState(sensorB.EntityID, tt.b, nil)
			require.NoError(t, env.StateMgr.SetBool("isGridAvailable", tt.initial))
			cfg := &EnergyConfig{Grid: GridConfig{Sensors: []GridSensor{sensorA, sensorB}}}
			m := NewManager(context.Background(), env.MockHA, env.StateMgr, cfg, env.Logger, false, nil, nil)
			require.NoError(t, m.Start())
			defer m.Stop()

			got, err := env.StateMgr.GetBool("isGridAvailable")
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
