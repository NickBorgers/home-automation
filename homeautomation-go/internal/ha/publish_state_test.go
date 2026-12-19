package ha

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestRestBaseURL(t *testing.T) {
	cases := map[string]string{
		"wss://ha.example.net/api/websocket":  "https://ha.example.net",
		"wss://ha.example.net/api/websocket/": "https://ha.example.net",
		"ws://localhost:8123/api/websocket":   "http://localhost:8123",
	}
	for wsURL, want := range cases {
		c := NewClient(wsURL, "token", zap.NewNop())
		assert.Equal(t, want, c.restBaseURL(), wsURL)
	}
}

func TestPublishStatePostsStateAndAttributes(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		assert.Equal(t, http.MethodPost, r.Method)
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&gotBody))
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	c := NewClient(strings.Replace(server.URL, "http://", "ws://", 1)+"/api/websocket", "secret", zap.NewNop())
	err := c.PublishState(t.Context(), "sensor.example_power", "1500", map[string]interface{}{
		"unit_of_measurement": "W",
	})

	require.NoError(t, err)
	assert.Equal(t, "/api/states/sensor.example_power", gotPath)
	assert.Equal(t, "Bearer secret", gotAuth)
	assert.Equal(t, "1500", gotBody["state"])
	assert.Equal(t, map[string]interface{}{"unit_of_measurement": "W"}, gotBody["attributes"])
}

func TestPublishStateReportsHTTPFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	c := NewClient(strings.Replace(server.URL, "http://", "ws://", 1)+"/api/websocket", "bad", zap.NewNop())
	err := c.PublishState(t.Context(), "sensor.example_power", "1", nil)

	assert.ErrorContains(t, err, "HTTP 401")
}
