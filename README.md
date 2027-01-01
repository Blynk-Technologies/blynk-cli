# blynk-cli

Command-line client for the [Blynk Platform API](https://docs.blynk.io/en/blynk.cloud/platform-https-api),
for Blynk employees working across many customer orgs/servers.

## Install

Binaries for Windows, macOS, and Linux (amd64 + arm64) are published on the
[latest release](https://github.com/Blynk-Technologies/blynk-cli/releases/latest).
The commands below install `v1.3.0` specifically — check the releases page
for a newer version and swap it into the URL if one exists.

### Linux / Raspberry Pi

Check your architecture first:

```bash
uname -m
```

`aarch64` → arm64 (e.g. a 64-bit Raspberry Pi OS on a Pi 4/5); `x86_64` → amd64.

```bash
curl -L https://github.com/Blynk-Technologies/blynk-cli/releases/download/v1.3.0/blynk-cli_1.3.0_linux_arm64.zip -o /tmp/blynk.zip \
  && unzip -o /tmp/blynk.zip -d /tmp/blynk-cli \
  && sudo install -m 755 /tmp/blynk-cli/blynk /usr/local/bin/blynk \
  && blynk --version
```

(swap `linux_arm64` for `linux_amd64` in the URL on an x86_64 machine)

### macOS

Check your architecture first (`arm64` = Apple Silicon, `x86_64` = Intel):

```bash
uname -m
```

```bash
curl -L https://github.com/Blynk-Technologies/blynk-cli/releases/download/v1.3.0/blynk-cli_1.3.0_darwin_arm64.zip -o /tmp/blynk.zip \
  && unzip -o /tmp/blynk.zip -d /tmp/blynk-cli \
  && sudo install -m 755 /tmp/blynk-cli/blynk /usr/local/bin/blynk \
  && blynk --version
```

(swap `darwin_arm64` for `darwin_amd64` on an Intel Mac)

### Windows (PowerShell)

```powershell
Invoke-WebRequest -Uri "https://github.com/Blynk-Technologies/blynk-cli/releases/download/v1.3.0/blynk-cli_1.3.0_windows_amd64.zip" -OutFile "$env:TEMP\blynk.zip"
Expand-Archive -Path "$env:TEMP\blynk.zip" -DestinationPath "$env:LOCALAPPDATA\blynk-cli" -Force
$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if ($userPath -notlike "*blynk-cli*") {
    [Environment]::SetEnvironmentVariable("Path", "$userPath;$env:LOCALAPPDATA\blynk-cli", "User")
}
& "$env:LOCALAPPDATA\blynk-cli\blynk.exe" --version
```

Open a new terminal afterward so the updated `PATH` takes effect. (An
ARM64 build is also published, for ARM-based Windows devices.)

## Usage

### Set up a profile for each server

A profile holds one organization's server and credentials. Add one for
every org/server you work with, then switch between them.

**1. Get credentials in that org's Blynk console**

Go to **Developer Zone → OAuth 2.0**. Open an existing entry, or click
**Create New Token**. Then:

- Set **Grant Type** to **Client credentials**.
- Copy the **Client ID**. **Show Secret** reveals the client secret.
- Under **Permissions**, enable what you'll use. Missing permissions show
  up as permission errors on those commands only.

| Commands | Permissions |
|---|---|
| `profile add`, `auth whoami` | Organizations (read) |
| `device list` / `get` | Devices (read), Templates (read) |
| `device provision` | Devices (create), Templates (read) |
| `rework run` | Devices (create, delete, control), Templates (read) |
| `shipment …` | Shipments; `deploy` also Devices + Templates (read) |
| `user …` | Users; `dev-mode` also "Change developer mode" |
| `device flash`, `device scan`, `wifi …` | none (no server involved) |

**2. Add the profile**

`--server` is the host in the console's address bar, without `https://`
or a path:

```bash
blynk profile add acme-prod --server acme.blynk.cloud --client-id <Client ID> --use
```

Leave out `--client-secret` and you're prompted for it with hidden input,
which keeps it out of your shell history. The credentials are checked
straight away, so a typo fails here rather than on first use. `--use`
makes this the current profile. Profiles are saved in
`~/.blynk/config.yaml` (`%USERPROFILE%\.blynk\config.yaml` on Windows).

Have a static access token instead of OAuth2 client credentials? Use
`--token <value>` in place of `--client-id`/`--client-secret`.

**3. Switch between them**

```bash
blynk profile list                        # all profiles; CURRENT shows which is active
blynk profile use acme-qa                 # change the current profile
blynk profile switch                      # same, with an interactive picker
blynk device list --profile acme-prod     # one command against another profile
```

Profile names can be shortened to any unambiguous part, e.g.
`--profile acme-p`. To work on two customers at once in different
terminals, set `BLYNK_PROFILE` in each:

```bash
export BLYNK_PROFILE=acme-prod            # PowerShell: $env:BLYNK_PROFILE = "acme-prod"
```

A `.blynk-profile` file containing a profile name sets the default for
commands run in that directory or below. Order of precedence: `--profile`,
then `--server`/`--token`/`--client-id` flags, then `BLYNK_PROFILE`, then
`.blynk-profile`, then the current profile.

### Commands

```bash
blynk auth whoami
blynk device list
blynk device get <id-or-name>
blynk device provision                           # pair over Bluetooth, no phone needed
blynk device flash --file firmware.bin           # update firmware over Bluetooth (Edgent ESP-IDF)
blynk device info HX78                           # firmware, chip, MACs of a unit in pairing mode
blynk shipment deploy --file firmware.bin --devices 12345
blynk user dev-mode jane@acme.com --on            # turn developer mode on/off for a user
```

### Save Wi-Fi networks for provisioning

Save the networks your devices join once, and `device provision` hands the
password over itself, without a prompt:

```bash
blynk wifi add "Office"                   # asks for the password with hidden input
blynk wifi list                           # passwords hidden; --reveal shows them
blynk device provision --template "LED Demo"   # a Wi-Fi-only board joins the strongest saved network it can see
```

`--wifi-ssid` still picks a network explicitly (for `rework run` too), and
uses the saved password. Saved networks live in the same
`~/.blynk/config.yaml` as the profiles. In CI, `BLYNK_WIFI_PASS` supplies
the password instead.

`device provision` and `device flash` need Bluetooth on the machine. Release binaries support
it on Windows, macOS and Linux (BlueZ). A macOS binary you build yourself
needs `CGO_ENABLED=1` (the default on a Mac) for it.

Run `blynk <command> --help` (or `blynk <command> <subcommand> --help`) for
full details on any command.

## License

MIT — see [LICENSE](LICENSE).
