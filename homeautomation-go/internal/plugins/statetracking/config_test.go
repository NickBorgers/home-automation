package statetracking

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ConfigFileName)
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

func TestLoadConfig_MissingFileIsEmpty(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join(t.TempDir(), ConfigFileName))
	require.NoError(t, err)
	assert.Empty(t, cfg.MasterBedroomDoorSensor)
}

func TestLoadConfig_Sensor(t *testing.T) {
	cfg, err := LoadConfig(writeConfig(t, "master_bedroom_door_sensor: binary_sensor.example_door\n"))
	require.NoError(t, err)
	assert.Equal(t, "binary_sensor.example_door", cfg.MasterBedroomDoorSensor)
}

func TestLoadConfig_RejectsNonBinarySensor(t *testing.T) {
	for _, id := range []string{"input_boolean.door", "binary_sensor.", "door"} {
		_, err := LoadConfig(writeConfig(t, "master_bedroom_door_sensor: "+id+"\n"))
		assert.Error(t, err, id)
	}
}

func TestLoadConfig_CommentsOnlyIsEmpty(t *testing.T) {
	cfg, err := LoadConfig(writeConfig(t, "---\n# nothing set\n"))
	require.NoError(t, err)
	assert.Empty(t, cfg.MasterBedroomDoorSensor)
}

func TestLoadConfig_GuestAsleepWhenEmpty(t *testing.T) {
	cfg, err := LoadConfig(writeConfig(t, "guest_asleep_when_empty:\n  areas: [den, galley]\n  empty_for: 20m\n"))
	require.NoError(t, err)
	require.NotNil(t, cfg.GuestAsleepWhenEmpty)
	assert.Equal(t, []string{"den", "galley"}, cfg.GuestAsleepWhenEmpty.Areas)
	assert.Equal(t, 20*time.Minute, cfg.GuestAsleepWhenEmpty.EmptyFor)
}

func TestLoadConfig_RejectsBadGuestAsleepWhenEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"no areas":       "guest_asleep_when_empty:\n  empty_for: 20m\n",
		"blank area":     "guest_asleep_when_empty:\n  areas: [den, \"\"]\n  empty_for: 20m\n",
		"no empty_for":   "guest_asleep_when_empty:\n  areas: [den]\n",
		"negative wait":  "guest_asleep_when_empty:\n  areas: [den]\n  empty_for: -1m\n",
		"not a duration": "guest_asleep_when_empty:\n  areas: [den]\n  empty_for: soon\n",
	} {
		_, err := LoadConfig(writeConfig(t, body))
		assert.Error(t, err, name)
	}
}
