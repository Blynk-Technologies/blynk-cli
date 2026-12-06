package cmd

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Blynk-Technologies/blynk-cli/internal/ble"
	"github.com/Blynk-Technologies/blynk-cli/internal/output"
	"github.com/spf13/cobra"
)

// bleDeviceInfo is everything device info could learn about one device.
// Firmware and Interfaces are nil when the device doesn't answer those
// queries (older firmware, or gateways that don't implement them).
type bleDeviceInfo struct {
	Name       string            `json:"name"`
	Address    string            `json:"address"`
	RSSI       int16             `json:"rssi"`
	Info       *ble.Info         `json:"info"`
	Firmware   *ble.FirmwareInfo `json:"firmware,omitempty"`
	Interfaces []ble.Interface   `json:"interfaces,omitempty"`
	Flashable  bool              `json:"flashable"` // device flash can update it
}

func deviceInfoCmd() *cobra.Command {
	var bleName string
	var scanTimeout, connectTimeout time.Duration

	var cmd *cobra.Command
	cmd = &cobra.Command{
		Use:   "info [ble-name]",
		Short: "Ask a device in provisioning mode about its firmware, chip and network interfaces",
		Long: `Connects to a device advertising Blynk BLE provisioning and asks it what it
is, without changing anything on it: firmware version and template,
build date, chip and image size (Edgent ESP-IDF with Bluetooth OTA),
network interfaces with their MAC addresses, and whether device flash can
update it. No Blynk server or profile is involved.

Fields a device doesn't report are left out. -o json gives the full
replies, for scripts.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) == 1 {
				if cmd.Flags().Changed("ble-name") && args[0] != bleName {
					return fmt.Errorf("both a positional argument (%q) and --ble-name (%q) were given; use only one", args[0], bleName)
				}
				bleName = args[0]
			}

			// Progress goes to stderr so -o json/yaml stays clean on stdout.
			fmt.Fprintln(os.Stderr, "Scanning for devices in provisioning mode...")
			p, err := scanOne(bleName, scanTimeout)
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "Connecting to %q (%s)...\n", p.Name, p.Address)
			sess, err := ble.Dial(p, connectTimeout)
			if err != nil {
				return err
			}
			defer sess.Close()

			d, err := queryDevice(sess, p)
			if err != nil {
				return err
			}
			return output.Render(os.Stdout, flagOutput, d, deviceInfoTable(d))
		},
	}

	cmd.Flags().StringVar(&bleName, "ble-name", "", "Only query a device whose advertised name contains this, e.g. its HX78 suffix")
	cmd.Flags().DurationVar(&scanTimeout, "scan-timeout", 30*time.Second, "How long to look for an advertising device")
	cmd.Flags().DurationVar(&connectTimeout, "connect-timeout", 30*time.Second, "How long to wait for the Bluetooth link (Windows can take ~15 s)")
	return cmd
}

// queryDevice asks an open session everything it can. info is required;
// the rest is best effort, with short waits, since a device that doesn't
// know a query may simply never answer it.
func queryDevice(sess *ble.Session, p ble.Peripheral) (*bleDeviceInfo, error) {
	d := &bleDeviceInfo{Name: p.Name, Address: p.Address, RSSI: p.RSSI, Flashable: sess.SupportsOTA()}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	info, err := sess.Info(ctx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("read device info: %w", err)
	}
	d.Info = info

	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	if fw, err := sess.Firmware(ctx); err == nil {
		d.Firmware = fw
	}
	cancel()

	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	if ifs, err := sess.Interfaces(ctx); err == nil {
		d.Interfaces = ifs
	}
	cancel()
	return d, nil
}

func deviceInfoTable(d *bleDeviceInfo) *output.Table {
	t := &output.Table{Headers: []string{"FIELD", "VALUE"}}
	add := func(field, value string) {
		if value != "" {
			t.Rows = append(t.Rows, []string{field, value})
		}
	}

	add("name", d.Name)
	add("address", d.Address)
	add("rssi", strconv.Itoa(int(d.RSSI)))
	add("vendor", d.Info.Vendor)
	add("template", d.Info.TmplID)
	if d.Info.FwType != d.Info.TmplID {
		add("firmware_type", d.Info.FwType) // Edgent defaults it to the template id
	}
	add("firmware_version", d.Info.FwVer)
	if fw := d.Firmware; fw != nil {
		add("firmware_build", fw.Build)
		add("chip", fw.Target)
		add("sdk", fw.SDK)
		if fw.App > 0 && fw.Part > 0 {
			add("image_size", fmt.Sprintf("%s of %s partition (%d%%)", humanBytes(int64(fw.App)), humanBytes(int64(fw.Part)), fw.App*100/fw.Part))
		}
		add("image_md5", fw.MD5)
	}
	add("uid", d.Info.UID)
	add("capabilities", strings.Join(d.Info.Caps, ", "))
	add("flashable", map[bool]string{true: "yes (device flash)", false: "no"}[d.Flashable])
	for _, i := range d.Interfaces {
		add("interface_"+i.Name, interfaceLabel(i))
	}
	return t
}

// interfaceLabel summarises one network interface for the table, e.g.
// "EC:DA:3B:BE:BE:44, 2.4 GHz only" or "IMEI 351234567890123".
func interfaceLabel(i ble.Interface) string {
	var parts []string
	if i.MAC != "" {
		parts = append(parts, i.MAC)
	}
	if i.IMEI != "" {
		parts = append(parts, "IMEI "+i.IMEI)
	}
	if i.ICCID != "" {
		parts = append(parts, "ICCID "+i.ICCID)
	}
	if i.Status != "" {
		parts = append(parts, i.Status)
	}
	if i.FiveGHz != nil {
		parts = append(parts, map[bool]string{false: "2.4 GHz only", true: "2.4/5 GHz"}[*i.FiveGHz == 1])
	}
	if len(parts) == 0 {
		return "present"
	}
	return strings.Join(parts, ", ")
}
