package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Blynk-Technologies/blynk-cli/internal/ble"
	"github.com/Blynk-Technologies/blynk-cli/internal/config"
	"github.com/Blynk-Technologies/blynk-cli/internal/output"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// wifiPassEnv supplies a Wi-Fi password in CI, where nothing is saved and
// there's no terminal to prompt on.
const wifiPassEnv = "BLYNK_WIFI_PASS"

var wifiCmd = &cobra.Command{
	Use:   "wifi",
	Short: "Manage saved Wi-Fi networks for device provisioning",
	Long: `Saved networks let "device provision" and "rework run" hand a device Wi-Fi
credentials without prompting, so the password is typed once and never
appears in shell history or a script. They're stored in ~/.blynk/config.yaml
alongside the profiles.`,
}

func init() {
	RootCmd.AddCommand(wifiCmd)
	wifiCmd.AddCommand(wifiAddCmd(), wifiListCmd(), wifiRemoveCmd())
}

func wifiAddCmd() *cobra.Command {
	var password string
	var open bool

	cmd := &cobra.Command{
		Use:   "add <ssid>",
		Short: "Save a Wi-Fi network (prompts for the password)",
		Example: `  blynk wifi add "Office"
  blynk wifi add "Guest" --open`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ssid := args[0]
			if open && cmd.Flags().Changed("password") {
				return errors.New("--open and --password are mutually exclusive")
			}
			if !open && !cmd.Flags().Changed("password") {
				if !term.IsTerminal(int(os.Stdin.Fd())) {
					return errors.New("no terminal to ask for the password on; run this in a terminal, or pass --password or --open")
				}
				var err error
				if password, err = promptWiFiPassword(ssid); err != nil {
					return err
				}
			}

			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			_, existed := cfg.GetWiFi(ssid)
			cfg.SetWiFi(ssid, config.WiFiNetwork{Password: password})
			if err := cfg.Save(); err != nil {
				return err
			}
			if existed {
				fmt.Printf("Wi-Fi network %q updated.\n", ssid)
			} else {
				fmt.Printf("Wi-Fi network %q saved.\n", ssid)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&password, "password", "", "Password (prompted for if omitted; the flag leaves it in shell history)")
	cmd.Flags().BoolVar(&open, "open", false, "Open network, no password")
	return cmd
}

// wifiListItem is one row of "wifi list"; the password only with --reveal.
type wifiListItem struct {
	SSID     string `json:"ssid" yaml:"ssid"`
	Open     bool   `json:"open" yaml:"open"`
	Password string `json:"password,omitempty" yaml:"password,omitempty"`
}

func wifiListCmd() *cobra.Command {
	var reveal bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List saved Wi-Fi networks",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			items := []wifiListItem{}
			t := &output.Table{Headers: []string{"SSID", "PASSWORD"}}
			for _, ssid := range cfg.WiFiNames() {
				n, _ := cfg.GetWiFi(ssid)
				item := wifiListItem{SSID: ssid, Open: n.Password == ""}
				shown := "(hidden, use --reveal)"
				switch {
				case item.Open:
					shown = "(open network)"
				case reveal:
					item.Password, shown = n.Password, n.Password
				}
				items = append(items, item)
				t.Rows = append(t.Rows, []string{ssid, shown})
			}
			return output.Render(os.Stdout, flagOutput, items, t)
		},
	}
	cmd.Flags().BoolVar(&reveal, "reveal", false, "Show the passwords")
	return cmd
}

func wifiRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <ssid>",
		Short: "Remove a saved Wi-Fi network",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			ssid := args[0]
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			if _, ok := cfg.GetWiFi(ssid); !ok {
				return fmt.Errorf("no saved Wi-Fi network %q (saved: %s)", ssid, savedNetworksLabel(cfg))
			}
			if !confirm(fmt.Sprintf("Remove Wi-Fi network %q?", ssid)) {
				fmt.Println("Cancelled.")
				return nil
			}
			cfg.RemoveWiFi(ssid)
			if err := cfg.Save(); err != nil {
				return err
			}
			fmt.Printf("Wi-Fi network %q removed.\n", ssid)
			return nil
		},
	}
}

func savedNetworksLabel(cfg *config.Config) string {
	if names := cfg.WiFiNames(); len(names) > 0 {
		return strings.Join(names, ", ")
	}
	return "none"
}

// promptWiFiPassword asks for a password with hidden input. Without a
// terminal (an agent or a script) it fails with what to do instead, rather
// than reading EOF as an empty password.
func promptWiFiPassword(ssid string) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", fmt.Errorf("no password for Wi-Fi network %q and no terminal to ask on; save it first with `blynk wifi add %q` (or set %s)", ssid, ssid, wifiPassEnv)
	}
	return promptSecret(fmt.Sprintf("Wi-Fi password for %q (empty for an open network)", ssid))
}

// wifiPassword finds the password for ssid: the --wifi-pass flag if given,
// else the saved network, else $BLYNK_WIFI_PASS, else a prompt.
func wifiPassword(cfg *config.Config, ssid, passFlag string, passFlagSet bool) (string, error) {
	if passFlagSet {
		return passFlag, nil
	}
	if n, ok := cfg.GetWiFi(ssid); ok {
		return n.Password, nil
	}
	if pass, ok := os.LookupEnv(wifiPassEnv); ok {
		return pass, nil
	}
	return promptWiFiPassword(ssid)
}

// pickSavedNetwork returns the strongest network the device can see that
// has been saved, matching SSIDs exactly.
func pickSavedNetwork(cfg *config.Config, seen []ble.Network) (ble.Network, bool) {
	var best ble.Network
	found := false
	for _, n := range seen {
		if _, ok := cfg.GetWiFi(n.SSID); ok && (!found || n.RSSI > best.RSSI) {
			best, found = n, true
		}
	}
	return best, found
}

// needsWiFi reports whether the device's interfaces say it can only get
// online over Wi-Fi, so it must be given a network: Wi-Fi is its only
// interface, and it can scan. Gateways with Ethernet or cellular keep the
// old behaviour of joining Wi-Fi only when --wifi-ssid asks for it.
func needsWiFi(ifs []ble.Interface) (wifi ble.Interface, ok bool) {
	if len(ifs) != 1 || ifs[0].Name != "wifi" {
		return ble.Interface{}, false
	}
	return ifs[0], true
}

// visibleNetworksLabel lists what the device can see, strongest first, for
// an error that has to say which network to save.
func visibleNetworksLabel(seen []ble.Network) string {
	if len(seen) == 0 {
		return "none"
	}
	sorted := slices.Clone(seen)
	slices.SortStableFunc(sorted, func(a, b ble.Network) int { return b.RSSI - a.RSSI })
	labels := make([]string, 0, len(sorted))
	for _, n := range sorted {
		if !slices.Contains(labels, fmt.Sprintf("%q", n.SSID)) {
			labels = append(labels, fmt.Sprintf("%q", n.SSID))
		}
	}
	return strings.Join(labels, ", ")
}

// chooseWiFi picks a network for a device when --wifi-ssid wasn't given. A
// device that can only get online over Wi-Fi is asked which networks it
// sees, and the strongest saved one is used. Anything else (Ethernet or
// cellular gateways, or firmware that doesn't answer "ifs") gets no Wi-Fi,
// as before. It runs before the Blynk device is created, so a missing
// network costs nothing.
func chooseWiFi(sess *ble.Session, cfg *config.Config) (ssid, pass string, err error) {
	ifsCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	ifs, err := sess.Interfaces(ifsCtx)
	cancel()
	if err != nil {
		// Older firmware times out or refuses "ifs": carry on without Wi-Fi,
		// as before. A dropped link would fail pairing after the device is
		// created, so stop now instead.
		if ble.LinkLost(err) && !errors.Is(err, context.DeadlineExceeded) {
			return "", "", fmt.Errorf("read device interfaces: %w", err)
		}
		return "", "", nil
	}
	wifi, ok := needsWiFi(ifs)
	if !ok {
		return "", "", nil
	}
	if wifi.Scan != 1 {
		return "", "", errors.New("the device gets online only over Wi-Fi but can't list networks; pass --wifi-ssid")
	}

	fmt.Println("Asking the device which Wi-Fi networks it can see...")
	scanCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	seen, err := sess.ScanNetworks(scanCtx)
	cancel()
	if err != nil {
		return "", "", fmt.Errorf("list Wi-Fi networks: %w (or pass --wifi-ssid)", err)
	}
	n, ok := pickSavedNetwork(cfg, seen)
	if !ok {
		return "", "", fmt.Errorf("the device needs Wi-Fi, and none of the networks it can see is saved\n  it sees: %s\n  saved:   %s\nsave one with `blynk wifi add <ssid>`, or pass --wifi-ssid", visibleNetworksLabel(seen), savedNetworksLabel(cfg))
	}
	saved, _ := cfg.GetWiFi(n.SSID)
	fmt.Printf("✓ Wi-Fi %q (%d dBm), a saved network\n", n.SSID, n.RSSI)
	return n.SSID, saved.Password, nil
}
