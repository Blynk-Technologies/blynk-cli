package cmd

import (
	"strings"
	"testing"

	"github.com/Blynk-Technologies/blynk-cli/internal/ble"
)

func TestInterfaceLabel(t *testing.T) {
	zero, one := 0, 1
	cases := []struct {
		in   ble.Interface
		want string
	}{
		{ble.Interface{Name: "wifi", MAC: "EC:DA:3B:BE:BE:44", FiveGHz: &zero}, "EC:DA:3B:BE:BE:44, 2.4 GHz only"},
		{ble.Interface{Name: "wifi", MAC: "EC:DA:3B:BE:BE:44", FiveGHz: &one}, "EC:DA:3B:BE:BE:44, 2.4/5 GHz"},
		{ble.Interface{Name: "eth", MAC: "B4:E6:2D:DF:62:CD", Status: "unavailable"}, "B4:E6:2D:DF:62:CD, unavailable"},
		{ble.Interface{Name: "cell", IMEI: "351234567890123"}, "IMEI 351234567890123"},
		{ble.Interface{Name: "eth", Status: "ready"}, "ready"}, // gateway fallback entry
		{ble.Interface{Name: "eth"}, "present"},
	}
	for _, c := range cases {
		if got := interfaceLabel(c.in); got != c.want {
			t.Errorf("interfaceLabel(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDeviceInfoTableSkipsMissingFields(t *testing.T) {
	// A gateway: no firmware reply, firmware type differs from template.
	d := &bleDeviceInfo{Name: "Blynk Modbus Gateway-F8XQ", Address: "2C:3B:70:E9:25:EC", RSSI: -60,
		Info: &ble.Info{Vendor: "Blynk", TmplID: "DYNAMIC", FwType: "DYNAMIC", FwVer: "0.1.0"}}
	var fields []string
	for _, r := range deviceInfoTable(d).Rows {
		fields = append(fields, r[0])
	}
	got := strings.Join(fields, ",")
	if strings.Contains(got, "firmware_build") || strings.Contains(got, "firmware_type") || strings.Contains(got, "uid") {
		t.Errorf("fields = %s; want no firmware_build/firmware_type/uid for a gateway", got)
	}
	if !strings.Contains(got, "flashable") {
		t.Errorf("fields = %s; flashable should always be shown", got)
	}
}
