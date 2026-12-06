package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/Blynk-Technologies/blynk-cli/internal/ble"
	"github.com/spf13/cobra"
)

func deviceFlashCmd() *cobra.Command {
	var file, bleName string
	var scanTimeout, connectTimeout time.Duration
	var noVerify bool

	cmd := &cobra.Command{
		Use:   "flash",
		Short: "Update a device's firmware over Bluetooth, in place of the mobile app",
		Long: `Sends a firmware image to a device over Bluetooth, the way the Blynk app's
local update does (Edgent ESP-IDF with Bluetooth OTA support). The device
must be in provisioning mode. No Blynk server or profile is involved.

The image is checked block by block and as a whole before the device
switches to it, and an interrupted update resumes where it stopped when
the same command is run again. Afterwards the device is reconnected to
confirm the version it now runs (--no-verify skips that).`,
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if file == "" {
				return errors.New("--file is required")
			}
			image, compressed, err := readFirmwareImage(file)
			if err != nil {
				return err
			}

			fmt.Println("Scanning for devices in provisioning mode...")
			p, err := scanOne(bleName, scanTimeout)
			if err != nil {
				return err
			}
			fmt.Printf("Connecting to %q (%s)...\n", p.Name, p.Address)
			sess, err := ble.Dial(p, connectTimeout)
			if err != nil {
				return err
			}
			defer func() { sess.Close() }()

			infoCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			info, err := sess.Info(infoCtx)
			cancel()
			if err != nil {
				return fmt.Errorf("read device info: %w", err)
			}
			fmt.Printf("✓ Connected: firmware %s, template %s\n", info.FwVer, info.TmplID)
			if !sess.SupportsOTA() {
				return fmt.Errorf("%q: %w", p.Name, ble.ErrOTAUnsupported)
			}

			if !confirm(fmt.Sprintf("About to flash %s (%s) to %q, currently running %s. Continue?",
				filepath.Base(file), humanBytes(int64(len(image))), p.Name, info.FwVer)) {
				fmt.Println("Cancelled.")
				return nil
			}

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			fmt.Println("Starting the update (the device erases its update partition first)...")
			started := time.Now()
			bar := newFlashProgress()
			for attempt := 1; ; attempt++ {
				err = sess.Flash(ctx, image, compressed, bar.update)
				if err == nil || !ble.LinkLost(err) || ctx.Err() != nil || attempt > flashReconnects {
					break
				}
				// Usually the partition erase on a fresh start: the link
				// drops but the device carries on, and resumes on reconnect.
				bar.done()
				fmt.Printf("Lost the device (%v); reconnecting to resume...\n", err)
				sess.Close()
				again, derr := redial(p, connectTimeout)
				if derr != nil {
					err = derr
					break
				}
				sess = again
			}
			bar.done()
			if err != nil {
				return fmt.Errorf("%w\nrun the same command again to resume", err)
			}
			fmt.Printf("✓ Sent %s in %s; the device verified it and is rebooting\n",
				humanBytes(int64(len(image))), time.Since(started).Round(time.Second))
			sess.Close()

			if noVerify {
				return nil
			}
			return verifyFlashed(p, connectTimeout, info.FwVer)
		},
	}

	cmd.Flags().StringVar(&file, "file", "", "Firmware image: an ESP32 app .bin, or a heatshrink-compressed .bin.hs (required)")
	cmd.Flags().StringVar(&bleName, "ble-name", "", "Only flash a device whose advertised name contains this, e.g. its HX78 suffix")
	cmd.Flags().DurationVar(&scanTimeout, "scan-timeout", 30*time.Second, "How long to look for an advertising device")
	cmd.Flags().DurationVar(&connectTimeout, "connect-timeout", 30*time.Second, "How long to wait for the Bluetooth link (Windows can take ~15 s)")
	cmd.Flags().BoolVar(&noVerify, "no-verify", false, "Don't reconnect after the reboot to confirm the new version")
	return cmd
}

// readFirmwareImage loads file and reports whether it's heatshrink-
// compressed. An uncompressed image must look like an ESP32 app (magic
// byte 0xE9), so a wrong file fails here rather than after the transfer.
func readFirmwareImage(file string) (image []byte, compressed bool, err error) {
	switch {
	case strings.HasSuffix(file, ".bin.hs"):
		compressed = true
	case strings.HasSuffix(file, ".bin"):
	default:
		return nil, false, fmt.Errorf("%s: expected a .bin or .bin.hs firmware image", file)
	}
	image, err = os.ReadFile(file)
	if err != nil {
		return nil, false, err
	}
	if len(image) == 0 {
		return nil, false, fmt.Errorf("%s is empty", file)
	}
	if !compressed && image[0] != 0xE9 {
		return nil, false, fmt.Errorf("%s doesn't look like an ESP32 app image (first byte 0x%02X, want 0xE9)", file, image[0])
	}
	return image, compressed, nil
}

// scanOne scans for provisioning devices and picks exactly one.
func scanOne(bleName string, scanTimeout time.Duration) (ble.Peripheral, error) {
	ctx, cancel := context.WithTimeout(context.Background(), scanTimeout)
	defer cancel()
	found, err := ble.Scan(ctx, bleName, 2*time.Second, nil)
	if err != nil {
		return ble.Peripheral{}, err
	}
	return pickPeripheral(found, bleName, scanTimeout)
}

// flashReconnects is how many times device flash reconnects after losing
// the link before giving up; each retry resumes, so they're cheap.
const flashReconnects = 3

// rescan waits up to timeout for p (same address) to advertise again.
func rescan(p ble.Peripheral, timeout time.Duration) (ble.Peripheral, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	found, err := ble.Scan(ctx, p.Name, 2*time.Second, nil)
	if err != nil {
		return ble.Peripheral{}, err
	}
	for _, f := range found {
		if f.Address == p.Address {
			return f, nil
		}
	}
	return ble.Peripheral{}, fmt.Errorf("%q didn't advertise again within %s", p.Name, timeout)
}

func redial(p ble.Peripheral, connectTimeout time.Duration) (*ble.Session, error) {
	again, err := rescan(p, time.Minute)
	if err != nil {
		return nil, err
	}
	return ble.Dial(again, connectTimeout)
}

// verifyFlashed waits for the rebooted device to advertise again and
// reports the version it now runs. Best effort: the update itself already
// succeeded, so trouble here is a warning, not a failure.
func verifyFlashed(p ble.Peripheral, connectTimeout time.Duration, oldVersion string) error {
	fmt.Println("Waiting for the device to come back...")
	again, err := rescan(p, time.Minute)
	if err != nil {
		fmt.Println("! The device didn't advertise again within 1m; check it by hand (it may have left provisioning mode)")
		return nil
	}
	sess, err := ble.Dial(again, connectTimeout)
	if err != nil {
		fmt.Printf("! Couldn't reconnect to confirm the version: %v\n", err)
		return nil
	}
	defer sess.Close()
	infoCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	info, err := sess.Info(infoCtx)
	cancel()
	if err != nil {
		fmt.Printf("! Couldn't read the new version: %v\n", err)
		return nil
	}
	if info.FwVer == oldVersion {
		// Either the image carries the same version string, or the
		// bootloader fell back to the old image because the new one
		// didn't boot.
		fmt.Printf("! The device still reports firmware %s; if the image has a different version, it rolled back\n", info.FwVer)
		return nil
	}
	fmt.Printf("✓ Device now runs firmware %s (was %s)\n", info.FwVer, oldVersion)
	return nil
}

// flashProgress redraws one line as the transfer advances, at most once
// per percent so a slow terminal doesn't become the bottleneck.
type flashProgress struct {
	lastPct int
	drawn   bool
}

func newFlashProgress() *flashProgress { return &flashProgress{lastPct: -1} }

func (b *flashProgress) update(done, total int) {
	pct := done * 100 / total
	if pct == b.lastPct {
		return
	}
	b.lastPct, b.drawn = pct, true
	fmt.Printf("\rFlashing... %3d%%  %s / %s", pct, humanBytes(int64(done)), humanBytes(int64(total)))
}

func (b *flashProgress) done() {
	if b.drawn {
		fmt.Println()
		b.drawn = false
	}
}
