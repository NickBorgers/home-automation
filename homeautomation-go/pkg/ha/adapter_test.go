package ha

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"homeautomation/internal/ha"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeInternalClient implements only SubscribeMQTT. Other methods panic.
type fakeInternalClient struct {
	ha.HAClient
	topic   string
	handler ha.MQTTHandler
	err     error
}

func (f *fakeInternalClient) SubscribeMQTT(topic string, handler ha.MQTTHandler) (ha.Subscription, error) {
	f.topic = topic
	f.handler = handler
	if f.err != nil {
		return nil, f.err
	}
	return fakeSubscription{}, nil
}

type fakeSubscription struct{}

func (fakeSubscription) Unsubscribe() error { return nil }

func TestClientAdapter_SubscribeMQTT_ForwardsMessages(t *testing.T) {
	inner := &fakeInternalClient{}
	client := WrapClient(inner)
	subscriber, ok := client.(MQTTSubscriber)
	require.True(t, ok)

	var got []MQTTMessage
	sub, err := subscriber.SubscribeMQTT("sensors/#", func(msg MQTTMessage) { got = append(got, msg) })
	require.NoError(t, err)
	require.NotNil(t, sub)
	assert.Equal(t, "sensors/#", inner.topic)

	inner.handler(ha.MQTTMessage{Topic: "sensors/porch", Payload: "on", QoS: 1, Retain: true})
	inner.handler(ha.MQTTMessage{Topic: "sensors/#", Resubscribed: true})
	assert.Equal(t, []MQTTMessage{
		{Topic: "sensors/porch", Payload: "on", QoS: 1, Retain: true},
		{Topic: "sensors/#", Resubscribed: true},
	}, got)
}

func TestClientAdapter_SubscribeMQTT_ReturnsError(t *testing.T) {
	inner := &fakeInternalClient{err: errors.New("not connected")}
	_, err := WrapClient(inner).(MQTTSubscriber).SubscribeMQTT("sensors/#", func(MQTTMessage) {})
	require.EqualError(t, err, "not connected")
}

// fakeResponseClient implements only CallServiceWithResponse. Other methods panic.
type fakeResponseClient struct {
	ha.HAClient
	ctx             context.Context
	domain, service string
	data            map[string]interface{}
	result          json.RawMessage
	err             error
}

func (f *fakeResponseClient) CallServiceWithResponse(ctx context.Context, domain, service string, data map[string]interface{}) (json.RawMessage, error) {
	f.ctx, f.domain, f.service, f.data = ctx, domain, service, data
	return f.result, f.err
}

func TestClientAdapter_CallServiceWithResponse_ForwardsCallAndResult(t *testing.T) {
	inner := &fakeResponseClient{result: json.RawMessage(`{"response":{"weather.home":{"forecast":[]}}}`)}
	caller, ok := WrapClient(inner).(ServiceResponseCaller)
	require.True(t, ok, "the client from WrapClient must offer service responses")

	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "caller")
	data := map[string]interface{}{"entity_id": "weather.home", "type": "hourly"}
	result, err := caller.CallServiceWithResponse(ctx, "weather", "get_forecasts", data)

	require.NoError(t, err)
	assert.JSONEq(t, `{"response":{"weather.home":{"forecast":[]}}}`, string(result))
	assert.Equal(t, "caller", inner.ctx.Value(ctxKey{}))
	assert.Equal(t, "weather", inner.domain)
	assert.Equal(t, "get_forecasts", inner.service)
	assert.Equal(t, data, inner.data)
}

func TestClientAdapter_CallServiceWithResponse_ReturnsError(t *testing.T) {
	inner := &fakeResponseClient{err: errors.New("HA error: not_found - entity not found")}
	result, err := WrapClient(inner).(ServiceResponseCaller).CallServiceWithResponse(context.Background(), "weather", "get_forecasts", nil)
	require.EqualError(t, err, "HA error: not_found - entity not found")
	assert.Nil(t, result)
}
