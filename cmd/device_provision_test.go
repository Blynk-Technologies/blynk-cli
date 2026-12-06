package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/Blynk-Technologies/blynk-cli/internal/api"
	"github.com/Blynk-Technologies/blynk-cli/internal/ble"
)

func TestDefaultProvisionName(t *testing.T) {
	cases := map[string]string{
		"Blynk Modbus Gateway-F8XQ": "Modbus Gateway-F8XQ",
		"Blynk Device-JS3A":         "Device-JS3A",
		"Custom-1234":               "Custom-1234",
		"Blynk ":                    "Blynk ",
	}
	for in, want := range cases {
		if got := defaultProvisionName(in); got != want {
			t.Errorf("defaultProvisionName(%q) = %q, want %q", in, got, want)
		}
	}
}

var provisionTemplates = []api.Template{
	{ID: 349155, Name: "Modbus Gateway", TemplateIDs: []string{"TMPL4TuK3CZDs"}},
	{ID: 327719, Name: "DT NTN quickstart with RF9151", TemplateIDs: []string{"TMPL5rRPAJa1R"}},
}

func TestResolveTemplateTokenByTMPL(t *testing.T) {
	client := mockTemplateServer(t, provisionTemplates)
	tpl, err := resolveTemplateToken(client, "TMPL5rRPAJa1R")
	if err != nil || tpl.ID != 327719 {
		t.Fatalf("tpl=%+v err=%v", tpl, err)
	}
}

func TestTemplateForDeviceUsesReportedTemplate(t *testing.T) {
	client := mockTemplateServer(t, provisionTemplates)
	tpl, err := templateForDevice(client, &ble.Info{FwType: "0.1.0", TmplID: "TMPL4TuK3CZDs"})
	if err != nil || tpl.ID != 349155 {
		t.Fatalf("tpl=%+v err=%v", tpl, err)
	}
}

func TestTemplateForDeviceUnknownReportedTemplateIsError(t *testing.T) {
	client := mockTemplateServer(t, provisionTemplates)
	_, err := templateForDevice(client, &ble.Info{TmplID: "TMPLnotHere00"})
	if err == nil || !strings.Contains(err.Error(), "TMPLnotHere00") {
		t.Fatalf("err = %v, want one naming the reported template", err)
	}
}

func TestTemplateForDeviceDynamicWithYesIsError(t *testing.T) {
	flagYes = true
	t.Cleanup(func() { flagYes = false })
	client := mockTemplateServer(t, provisionTemplates)
	_, err := templateForDevice(client, &ble.Info{FwType: "DYNAMIC", TmplID: "DYNAMIC"})
	if err == nil || !strings.Contains(err.Error(), "--template") {
		t.Fatalf("err = %v, want a hint to pass --template", err)
	}
}

func TestSortByRSSIStrongestFirst(t *testing.T) {
	ps := []ble.Peripheral{{Name: "far", RSSI: -85}, {Name: "near", RSSI: -54}, {Name: "mid", RSSI: -70}}
	sortByRSSI(ps)
	if ps[0].Name != "near" || ps[1].Name != "mid" || ps[2].Name != "far" {
		t.Errorf("order = %+v", ps)
	}
}

func TestPickPeripheral(t *testing.T) {
	gw := ble.Peripheral{Name: "Blynk Modbus Gateway-F8XQ", Address: "2C:3B:70:E9:25:EC"}
	pi := ble.Peripheral{Name: "Blynk Device-JS3A", Address: "E4:5F:01:ED:56:E7"}

	if p, err := pickPeripheral([]ble.Peripheral{gw}, "", time.Second); err != nil || p.Address != gw.Address {
		t.Errorf("single device: p=%+v err=%v", p, err)
	}

	_, err := pickPeripheral([]ble.Peripheral{gw, pi}, "", time.Second)
	if err == nil || !strings.Contains(err.Error(), "--ble-name") || !strings.Contains(err.Error(), "JS3A") {
		t.Errorf("two devices should be an error listing both and suggesting --ble-name, got %v", err)
	}

	_, err = pickPeripheral(nil, "F8XQ", time.Second)
	if err == nil || !strings.Contains(err.Error(), "F8XQ") {
		t.Errorf("no match should mention the filter, got %v", err)
	}
}
