package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Blynk-Technologies/blynk-cli/internal/api"
	"github.com/Blynk-Technologies/blynk-cli/internal/ble"
	"github.com/Blynk-Technologies/blynk-cli/internal/output"
	"github.com/spf13/cobra"
)

func deviceProvisionCmd() *cobra.Command {
	var templateFlag, nameFlag, deviceFlag, bleName, wifiSSID, wifiPass string
	var scanTimeout, connectTimeout, onlineTimeout time.Duration

	cmd := &cobra.Command{
		Use:   "provision",
		Short: "Create a device and pair it over Bluetooth, in place of the mobile app",
		Long: `Finds a device advertising Blynk BLE provisioning, creates a Blynk device
for it (or reuses one with --device), hands it the auth token and server
over Bluetooth, and waits for it to come online. The token is never printed.

Without --template, firmware that reports its own template is matched to
it automatically; template-free (DYNAMIC) firmware gets a template picker.

  blynk device provision
  blynk device provision --template "Modbus Gateway"
  blynk device provision --template TMPL4TuK3CZDs --ble-name F8XQ --name "Pump room gateway"
  blynk device provision --device 576285          # retry / re-pair an existing device
  blynk device provision --template "T-Vending" --wifi-ssid MyNet   # ESP32 on a given network

A Wi-Fi-only board (such as an ESP32) given no --wifi-ssid joins the
strongest saved network it can see; save networks once with "blynk wifi add".`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if templateFlag != "" && deviceFlag != "" {
				return errors.New("pass --template (create a new device) or --device (pair an existing one), not both")
			}
			if deviceFlag != "" && nameFlag != "" {
				return errors.New("--name only applies when creating a device with --template")
			}

			client, err := requireClient()
			if err != nil {
				return err
			}

			// Resolve whatever was given on the command line before
			// touching the radio, so a typo fails fast. With neither flag,
			// the template comes from the device's info reply below.
			var existing *api.Device
			var tpl *api.Template
			if deviceFlag != "" {
				d, err := resolveDeviceToken(client, deviceFlag)
				if err != nil {
					return fmt.Errorf("resolve device %q: %w", deviceFlag, err)
				}
				if existing, err = client.GetDevice(d.ID); err != nil {
					return err
				}
				if tpl, err = client.GetTemplate(existing.TemplateID); err != nil {
					return fmt.Errorf("get template %d: %w", existing.TemplateID, err)
				}
			} else if templateFlag != "" {
				if tpl, err = resolveTemplateToken(client, templateFlag); err != nil {
					return fmt.Errorf("resolve template %q: %w", templateFlag, err)
				}
			}
			if tpl != nil && len(tpl.TemplateIDs) == 0 {
				return fmt.Errorf("template %s has no alphanumeric template id (TMPL...)", templateLabel(tpl.ID, tpl.Name))
			}

			conf, err := loadConfig()
			if err != nil {
				return err
			}
			if wifiSSID != "" {
				if wifiPass, err = wifiPassword(conf, wifiSSID, wifiPass, cmd.Flags().Changed("wifi-pass")); err != nil {
					return err
				}
			}

			fmt.Println("Scanning for devices in provisioning mode...")
			scanCtx, cancel := context.WithTimeout(context.Background(), scanTimeout)
			found, err := ble.Scan(scanCtx, bleName, 2*time.Second, nil)
			cancel()
			if err != nil {
				return err
			}
			p, err := pickPeripheral(found, bleName, scanTimeout)
			if err != nil {
				return err
			}

			fmt.Printf("Connecting to %q (%s)...\n", p.Name, p.Address)
			sess, err := ble.Dial(p, connectTimeout)
			if err != nil {
				return err
			}
			defer sess.Close()

			infoCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			info, err := sess.Info(infoCtx)
			cancel()
			if err != nil {
				return fmt.Errorf("read device info: %w", err)
			}
			fmt.Printf("✓ Connected: firmware %s %s, template %s\n", info.FwType, info.FwVer, info.TmplID)

			if tpl == nil {
				if tpl, err = templateForDevice(client, info); err != nil {
					return err
				}
			}
			// Fixed firmware has its template baked in; pairing it with a
			// device on another template would never work.
			if !info.Dynamic() && info.TmplID != "" && !slices.Contains(tpl.TemplateIDs, info.TmplID) {
				return fmt.Errorf("%q runs firmware for template %s, but %s is %s", p.Name, info.TmplID, templateLabel(tpl.ID, tpl.Name), strings.Join(tpl.TemplateIDs, "/"))
			}
			tmplID := tpl.TemplateIDs[0]
			if !info.Dynamic() && info.TmplID != "" {
				tmplID = info.TmplID // checked above to be one of tpl's ids
			}

			if wifiSSID == "" {
				if wifiSSID, wifiPass, err = chooseWiFi(sess, conf); err != nil {
					return err
				}
			}

			name := nameFlag
			if name == "" {
				name = defaultProvisionName(p.Name)
			}
			overWiFi := ""
			if wifiSSID != "" {
				overWiFi = fmt.Sprintf(" on Wi-Fi %q", wifiSSID)
			}
			prompt := fmt.Sprintf("About to create device %q on template %s and pair %q with it%s. Continue?", name, templateLabel(tpl.ID, tpl.Name), p.Name, overWiFi)
			if existing != nil {
				prompt = fmt.Sprintf("About to pair %q with existing device %q (id %d)%s. Continue?", p.Name, existing.Name, existing.ID, overWiFi)
			}
			if !confirm(prompt) {
				fmt.Println("Cancelled.")
				return nil
			}

			d := existing
			if d == nil {
				if d, err = client.CreateDevice(api.CreateDeviceRequest{TemplateID: tmplID, Name: name, OrgID: flagOrgID}); err != nil {
					return fmt.Errorf("create device: %w", err)
				}
				fmt.Printf("✓ Device %d %q created\n", d.ID, d.Name)
			}
			if d.Token == "" {
				return fmt.Errorf("device %d came back without an auth token", d.ID)
			}
			// From here on a failure leaves a device that exists but isn't
			// paired; say how to retry without creating another one.
			retry := func(err error) error {
				return fmt.Errorf("%w\ndevice %d exists but isn't paired; retry with `blynk device provision --device %d`", err, d.ID, d.ID)
			}

			cfg := ble.Config{Token: d.Token, Host: client.Server, WiFiSSID: wifiSSID, WiFiPass: wifiPass}
			if info.Dynamic() {
				cfg.TemplateID = tmplID
			}
			// Joining Wi-Fi or a cellular network can take a while.
			pairCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := sess.Configure(pairCtx, cfg); err != nil {
				return retry(fmt.Errorf("send credentials: %w", err))
			}
			fmt.Printf("✓ Sent credentials (server %s)\n", client.Server)
			err = sess.Connect(pairCtx, func(stage string) {
				if label, ok := provisionStageLabels[stage]; ok {
					fmt.Printf("  %s\n", label)
				}
			})
			if err != nil {
				return retry(err)
			}
			sess.Close()
			fmt.Println("  device reports connected")

			// The device's "connected" can just mean it saved the token
			// (the edge agent says it before reaching Blynk), so say what
			// we're waiting for rather than look hung.
			fmt.Printf("Waiting up to %s for Blynk to see it online...\n", onlineTimeout)
			if err := waitOnline(client, d.ID, onlineTimeout); err != nil {
				// Pairing itself succeeded, so re-pairing won't help; the
				// usual cause is the device having no route to the server.
				return fmt.Errorf("%w\ndevice %d has its credentials but hasn't connected; check the device's network and logs (`blynk device get %d` shows when it does)", err, d.ID, d.ID)
			}
			fmt.Printf("✓ Device %d %q online\n", d.ID, d.Name)
			return nil
		},
	}

	cmd.Flags().StringVar(&templateFlag, "template", "", "Template for the new device: id, TMPL id or name (default: the one the firmware reports, else a picker)")
	cmd.Flags().StringVar(&deviceFlag, "device", "", "Pair an existing device instead of creating one (id or name)")
	cmd.Flags().StringVar(&nameFlag, "name", "", "Name for the new device (default: the advertised name without \"Blynk \")")
	cmd.Flags().StringVar(&bleName, "ble-name", "", "Only pair a device whose advertised name contains this, e.g. its F8XQ suffix")
	cmd.Flags().StringVar(&wifiSSID, "wifi-ssid", "", "Wi-Fi network for the device to join (default for Wi-Fi-only boards: the strongest saved network the device can see)")
	cmd.Flags().StringVar(&wifiPass, "wifi-pass", "", "Wi-Fi password (default: the saved network's, see `blynk wifi add`, else $"+wifiPassEnv+", else a prompt)")
	cmd.Flags().DurationVar(&scanTimeout, "scan-timeout", 30*time.Second, "How long to look for an advertising device")
	cmd.Flags().DurationVar(&connectTimeout, "connect-timeout", 30*time.Second, "How long to wait for the Bluetooth link (Windows can take ~15 s)")
	cmd.Flags().DurationVar(&onlineTimeout, "online-timeout", time.Minute, "How long to wait for the device to show online in Blynk")
	return cmd
}

func deviceScanCmd() *cobra.Command {
	var bleName string
	var duration time.Duration

	cmd := &cobra.Command{
		Use:   "scan",
		Short: "List nearby devices advertising Blynk BLE provisioning (in pairing mode)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if !flagQuiet {
				fmt.Fprintf(os.Stderr, "Scanning for %s...\n", duration)
			}
			ctx, cancel := context.WithTimeout(context.Background(), duration)
			defer cancel()

			// Table and -q output stream each device as it's first seen;
			// JSON/YAML must be one document, so they wait for the end.
			streaming := flagQuiet || flagOutput == "table"
			var onFound func(ble.Peripheral)
			if streaming {
				header := false
				onFound = func(p ble.Peripheral) {
					if flagQuiet {
						fmt.Println(p.Name)
						return
					}
					if !header {
						fmt.Printf(scanRowFormat, "NAME", "ADDRESS", "RSSI")
						header = true
					}
					fmt.Printf(scanRowFormat, p.Name, p.Address, strconv.Itoa(int(p.RSSI)))
				}
			}

			// linger = duration, so the scan always runs the full time
			// instead of stopping shortly after the first device.
			found, err := ble.Scan(ctx, bleName, duration, onFound)
			if err != nil {
				return err
			}
			if streaming {
				if len(found) == 0 && !flagQuiet {
					fmt.Println("No devices in provisioning mode found.")
				}
				return nil
			}
			sortByRSSI(found)
			t := &output.Table{Headers: []string{"NAME", "ADDRESS", "RSSI"}}
			for _, p := range found {
				t.Rows = append(t.Rows, []string{p.Name, p.Address, strconv.Itoa(int(p.RSSI))})
			}
			return output.Render(os.Stdout, flagOutput, found, t)
		},
	}

	cmd.Flags().StringVar(&bleName, "ble-name", "", "Only list devices whose advertised name contains this")
	cmd.Flags().DurationVar(&duration, "duration", 10*time.Second, "How long to scan")
	return cmd
}

// scanRowFormat has fixed widths because streamed rows can't be aligned
// after the fact: advertised names are kept under ~30 bytes by the 31-byte
// advertising packet, and a MAC address is 17 characters — except on macOS,
// where CoreBluetooth hides the MAC behind a 36-character per-host UUID.
var scanRowFormat = func() string {
	if runtime.GOOS == "darwin" {
		return "%-30s  %-36s  %s\n"
	}
	return "%-30s  %-17s  %s\n"
}()

// sortByRSSI puts the strongest signal (usually the nearest device) first.
func sortByRSSI(ps []ble.Peripheral) {
	slices.SortStableFunc(ps, func(a, b ble.Peripheral) int { return int(b.RSSI) - int(a.RSSI) })
}

var provisionStageLabels = map[string]string{
	"connecting":       "connecting...",
	"connecting_net":   "joining the network",
	"connecting_cloud": "connecting to Blynk",
}

// templateForDevice picks the template when none was given on the command
// line. Fixed firmware reports its own (tmpl_id), so it's looked up; a
// template-free (DYNAMIC) device needs one chosen, like the app's template
// picker, which needs a terminal — with -y it's an error instead.
func templateForDevice(client *api.Client, info *ble.Info) (*api.Template, error) {
	if !info.Dynamic() && info.TmplID != "" {
		all, err := listAllTemplates(client)
		if err != nil {
			return nil, err
		}
		tpl := templateByTMPL(all, info.TmplID)
		if tpl == nil {
			return nil, fmt.Errorf("the device's firmware is for template %s, which isn't in this organization (wrong profile?)", info.TmplID)
		}
		fmt.Printf("✓ Template %s, reported by the device\n", templateLabel(tpl.ID, tpl.Name))
		return tpl, nil
	}

	if flagYes {
		return nil, errors.New("the device's firmware is template-free (DYNAMIC); pass --template to choose one")
	}
	all, err := listAllTemplates(client)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(all, func(a, b api.Template) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	labels := make([]string, len(all))
	for i, t := range all {
		labels[i] = templateLabel(t.ID, t.Name)
	}
	fmt.Println("The device's firmware is template-free; choose a template for it.")
	choice, err := pick("Template", labels)
	if err != nil {
		return nil, fmt.Errorf("%w (or pass --template)", err)
	}
	return &all[slices.Index(labels, choice)], nil
}

// pickPeripheral requires exactly one advertising device, so credentials
// never go to the wrong one when several are in pairing mode nearby.
func pickPeripheral(found []ble.Peripheral, bleName string, scanTimeout time.Duration) (ble.Peripheral, error) {
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		if bleName != "" {
			return ble.Peripheral{}, fmt.Errorf("no device in provisioning mode matching %q found within %s", bleName, scanTimeout)
		}
		return ble.Peripheral{}, fmt.Errorf("no device in provisioning mode found within %s; is it advertising, and is Bluetooth on?", scanTimeout)
	default:
		labels := make([]string, len(found))
		for i, p := range found {
			labels[i] = fmt.Sprintf("%q (%s)", p.Name, p.Address)
		}
		return ble.Peripheral{}, fmt.Errorf("%d devices are in provisioning mode: %s; pass --ble-name to pick one", len(found), strings.Join(labels, ", "))
	}
}

// defaultProvisionName turns an advertised name like "Blynk Modbus
// Gateway-F8XQ" into a device name, "Modbus Gateway-F8XQ".
func defaultProvisionName(advertised string) string {
	if name := strings.TrimPrefix(advertised, "Blynk "); name != "" {
		return name
	}
	return advertised
}

// waitOnline polls until Blynk sees the device connected. The device's own
// "connected" only means it has started connecting with the new token.
func waitOnline(client *api.Client, deviceID int64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		online, err := client.IsOnline(deviceID)
		if err == nil && online {
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("check online status: %w", err)
			}
			return fmt.Errorf("device didn't show online in Blynk within %s", timeout)
		}
		time.Sleep(2 * time.Second)
	}
}
