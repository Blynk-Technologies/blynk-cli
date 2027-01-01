package ble

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// fakeDevice answers each write with the replies registered for that
// message type, standing in for the radio.
type fakeDevice struct {
	t       *testing.T
	in      chan []byte
	replies map[string][]string
	written []map[string]any
}

func newFakeSession(t *testing.T, mtu int, replies map[string][]string) (*Session, *fakeDevice) {
	f := &fakeDevice{t: t, in: make(chan []byte, 32), replies: replies}
	s := &Session{
		write: func(b []byte) error {
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatalf("wrote invalid JSON %q: %v", b, err)
			}
			f.written = append(f.written, m)
			for _, r := range f.replies[m["t"].(string)] {
				f.in <- []byte(r)
			}
			return nil
		},
		in:  f.in,
		MTU: mtu,
	}
	return s, f
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), time.Second)
	t.Cleanup(cancel)
	return c
}

// Real exchange with the Linux Modbus gateway on an EG5120 (2026-11-03).
var gatewayReplies = map[string][]string{
	"info":    {`{"t": "info", "vendor": "Blynk", "tmpl_id": "DYNAMIC", "fw_type": "DYNAMIC", "fw_ver": "0.1.0", "name": "Blynk Modbus Gateway-F8XQ"}`},
	"set":     {`{"t": "set_ok"}`},
	"connect": {`{"t": "connecting"}`, `{"t": "status", "s": "connecting_cloud"}`, `{"t": "status", "s": "connected"}`},
}

func TestProvisionHappyPath(t *testing.T) {
	s, f := newFakeSession(t, 517, gatewayReplies)

	info, err := s.Info(ctx(t))
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if !info.Dynamic() || info.Name != "Blynk Modbus Gateway-F8XQ" || info.FwVer != "0.1.0" {
		t.Errorf("info = %+v", info)
	}

	cfg := Config{Token: strings.Repeat("a", 32), Host: "fra1.blynk.cloud", TemplateID: "TMPL4TuK3CZDs"}
	if err := s.Configure(ctx(t), cfg); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	set := f.written[1]
	if set["blynk"] != cfg.Token || set["host"] != "fra1.blynk.cloud" || set["templateId"] != "TMPL4TuK3CZDs" {
		t.Errorf("set = %v", set)
	}
	if _, present := set["if"]; present {
		t.Error(`"if" should be omitted without Wi-Fi credentials`)
	}

	var stages []string
	if err := s.Connect(ctx(t), func(stage string) { stages = append(stages, stage) }); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if got, want := strings.Join(stages, ","), "connecting,connecting_cloud"; got != want {
		t.Errorf("stages = %s, want %s", got, want)
	}
}

func TestConfigureOmitsEmptyTemplateAndSendsWiFi(t *testing.T) {
	s, f := newFakeSession(t, 0, gatewayReplies)
	cfg := Config{Token: strings.Repeat("a", 32), Host: "h", WiFiSSID: "net", WiFiPass: "pw"}
	if err := s.Configure(ctx(t), cfg); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	set := f.written[0]
	if _, present := set["templateId"]; present {
		t.Error("templateId should be omitted when empty (fixed firmware rejects unknown keys)")
	}
	if set["if"] != "wifi" || set["ssid"] != "net" || set["pass"] != "pw" {
		t.Errorf("set = %v", set)
	}
}

func TestConfigureRejectsBadToken(t *testing.T) {
	s, f := newFakeSession(t, 0, gatewayReplies)
	if err := s.Configure(ctx(t), Config{Token: "short"}); err == nil {
		t.Fatal("expected an error for a short token")
	}
	if len(f.written) != 0 {
		t.Error("nothing should be sent for an invalid token")
	}
}

func TestSetFailIsAnError(t *testing.T) {
	s, _ := newFakeSession(t, 0, map[string][]string{"set": {`{"t": "set_fail"}`}})
	err := s.Configure(ctx(t), Config{Token: strings.Repeat("a", 32)})
	if err == nil || !strings.Contains(err.Error(), "set_fail") {
		t.Fatalf("err = %v, want set_fail", err)
	}
}

func TestNetFailDuringConnectIsAnError(t *testing.T) {
	s, _ := newFakeSession(t, 0, map[string][]string{
		"connect": {`{"t": "connecting"}`, `{"t": "status", "s": "connecting_net"}`, `{"t": "net_fail", "reason": "sim_wrong_pin"}`},
	})
	err := s.Connect(ctx(t), nil)
	if err == nil || !strings.Contains(err.Error(), "sim_wrong_pin") {
		t.Fatalf("err = %v, want net_fail with reason", err)
	}
}

func TestSendRejectsMessageOverMTU(t *testing.T) {
	s, f := newFakeSession(t, 23, gatewayReplies) // BLE's minimum MTU: 20-byte writes
	err := s.Configure(ctx(t), Config{Token: strings.Repeat("a", 32), Host: "fra1.blynk.cloud"})
	if err == nil || !strings.Contains(err.Error(), "MTU") {
		t.Fatalf("err = %v, want an MTU error", err)
	}
	if len(f.written) != 0 {
		t.Error("an oversized message should not be written")
	}
}

func TestTimeoutWithoutReply(t *testing.T) {
	s, _ := newFakeSession(t, 0, nil)
	c, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.Info(c); err == nil {
		t.Fatal("expected a timeout")
	}
}

func TestIgnoresNonJSONNotifications(t *testing.T) {
	s, f := newFakeSession(t, 0, nil)
	f.in <- []byte("garbage")
	f.in <- []byte(`{"t": "info", "name": "x"}`)
	f.replies = nil
	info, err := s.Info(ctx(t))
	if err != nil || info.Name != "x" {
		t.Fatalf("info=%+v err=%v", info, err)
	}
}

func TestInterfaces(t *testing.T) {
	// Edgent ESP-IDF (format from provisioning_svr.c) and a Linux gateway
	// (blynk-provisioning _ble.py) side by side.
	s, _ := newFakeSession(t, 517, map[string][]string{"ifs": {
		`{"t":"ifs_start"}`,
		`{"t":"if","name":"wifi","mac":"ec:da:3b:be:be:44","scan":1,"static_ip":1,"5ghz":0}`,
		`{"t":"if","name":"eth","mac":"B4:E6:2D:DF:62:CD","status":"unavailable","static_ip":1}`,
		`{"t":"if","name":"cell","imei":"351234567890123","imsi":"","iccid":"8944500000000000000","scan":0,"pin":0,"apn":1}`,
		`{"t":"ifs_end"}`,
	}})
	ifs, err := s.Interfaces(ctx(t))
	if err != nil {
		t.Fatalf("Interfaces: %v", err)
	}
	if len(ifs) != 3 || ifs[0].MAC != "ec:da:3b:be:be:44" || ifs[1].Status != "unavailable" || ifs[2].IMEI != "351234567890123" {
		t.Errorf("ifs = %+v", ifs)
	}
}

func TestInfoWithUIDAndCaps(t *testing.T) {
	// Real reply from the HX78 test board on the ble_ota branch (2026-12-06).
	s, _ := newFakeSession(t, 517, map[string][]string{"info": {
		`{"t":"info","vendor":"Blynk","tmpl_id":"TMPLbleOTAtst","fw_type":"TMPLbleOTAtst","fw_ver":"0.0.2","name":"Blynk BLE OTA Test-HX78","uid":"37bb05c2-df12-48b6-9fd7-2d443b8e9295","caps":["live_status"]}`,
	}})
	info, err := s.Info(ctx(t))
	if err != nil || info.UID != "37bb05c2-df12-48b6-9fd7-2d443b8e9295" || len(info.Caps) != 1 || info.FwVer != "0.0.2" {
		t.Fatalf("info=%+v err=%v", info, err)
	}
}

func TestScanNetworks(t *testing.T) {
	s, _ := newFakeSession(t, 517, map[string][]string{
		"scan": {
			`{"t":"scan_start"}`,
			`{"t":"scan","ssid":"Office","bssid":"AA:BB:CC:DD:EE:01","rssi":-52,"sec":"WPA2","ch":6}`,
			`{"t":"scan","ssid":"","bssid":"AA:BB:CC:DD:EE:02","rssi":-40,"sec":"WPA2","ch":1}`,
			`{"t":"scan","ssid":"Guest","bssid":"AA:BB:CC:DD:EE:03","rssi":-70,"sec":"OPEN","ch":11}`,
			`{"t":"scan_end"}`,
		},
	})
	nets, err := s.ScanNetworks(ctx(t))
	if err != nil {
		t.Fatalf("ScanNetworks: %v", err)
	}
	if len(nets) != 2 || nets[0].SSID != "Office" || nets[0].RSSI != -52 || nets[1].SSID != "Guest" || nets[1].Sec != "OPEN" {
		t.Errorf("nets = %+v (hidden network should be skipped)", nets)
	}
}

func TestScanNetworksNoWiFi(t *testing.T) {
	s, _ := newFakeSession(t, 517, map[string][]string{"scan": {`{"t":"error","msg":"no wifi"}`}})
	if _, err := s.ScanNetworks(ctx(t)); err == nil || !strings.Contains(err.Error(), "no wifi") {
		t.Errorf("err = %v, want the device's no wifi error", err)
	}
}

func TestInterfaceScanFlag(t *testing.T) {
	s, _ := newFakeSession(t, 517, map[string][]string{"ifs": {
		`{"t":"ifs_start"}`,
		`{"t":"if","name":"wifi","mac":"AA:BB:CC:DD:EE:FF","scan":1,"5ghz":0,"static_ip":0}`,
		`{"t":"ifs_end"}`,
	}})
	ifs, err := s.Interfaces(ctx(t))
	if err != nil {
		t.Fatalf("Interfaces: %v", err)
	}
	if len(ifs) != 1 || ifs[0].Scan != 1 {
		t.Errorf("ifs = %+v, want one wifi interface with scan=1", ifs)
	}
}
