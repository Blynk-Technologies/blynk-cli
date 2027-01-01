package cmd

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Blynk-Technologies/blynk-cli/internal/ble"
	"github.com/Blynk-Technologies/blynk-cli/internal/config"
)

func savedNetworks(ssids ...string) *config.Config {
	cfg := &config.Config{}
	for _, s := range ssids {
		cfg.SetWiFi(s, config.WiFiNetwork{Password: "pw-" + s})
	}
	return cfg
}

func TestPickSavedNetworkStrongestSaved(t *testing.T) {
	cfg := savedNetworks("Office", "Lab")
	seen := []ble.Network{
		{SSID: "Neighbour", RSSI: -40}, // strongest, but not saved
		{SSID: "Lab", RSSI: -75},
		{SSID: "Office", RSSI: -55},
		{SSID: "office", RSSI: -30}, // different case: a different network
	}
	n, ok := pickSavedNetwork(cfg, seen)
	if !ok || n.SSID != "Office" {
		t.Errorf("picked %+v, %v; want Office", n, ok)
	}
}

func TestPickSavedNetworkNoneSaved(t *testing.T) {
	if _, ok := pickSavedNetwork(savedNetworks("Office"), []ble.Network{{SSID: "Cafe", RSSI: -50}}); ok {
		t.Error("picked a network that isn't saved")
	}
	if _, ok := pickSavedNetwork(&config.Config{}, nil); ok {
		t.Error("picked a network from an empty scan")
	}
}

func TestNeedsWiFi(t *testing.T) {
	tests := []struct {
		name string
		ifs  []ble.Interface
		want bool
	}{
		{"Edgent ESP32", []ble.Interface{{Name: "wifi", Scan: 1}}, true},
		{"gateway with ethernet", []ble.Interface{{Name: "wifi", Scan: 1}, {Name: "eth", Status: "ready"}}, false},
		{"cellular only", []ble.Interface{{Name: "cell"}}, false},
		{"no reply", nil, false},
	}
	for _, tt := range tests {
		if _, got := needsWiFi(tt.ifs); got != tt.want {
			t.Errorf("%s: needsWiFi = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestWiFiPasswordOrder(t *testing.T) {
	cfg := savedNetworks("Office")
	t.Setenv(wifiPassEnv, "from-env")

	if got, _ := wifiPassword(cfg, "Office", "from-flag", true); got != "from-flag" {
		t.Errorf("flag should win, got %q", got)
	}
	if got, _ := wifiPassword(cfg, "Office", "", true); got != "" {
		t.Errorf("an explicitly empty flag (open network) should win, got %q", got)
	}
	if got, _ := wifiPassword(cfg, "Office", "", false); got != "pw-Office" {
		t.Errorf("saved network should come before the env var, got %q", got)
	}
	if got, _ := wifiPassword(cfg, "Cafe", "", false); got != "from-env" {
		t.Errorf("env var should be used for an unsaved network, got %q", got)
	}
}

func TestWiFiPasswordWithoutTerminalSaysWhatToDo(t *testing.T) {
	t.Setenv(wifiPassEnv, "")
	os.Unsetenv(wifiPassEnv)

	// go test's stdin isn't a terminal, as for an agent or a script.
	_, err := wifiPassword(&config.Config{}, "Cafe", "", false)
	if err == nil || !strings.Contains(err.Error(), `blynk wifi add "Cafe"`) {
		t.Errorf("err = %v, want a hint to save the network", err)
	}
}

func TestVisibleNetworksLabel(t *testing.T) {
	seen := []ble.Network{{SSID: "B", RSSI: -70}, {SSID: "A", RSSI: -50}, {SSID: "B", RSSI: -60}}
	if got, want := visibleNetworksLabel(seen), `"A", "B"`; got != want {
		t.Errorf("label = %s, want %s (strongest first, each SSID once)", got, want)
	}
	if got := visibleNetworksLabel(nil); got != "none" {
		t.Errorf("label = %s, want none", got)
	}
}

func TestWiFiNetworkPasswordNeverInJSON(t *testing.T) {
	b, err := json.Marshal(config.WiFiNetwork{Password: "hunter22"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "hunter22") {
		t.Errorf("WiFiNetwork JSON leaks the password: %s", b)
	}
}
