# Installing Iris

One command installs Iris (Iris), keeps it running in the background on your computer, and starts it again every time the computer starts. Nothing needs configuring: the API keys come from Matt's key server.

Matt sends you the command with the key server address already filled in. It looks like this, with `KEY-SERVER-URL` replaced:

**Windows** (paste into PowerShell or the Run box, Win+R):

```
powershell -ExecutionPolicy Bypass -c "& ([scriptblock]::Create((irm https://github.com/shtmthw/Iris/releases/latest/download/install.ps1))) 'KEY-SERVER-URL'"
```

**macOS and Linux** (paste into a terminal):

```
curl -fsSL https://github.com/shtmthw/Iris/releases/latest/download/install.sh | sh -s -- 'KEY-SERVER-URL'
```

When it finishes, the dashboard opens at **http://127.0.0.1:47812**. If something else already uses that port, the installer takes the next free one from 47813 to 47820 and prints it. Your clips and images are saved in the `Iris` folder in your home folder.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../docs/images/form-dark.webp">
  <img src="../docs/images/form-light.webp" width="800" alt="The Iris dashboard as it opens: a yellow bar asking What shot do you need?, with options, the request list and the API-key panel">
</picture>

Describe the shot you need in the yellow box and choose **Find footage**. The [repo README](../README.md#how-it-works) walks through the rest.

- **Update:** run the same command again. Your clips are kept.
- **Uninstall:** Windows: the same command with `-Uninstall` instead of the URL (`... install.ps1))) -Uninstall`). macOS/Linux: `curl -fsSL https://github.com/shtmthw/Iris/releases/latest/download/install.sh | sh -s -- --uninstall`. Your `Iris` folder is kept.

## What it sets up

| | Windows | macOS | Linux |
|---|---|---|---|
| Program | `%LOCALAPPDATA%\Iris` | `~/Library/Application Support/Iris` | `~/.local/share/iris` |
| Clips and images | `%USERPROFILE%\Iris` | `~/Iris` | `~/Iris` |
| Starts at | logon (scheduled task `Iris`, restarted if it stops; the Startup folder if tasks aren't allowed) | login (LaunchAgent `org.shtmthw.iris`, kept alive) | boot (systemd user service `iris` with linger; login if linger isn't allowed; XDG autostart without systemd) |
| Log | `%LOCALAPPDATA%\Iris\data\logs\iris.log` | `.../Iris/data/logs/iris.log` | `~/.local/share/iris/data/logs/iris.log` |

It downloads Iris from this repo's latest release, plus ffmpeg and ffprobe from [eugeneware/ffmpeg-static](https://github.com/eugeneware/ffmpeg-static/releases/tag/b6.1.1) release b6.1.1, which clipcut needs (6 or newer). Despite the release name, the builds are ffmpeg 6.1.1 on Windows, 7.0.2 on Linux and 6.0 on macOS (checked on the VMs 2026-12-13). The config is written for you with Matt's settings: the same model, the same form defaults, every source switched on, and videos and images with no recognised licence kept, each marked "licence_unknown" so you check it before use. The keys are fetched from the key server at start and every 10 minutes, and a copy is kept in the program folder as `keys.json` (readable only by you), so Iris still starts when Matt's PC is off. Uninstalling removes it.

No admin rights are needed on any system.

## For Matt

- **Publishing a version:** commit, then `scripts/release.sh vX.Y.Z "what changed"`. It builds all five platforms and creates the GitHub release. Teammates get it the next time they run the install command. The command installs the newest *release*, not `main`, so a pushed commit reaches nobody until you release it.
- **The commands to send** are printed by `keyserver/scripts/team-command.sh`. The key server URL is in `~/.config/iris-keyserver/server-url`. It is secret: anyone with it gets every key, so never commit it, and share the command only privately.
- **The default model** is in `SCORE_MODEL`/`STEER_MODEL` at the top of `install.sh` and `$ScoreModel`/`$SteerModel` in `install.ps1`. After changing them, release, and teammates rerun the command.

## Tested

On GitHub's virtual machines (`.github/workflows/vm-tests.yml`), all passing for v0.2.0 (2026-12-13) and v0.3.0 (2026-12-14): Ubuntu 24.04 (x86_64), Windows Server 2025 (10.0.26100) and macOS Tahoe 26.7.3 (25G342, Apple silicon). Each VM serves fake keys over a real https tunnel, runs the real installer, and checks:

- the dashboard moves to the next port when 47812 is taken;
- keys come from the key server, and the LLM model check passes;
- the config keeps unlicensed videos and images and has Matt's form defaults;
- Iris comes back after being killed (systemd / launchd / `iris supervise`);
- Iris comes back after a simulated boot or logon (systemd user manager restart / LaunchAgent reload / the logon task);
- Iris starts from its cached keys while the key server is down;
- running the command again updates in place and keeps the Iris folder;
- no key is written anywhere but `keys.json`;
- uninstalling removes the program and autostart and keeps the Iris folder.

Every Go and Rust test suite also runs on all three. Windows 10/11 desktops, Intel Macs and Linux distributions other than Ubuntu have not been tested.
