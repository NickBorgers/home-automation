package integration

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	pkgha "homeautomation/pkg/ha"
	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScenario_ExternalPlugin_GetsServiceResponseThroughPublicClient covers a
// plugin built outside this module. It sees only the public pkg/ha client, as
// an external plugin does through plugin.Context. It must still be able to
// read data that a service returns, such as weather.get_forecasts.
func TestScenario_ExternalPlugin_GetsServiceResponseThroughPublicClient(t *testing.T) {
	t.Log("GIVEN: an external plugin with only the public Home Assistant client")
	env, err := testutil.NewTestEnv("localhost:18392", "test_token")
	require.NoError(t, err)
	defer env.Cleanup()

	caller, ok := env.HAClient.(pkgha.ServiceResponseCaller)
	require.True(t, ok, "the public client must offer service responses")

	t.Log("GIVEN: one weather entity returns a forecast and another fails")
	env.Server.SetServiceResponder("weather", "get_forecasts", func(call testutil.ServiceCall) (interface{}, error) {
		entity, _ := call.ServiceData["entity_id"].(string)
		call.ServiceData["entity_id"] = "weather.changed"
		if entity == "weather.invalid" {
			return make(chan int), nil
		}
		if entity != "weather.home" {
			return nil, errors.New("entity not found")
		}
		return map[string]interface{}{
			entity: map[string]interface{}{
				"forecast": []map[string]interface{}{{"datetime": "2026-01-01T12:00:00+00:00", "temperature": 41.5}},
			},
		}, nil
	})

	t.Log("WHEN: the plugin asks for the working entity's forecast")
	result, err := caller.CallServiceWithResponse(context.Background(), "weather", "get_forecasts",
		map[string]interface{}{"entity_id": "weather.home", "type": "hourly"})

	t.Log("THEN: it receives the response data, and the server records the call")
	require.NoError(t, err)
	var body struct {
		Response map[string]struct {
			Forecast []struct {
				Temperature float64 `json:"temperature"`
			} `json:"forecast"`
		} `json:"response"`
	}
	require.NoError(t, json.Unmarshal(result, &body))
	require.Len(t, body.Response["weather.home"].Forecast, 1)
	assert.Equal(t, 41.5, body.Response["weather.home"].Forecast[0].Temperature)
	assert.NotNil(t, env.Server.FindServiceCall("weather", "get_forecasts", "weather.home"))

	t.Log("WHEN: the plugin asks for the failing entity's forecast")
	result, err = caller.CallServiceWithResponse(context.Background(), "weather", "get_forecasts",
		map[string]interface{}{"entity_id": "weather.missing", "type": "hourly"})

	t.Log("THEN: it receives the error and no data")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "entity not found")
	assert.Nil(t, result)
	assert.Equal(t, 2, env.Server.CountServiceCalls("weather", "get_forecasts"))

	t.Log("WHEN: the fixture returns data that cannot be encoded")
	result, err = caller.CallServiceWithResponse(context.Background(), "weather", "get_forecasts",
		map[string]interface{}{"entity_id": "weather.invalid"})
	t.Log("THEN: the plugin receives a fixture error")
	require.ErrorContains(t, err, "encode mock service response")
	assert.Nil(t, result)
}
