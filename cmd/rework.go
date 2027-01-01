package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Blynk-Technologies/blynk-cli/internal/api"
	"github.com/Blynk-Technologies/blynk-cli/internal/ble"
	"github.com/spf13/cobra"
)

func init() {
	RootCmd.AddCommand(reworkCmd)
	reworkCmd.AddCommand(reworkRunCmd())
}

var reworkCmd = &cobra.Command{
	Use:   "rework",
	Short: "Automate the factory rework-station OTA workflow",
}

func reworkRunCmd() *cobra.Command {
	var templateFlag, namePrefix, bleName, wifiSSID, wifiPass, targetVersion, terminalDS string
	var concurrency int
	var scanInterval, connectTimeout, onlineTimeout, otaTimeout time.Duration
	var keepDevices, skipWipe bool

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Watch for units in provisioning mode, push Wi-Fi + wait for OTA, then delete them from Blynk",
		Long: `Runs continuously (Ctrl-C to stop): scans for devices advertising Blynk BLE
provisioning, pairs each one with the given Wi-Fi network in place of the
mobile app, waits for it to come online and pull the firmware already being
shipped to --template, erases its config (so it ships clean, no factory
Wi-Fi creds or revoked token left behind) via the device's existing
console/"Terminal" datastream, and deletes the device from Blynk. Several
units can be mid-rework at once; only the brief Bluetooth
pairing step itself is ever done one at a time (a host radio limitation,
not a --concurrency one), so raising --concurrency is safe.

There is no per-device OTA status in the Platform API yet, so success is
detected by polling the device's own reported firmware version until it's
at least --target-version (dotted-numeric compared, so a unit already past
it — e.g. manually flashed ahead for testing — is recognized immediately
rather than polled until --ota-timeout).

A failure before a Blynk device is created for the unit (e.g. the Bluetooth
link itself) is safe to retry — just unplug and re-plug. A failure after
that point leaves the unit as-is rather than auto-retrying, since retrying
would create a second Blynk device for the same physical unit; the error
says what to do by hand (usually "blynk device provision --device <id>").

  blynk rework run --template "Fork Farms Smart Plug" --wifi-ssid FF-Factory --target-version 1.4.2
  blynk rework run --template "Fork Farms Smart Plug" --wifi-ssid FF-Factory --target-version 1.4.2 --concurrency 4`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if templateFlag == "" {
				return fmt.Errorf("--template is required")
			}
			if targetVersion == "" {
				return fmt.Errorf("--target-version is required")
			}
			if concurrency < 1 {
				return fmt.Errorf("--concurrency must be at least 1")
			}

			client, err := requireClient()
			if err != nil {
				return err
			}
			tpl, err := resolveTemplateToken(client, templateFlag)
			if err != nil {
				return fmt.Errorf("resolve template %q: %w", templateFlag, err)
			}
			if len(tpl.TemplateIDs) == 0 {
				return fmt.Errorf("template %s has no alphanumeric template id (TMPL...)", templateLabel(tpl.ID, tpl.Name))
			}

			if wifiSSID != "" {
				conf, err := loadConfig()
				if err != nil {
					return err
				}
				if wifiPass, err = wifiPassword(conf, wifiSSID, wifiPass, cmd.Flags().Changed("wifi-pass")); err != nil {
					return err
				}
			}

			st := &reworkStation{
				client:         client,
				tpl:            tpl,
				namePrefix:     namePrefix,
				wifiSSID:       wifiSSID,
				wifiPass:       wifiPass,
				targetVersion:  targetVersion,
				terminalDS:     terminalDS,
				skipWipe:       skipWipe,
				connectTimeout: connectTimeout,
				onlineTimeout:  onlineTimeout,
				otaTimeout:     otaTimeout,
				keepDevices:    keepDevices,
				sem:            make(chan struct{}, concurrency),
				seen:           make(map[string]bool),
			}

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()

			fmt.Printf("Watching for units in provisioning mode (template %s, target version %s, up to %d mid-rework at once)... Ctrl-C to stop.\n",
				templateLabel(tpl.ID, tpl.Name), targetVersion, concurrency)
			st.watch(ctx, bleName, scanInterval)
			return nil
		},
	}

	cmd.Flags().StringVar(&templateFlag, "template", "", "Template the units run (id, TMPL id, or name) (required)")
	cmd.Flags().StringVar(&targetVersion, "target-version", "", "Minimum firmware version that means a unit's OTA succeeded, compared against hardwareInfo.version (required)")
	cmd.Flags().StringVar(&wifiSSID, "wifi-ssid", "", "Factory Wi-Fi network to join each unit to")
	cmd.Flags().StringVar(&wifiPass, "wifi-pass", "", "Wi-Fi password (default: the saved network's, see `blynk wifi add`, else $"+wifiPassEnv+", else a prompt)")
	cmd.Flags().StringVar(&namePrefix, "name-prefix", "Rework", "Prefix for the temporary device name created per unit")
	cmd.Flags().StringVar(&bleName, "ble-name", "", "Only handle devices whose advertised name contains this")
	cmd.Flags().IntVar(&concurrency, "concurrency", 10, "Max number of units mid-rework (online/waiting for OTA) at once")
	cmd.Flags().DurationVar(&scanInterval, "scan-interval", 3*time.Second, "How often to look for newly-plugged-in units")
	cmd.Flags().DurationVar(&connectTimeout, "connect-timeout", 30*time.Second, "How long to wait for the Bluetooth link (Windows can take ~15s)")
	cmd.Flags().DurationVar(&onlineTimeout, "online-timeout", time.Minute, "How long to wait for a unit to show online in Blynk after pairing")
	cmd.Flags().DurationVar(&otaTimeout, "ota-timeout", 15*time.Minute, "How long to wait for a unit to report --target-version")
	cmd.Flags().BoolVar(&keepDevices, "keep-devices", false, "Don't delete the Blynk device record after a successful run (debugging)")
	cmd.Flags().StringVar(&terminalDS, "terminal-datastream", "Terminal", "Label of the datastream wired to the device's console (used to send 'config erase'/'config_reset_all'/'reboot')")
	cmd.Flags().BoolVar(&skipWipe, "skip-wipe", false, "Don't erase the unit's config before deleting it (for templates without a console datastream yet)")
	return cmd
}

// reworkStation tracks the units a `rework run` invocation has seen so each
// one is only ever picked up once per run.
type reworkStation struct {
	client         *api.Client
	tpl            *api.Template
	namePrefix     string
	wifiSSID       string
	wifiPass       string
	targetVersion  string
	terminalDS     string
	skipWipe       bool
	connectTimeout time.Duration
	onlineTimeout  time.Duration
	otaTimeout     time.Duration
	keepDevices    bool

	// dsMu guards terminalDSID, the cached datastream id for terminalDS —
	// resolved once (datastream ids are a template-schema property, shared
	// by every device on st.tpl) rather than once per unit.
	dsMu         sync.Mutex
	terminalDSID int32

	// bleMu serializes the actual radio-touching steps (Dial/Info/
	// Configure/Connect) across workers: most host BLE stacks can't
	// reliably run several central connection attempts at once, even
	// though nothing stops many units from being online/mid-OTA
	// simultaneously once their (brief) pairing step is done.
	bleMu sync.Mutex

	sem chan struct{} // bounds how many units are mid-rework at once

	mu   sync.Mutex
	seen map[string]bool // BLE address -> already picked up this run
}

// watch scans on a loop until ctx is cancelled, handing each
// newly-seen peripheral to its own goroutine.
func (st *reworkStation) watch(ctx context.Context, bleName string, scanInterval time.Duration) {
	var wg sync.WaitGroup
	defer wg.Wait()

	for ctx.Err() == nil {
		scanCtx, cancel := context.WithTimeout(ctx, scanInterval)
		found, err := ble.Scan(scanCtx, bleName, scanInterval, nil)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			fmt.Fprintf(os.Stderr, "scan error: %v\n", err)
			continue
		}

		for _, p := range found {
			st.mu.Lock()
			already := st.seen[p.Address]
			st.seen[p.Address] = true
			st.mu.Unlock()
			if already {
				continue
			}

			wg.Add(1)
			go func(p ble.Peripheral) {
				defer wg.Done()
				select {
				case st.sem <- struct{}{}:
				case <-ctx.Done():
					return
				}
				defer func() { <-st.sem }()
				st.process(ctx, p)
			}(p)
		}
	}
}

// process runs one unit through pairing, the Wi-Fi/OTA wait, and cleanup.
// Every failure is reported and returns rather than being retried, since a
// retry would create a second Blynk device for the same physical unit.
func (st *reworkStation) process(ctx context.Context, p ble.Peripheral) {
	label := fmt.Sprintf("%s (%s)", p.Name, p.Address)
	logf := func(format string, args ...any) {
		fmt.Printf("[%s] %s\n", label, fmt.Sprintf(format, args...))
	}
	// fail reports a failure and, if retry is true, forgets this address so
	// a re-plug is picked up again — only safe before a device exists,
	// since retrying afterwards would create a second Blynk device for the
	// same physical unit rather than resuming the first one.
	fail := func(err error, retry bool) {
		fmt.Printf("[%s] ✗ %v\n", label, err)
		if retry {
			st.mu.Lock()
			delete(st.seen, p.Address)
			st.mu.Unlock()
		}
	}

	st.bleMu.Lock()
	sess, info, err := st.pair(ctx, p, logf)
	st.bleMu.Unlock()
	if err != nil {
		fail(err, true)
		return
	}

	if !info.Dynamic() && info.TmplID != "" && !slices.Contains(st.tpl.TemplateIDs, info.TmplID) {
		sess.Close()
		fail(fmt.Errorf("runs firmware for template %s, not %s — wrong unit or wrong bin flashed", info.TmplID, templateLabel(st.tpl.ID, st.tpl.Name)), false)
		return
	}
	tmplID := st.tpl.TemplateIDs[0]
	if !info.Dynamic() && info.TmplID != "" {
		tmplID = info.TmplID
	}

	name := fmt.Sprintf("%s %s", st.namePrefix, defaultProvisionName(p.Name))
	d, err := st.client.CreateDevice(api.CreateDeviceRequest{TemplateID: tmplID, Name: name, OrgID: flagOrgID})
	if err != nil {
		sess.Close()
		fail(fmt.Errorf("create device: %w", err), true)
		return
	}
	logf("device %d %q created", d.ID, d.Name)
	if d.Token == "" {
		sess.Close()
		fail(fmt.Errorf("device %d came back without an auth token", d.ID), false)
		return
	}

	cfg := ble.Config{Token: d.Token, Host: st.client.Server, WiFiSSID: st.wifiSSID, WiFiPass: st.wifiPass}
	if info.Dynamic() {
		cfg.TemplateID = tmplID
	}
	st.bleMu.Lock()
	pairCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	configErr := sess.Configure(pairCtx, cfg)
	var connectErr error
	if configErr == nil {
		connectErr = sess.Connect(pairCtx, func(stage string) {
			if label, ok := provisionStageLabels[stage]; ok {
				logf("%s", label)
			}
		})
	}
	cancel()
	sess.Close()
	st.bleMu.Unlock()
	if configErr != nil {
		fail(fmt.Errorf("send credentials (device %d exists but isn't paired; retry with `blynk device provision --device %d`): %w", d.ID, d.ID, configErr), false)
		return
	}
	if connectErr != nil {
		fail(fmt.Errorf("pair device %d (retry with `blynk device provision --device %d`): %w", d.ID, d.ID, connectErr), false)
		return
	}
	logf("paired, waiting for Blynk to see it online...")

	if err := waitOnline(st.client, d.ID, st.onlineTimeout); err != nil {
		fail(fmt.Errorf("device %d: %w", d.ID, err), false)
		return
	}
	logf("online, waiting for firmware %s...", st.targetVersion)

	if err := st.waitForFirmwareVersion(d.ID, logf); err != nil {
		fail(fmt.Errorf("device %d: %w", d.ID, err), false)
		return
	}

	if !st.skipWipe {
		if err := st.wipeConfig(d.ID, logf); err != nil {
			fail(fmt.Errorf("device %d: wipe config (device left in place, not deleted — fix and retry before shipping): %w", d.ID, err), false)
			return
		}
		logf("config reset, rebooting back to out-of-box state")
	}

	if !st.keepDevices {
		if err := st.client.DeleteDevice(d.ID, flagOrgID); err != nil {
			fail(fmt.Errorf("update succeeded but deleting device %d failed, remove it by hand: %w", d.ID, err), false)
			return
		}
		logf("device record removed")
	}

	fmt.Printf("[%s] ✓ done — safe to unplug and repackage\a\n", label)
}

// wipeConfig sends "config erase", "config_reset_all" and "reboot" over the
// device's console datastream so the unit comes back up in WAIT_CONFIG — no
// factory Wi-Fi creds or soon-to-be-revoked token left on it, and no BLE
// reconnect needed to do it. "config erase" (Edgent's own) only clears
// Edgent's config store, not the product's saved schedule/light state
// (settings.c's "app" NVS namespace), so a unit reworked during dark hours
// would boot up for the next customer still dark. "config_reset_all"
// (Vasyl, ForkFarms 1.0.9, 2026-12-16) clears both. Older firmware doesn't
// have it, so "config erase" is still sent first: every
// version gets at least that, and 1.0.9+ gets the full reset.
func (st *reworkStation) wipeConfig(deviceID int64, logf func(string, ...any)) error {
	dsID, err := st.resolveTerminalDatastream(deviceID)
	if err != nil {
		return fmt.Errorf("resolve %q datastream: %w", st.terminalDS, err)
	}
	for _, command := range []string{"config erase", "config_reset_all", "reboot"} {
		if err := st.client.UpdateDeviceDatastream(deviceID, dsID, command); err != nil {
			return fmt.Errorf("send '%s': %w", command, err)
		}
		logf("sent '%s'", command)
		if command != "reboot" {
			time.Sleep(2 * time.Second) // let the console process it before the next one
		}
	}
	return nil
}

// resolveTerminalDatastream looks up st.terminalDS's numeric dataStreamId
// once and caches it — it's a template-schema property, the same for every
// device on st.tpl, not a per-device value.
func (st *reworkStation) resolveTerminalDatastream(deviceID int64) (int32, error) {
	st.dsMu.Lock()
	defer st.dsMu.Unlock()
	if st.terminalDSID != 0 {
		return st.terminalDSID, nil
	}
	streams, err := st.client.ListDeviceDatastreams(deviceID)
	if err != nil {
		return 0, err
	}
	for _, s := range streams {
		if s.DataStreamLabel == st.terminalDS || s.DataStreamAlias == st.terminalDS {
			st.terminalDSID = s.DataStreamID
			return st.terminalDSID, nil
		}
	}
	return 0, fmt.Errorf("no datastream labelled %q found on template %s", st.terminalDS, templateLabel(st.tpl.ID, st.tpl.Name))
}

// pair dials the peripheral, reads its info, and returns both — the caller
// still owns closing sess (on every path, success or failure).
func (st *reworkStation) pair(ctx context.Context, p ble.Peripheral, logf func(string, ...any)) (*ble.Session, *ble.Info, error) {
	logf("connecting...")
	sess, err := ble.Dial(p, st.connectTimeout)
	if err != nil {
		return nil, nil, fmt.Errorf("connect: %w", err)
	}

	infoCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	info, err := sess.Info(infoCtx)
	cancel()
	if err != nil {
		sess.Close()
		return nil, nil, fmt.Errorf("read device info: %w", err)
	}
	logf("connected: firmware %s %s", info.FwType, info.FwVer)
	return sess, info, nil
}

// waitForFirmwareVersion polls GetDevice until hardwareInfo.version is at
// least targetVersion or otaTimeout elapses. There's no per-device OTA
// status in the Platform API, so this is the only available success signal.
func (st *reworkStation) waitForFirmwareVersion(deviceID int64, logf func(string, ...any)) error {
	deadline := time.Now().Add(st.otaTimeout)
	var lastVersion string
	for {
		d, err := st.client.GetDevice(deviceID)
		if err == nil && d.HardwareInfo != nil && d.HardwareInfo.Version != lastVersion {
			lastVersion = d.HardwareInfo.Version
			logf("firmware version: %s", lastVersion)
		}
		if err == nil && d.HardwareInfo != nil && versionAtLeast(d.HardwareInfo.Version, st.targetVersion) {
			if d.HardwareInfo.Version == st.targetVersion {
				logf("firmware %s confirmed", lastVersion)
			} else {
				logf("firmware %s confirmed (already past target %s)", lastVersion, st.targetVersion)
			}
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("check firmware version: %w", err)
			}
			return fmt.Errorf("didn't reach firmware version %s within %s (last seen: %q)", st.targetVersion, st.otaTimeout, lastVersion)
		}
		time.Sleep(5 * time.Second)
	}
}

// versionAtLeast reports whether reported is >= target, comparing
// dot-separated numeric segments (so "1.0.10" correctly beats "1.0.9",
// unlike a plain string or lexical compare) so a unit that's already past
// --target-version (e.g. a test unit manually flashed ahead) is recognized
// as done rather than polled until --ota-timeout. Falls back to an exact
// string match if either side isn't purely dotted-numeric, since that's
// the only safe thing to do once "greater than" isn't well-defined.
func versionAtLeast(reported, target string) bool {
	r, rerr := parseDottedVersion(reported)
	t, terr := parseDottedVersion(target)
	if rerr != nil || terr != nil {
		return reported == target
	}
	for i := 0; i < len(r) || i < len(t); i++ {
		var rv, tv int
		if i < len(r) {
			rv = r[i]
		}
		if i < len(t) {
			tv = t[i]
		}
		if rv != tv {
			return rv > tv
		}
	}
	return true // equal
}

func parseDottedVersion(s string) ([]int, error) {
	parts := strings.Split(s, ".")
	nums := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return nil, fmt.Errorf("segment %q of %q isn't numeric: %w", p, s, err)
		}
		nums[i] = n
	}
	return nums, nil
}
