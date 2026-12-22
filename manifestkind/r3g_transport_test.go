package manifestkind

import "testing"

// Round 3g, item 76: a broker word anywhere in a transport string makes it a broker; the single words "hub" and
// "local" are local only as the whole string.
func TestTransportWordsBrokerAnywhereLocalOnlyWhole(t *testing.T) {
	for _, s := range []string{"Azure IoT Hub", "IoT Hub", "azure-iot-hub", "MQTT over WebSockets", "AMQP over WebSocket", "Kafka (local)"} {
		if !BrokerTransport(s) || LocalTransport(s) {
			t.Errorf("%q: broker %v local %v, want broker only", s, BrokerTransport(s), LocalTransport(s))
		}
	}
	for _, s := range []string{"Azure SignalR Service", "SignalR hub", "local", "websocket", "hub"} {
		if BrokerTransport(s) || !LocalTransport(s) {
			t.Errorf("%q: broker %v local %v, want local only", s, BrokerTransport(s), LocalTransport(s))
		}
	}
	for s, want := range map[string]string{"MQTT over WebSockets": "mqtt", "AMQP over WebSocket": "amqp", "Azure IoT Hub": "iothub", "Kafka (local)": "kafka"} {
		if got := BrokerTransportLabel(s); got != want {
			t.Errorf("label of %q = %q, want %q", s, got, want)
		}
	}
}
