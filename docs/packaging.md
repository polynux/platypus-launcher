# Packaging (issues #41, #82, #226)

Platypus ships as an **AppImage** (every distribution) and an **Arch Linux
package**. Both carry the same files: the pinned Electron, the built UI, the
core and the bundled plugins.

## Build and check

```sh
bun run package        # packaging/dist: the AppImage, a tar.gz, the plugin zips
bun run package:smoke  # runs that AppImage headless and checks it (needs Xvfb)
bun run package:arch   # the Arch package from that tar.gz (needs podman)
bun run package:check  # all three
```

`package` needs Go, bun, node 22 or later, `python3` (it reads the plugin manifests and
zips the plugins) and one `bun install`. It checks for them before it builds
anything, and `package:check` checks for Xvfb and podman too. A build that
fails leaves the artifacts already in `packaging/dist` alone.

| File in `packaging/dist` | What it is |
|---|---|
| `Platypus-<version>-x86_64.AppImage` | the app, for every distribution |
| `Platypus-<version>-x64.tar.gz` | the same files, the source of the Arch package |
| `platypus-plugin-<id>-<plugin version>.zip` | a store plugin that isn't bundled; Plugins → install from a zip |
| `platypus-launcher-bin-<version>-1-x86_64.pkg.tar.zst` | the Arch package |

The smoke test (`apps/desktop/scripts/smoke.mjs`) starts the app on an empty
home. It fails unless the page gets an answer from the core, the bundled
plugins install and are ready, the versions match, the AppImage's environment
stays out of the core (mounted, or unpacked and started by hand), the Chromium
sandbox is on wherever the system allows it and the notice shows elsewhere,
SIGTERM quits cleanly, and the five plugin zips install unapproved.
`package:arch` runs it again in its container, on the installed Arch package and
on the AppImage: the sandbox works there, whatever the build machine blocks.

## Version

The root `package.json` holds the app's only version, `major.minor.patch`. The
UI footer, the shell, the core (its first log line and its `initialize`
answer) and the file names take it from there at build time. A core built any
other way says `dev`. The PKGBUILD needs its own copy, so
`bun run set-version 0.3.0` writes both, and a desktop test fails when they
disagree. Plugins keep their own version in `plugin.json`, and the two protocols
(core, plugins) keep theirs.

### Release

1. `bun run set-version <x.y.z>`.
2. `bun run package:check`. It writes the tar.gz's checksum in
   `packaging/arch/PKGBUILD`.
3. Commit, tag `v<x.y.z>`, push the tag.
4. Attach to the GitHub release, **from that same run** (a second build has
   another checksum): the AppImage, the tar.gz, the `.pkg.tar.zst` and the plugin
   zips from `packaging/dist`, and `PKGBUILD` and
   `io.github.polynux.platypus.desktop` from `packaging/arch`.

Until a release exists, the committed checksum is the last local build's, and
running `package:arch` changes it; `git checkout packaging/arch` drops that.

## What the host must have

**AppImage.** A desktop with GTK 3, NSS, ALSA and Mesa's GBM, and FUSE
to mount itself (`fusermount3`, or `fusermount`; no libfuse2). Without FUSE:
`--appimage-extract-and-run`. Checked on bare Ubuntu 24.04 and Fedora 45
containers with only those libraries added.

**Arch package.** pacman installs what it needs; the tools below are its
`optdepends`.

Platypus asks the system for these tools and bundles none of them:

| Tool | For | When it is missing |
|---|---|---|
| `xdg-open` (xdg-utils) | opening links, folders and files; Steam games when the `steam` command isn't found | nothing opens |
| `umu-run` | Windows games through Proton outside Steam | Proton or Wine is started directly ([umu.md](umu.md)) |
| `wine`, or a Proton build | Windows games | they have no runner; native games still work |
| `python3` | the Epic, GOG, Amazon and standalone Steam plugins | the plugin shows "missing requirement" with a hint. The bundled plugins are Go and don't need it |
| `legendary`, `gogdl`, `nile` | the Epic, GOG and Amazon plugins | the same, for that plugin |
| `unshare` (util-linux), `pasta` (passt) | hidden, isolated runs of a store client (Ubisoft Connect) | the run is refused with the tool's name, and Ubisoft uses its visible client |
| `winetricks` | Windows components in a prefix | the action isn't offered |
| `gamemoderun`, `gamescope`, `mangohud` | the per-game options of that name | the option is skipped |
| `steam` | Steam games started through the client | the bundled plugin tries Flatpak's Steam, then `xdg-open steam://…`; the standalone Steam plugin shows "missing requirement", its manifest asks for it |

## Chromium's sandbox

The sandbox isolates the pages Platypus shows, store pages included, from the
user's files. It needs unprivileged user namespaces, or a setuid-root helper.

- **Arch package:** always on. Arch allows user namespaces, and the package
  installs `chrome-sandbox` setuid for kernels that don't.
- **AppImage where user namespaces work** (Arch, Fedora, most others): on.
- **AppImage where they are blocked** (Ubuntu 24.04+ through AppArmor, some
  hardened kernels): an AppImage can hold neither a setuid file nor an AppArmor
  profile, and Chromium refuses to start without one of the two. `packaging/AppRun`
  runs `platypus-core userns-probe`, which tries to create a user namespace and
  use its powers, and adds `--no-sandbox` only when that fails. It asks our own
  binary because AppArmor answers per program: the system's `unshare` can be
  allowed while Platypus is not. Platypus then shows a notice, in the user's
  language, before anything else: what is lost, the sysctl that brings it back,
  and Quit (the default) or Continue, with "don't ask again"
  (`no-sandbox-accepted` in the shell's folder). The next sandboxed start
  forgets that answer, so a system that blocks the sandbox again asks again.
- **tar.gz run by hand:** start `./AppRun`, which does the same. `./platypus`
  stops with an error in the terminal where user namespaces are blocked.

`--no-sandbox` covers the whole process, embedded store pages included.

The trade-off: refusing to start would be safer, but would leave the default
download unusable on stock Ubuntu; starting without a word would hide a real
loss of protection. So the user decides.

What the AppImage can't carry is the AppArmor profile (#223): a profile names a
fixed path and an AppImage mounts itself on a new one each time. The same block
stops the isolated store client runs, which then fall back or are refused. A
profile (#223) has to name `platypus-core` as well as `platypus`: `AppRun` asks
the first on behalf of the second.

## Arch package

Install the package from a release:

```sh
sudo pacman -U platypus-launcher-bin-<version>-1-x86_64.pkg.tar.zst
```

Or build it: put the release's `PKGBUILD` and `.desktop` file in one folder (or
use `packaging/arch` at the release's tag) and run `makepkg -si` there. It
downloads the release tar.gz. pacman doesn't
update it by itself: install the next release the same way.

`platypus-launcher-bin` is the only variant, and repackages the release tar.gz.
Why that one:

- Electron is a pinned prebuilt binary whatever the variant (never the system
  Electron), so a source package would only rebuild the small rest, with Go,
  bun and a download inside `build()`.
- Users get the files the smoke test ran on.

`platypus` is taken on the AUR by another program that also installs
`/usr/bin/platypus`, hence the longer name and the `conflicts`. The files go to
`/usr/lib/platypus`: namcap refuses ELF files under `/opt`.

namcap reports no error. Its warnings are expected: static Go binaries (no PIE,
RELRO or stripping), Chromium's own link flags, the setuid sandbox helper, and
two dependencies it can't see used: `xdg-utils` is run, and Electron loads
`libnotify` when it first notifies. Of the other libraries Electron loads that
way, `libpulse` and `libva` are `optdepends`, and the rest come with the
`depends`.

## Desktop integration

Both packages install `io.github.polynux.platypus.desktop` (the window's app id,
so docks match them) and a 512 px icon. An AppImage shows up in menus only once
a tool such as AppImageLauncher or Gear Lever integrates it. Platypus registers
no URL scheme. The AppImage carries no zsync update information: that names a
release URL, and there is no release yet.

## Plugins as separate packages

**Not bundled** (Epic, GOG, Amazon, standalone Steam, Ubisoft Connect): already
separate. The Ubisoft one also carries a Windows helper that runs in the
client's Wine prefix; `plugins/install.sh` builds it with the same Go, for
windows/386. Each is a zip with its own version, installed and approved by the
user. The manifest declares the protocol versions it speaks, and the core
refuses one it can't run.

**Bundled** (`steam`, `linux-compat`, `runner`): still inside the app. What ties
them to it:

- The ids are fixed in the core (`plugins.BundledPluginIDs`,
  `internal/app/app_bundled.go`). Only these may declare the `runner` capability
  or keep a `gameIdPrefix`, and zip install and uninstall refuse them.
- The core copies them from the folder next to its binary, or the single folder
  `$PLATYPUS_BUNDLED_PLUGINS` names, and approves them by itself. A plugin that
  another package put in that folder is ignored unless its id is one of the
  three.
- Updates come with the app: a newer bundled version replaces the installed
  copy. A distribution package would have no way to update or remove a user's
  copy in `<data>/plugins`.
- `runner` imports the core's own packages (`internal/runner`, `settings`,
  `plugins`, …), and `steam` shares `internal/steam`, so they are built from the
  same commit as the core.

Before `platypus-plugin-<id>` packages can exist, the core needs: a read-only
system plugin folder it lists besides the user's (removing the package then
removes the plugin), a rule for who approves what is in it, a rule for the same
id in both places, and trust that comes from somewhere other than a list of ids.

Platypus's own folders resolve from the environment, with the platform's
native folders as the default. A packager sets variables; a user overrides
the same way.

## Variables

| Folder | Precedence |
|---|---|
| data | `$PLATYPUS_DATA_DIR`, else the default below |
| config (resolver only) | `$PLATYPUS_CONFIG_DIR`, else the default below |
| cache (re-fetchable only) | `$PLATYPUS_CACHE_DIR`, else the default below |
| plugins | `$PLATYPUS_PLUGINS`, else `<data>/plugins` (the core honours it the same way `plugins/install.sh` does) |

The platform defaults are resolved in `internal/paths` (issue #82):

| Folder | Linux | Windows |
|---|---|---|
| data | `$XDG_DATA_HOME/platypus`, else `~/.local/share/platypus` | `%LOCALAPPDATA%\platypus` (`os.UserCacheDir`) |
| config | `$XDG_CONFIG_HOME/platypus`, else `~/.config/platypus` | `%APPDATA%\platypus` (`os.UserConfigDir`) |
| cache | `$XDG_CACHE_HOME/platypus`, else `~/.cache/platypus` | `%LOCALAPPDATA%\platypus\cache` |

On Windows, config roams with the user's profile and only holds settings;
data is machine-local (backups, the library and prefixes must not follow the
user to another machine), so it lives under the local app data folder. Go
exposes that folder only as `os.UserCacheDir`, and the cache nests under data
so the two never resolve alike.

An XDG variable counts only when set to an absolute path; relative or empty
means unset, per the spec. `settings.json` stays in the data dir; only the
game-info cache (re-fetchable) lives in the cache dir. The Electron shell
keeps its default `userData` unless `PLATYPUS_CONFIG_DIR` (else
`PLATYPUS_DATA_DIR`) is set, in which case it uses a `platypus-shell`
subfolder of it, and passes `PLATYPUS_*` through to the core it spawns.

With no variables set every path is byte-for-byte what it is today on Linux.
When `XDG_DATA_HOME` points elsewhere but only `~/.local/share/platypus`
exists, the legacy folder wins with one info log; data is never moved
automatically (Windows has no legacy folder to fall back to).

## What a packager sets

Flatpak example (config + data + cache redirected, plugins alongside data):

```sh
PLATYPUS_DATA_DIR=/var/data/platypus \
PLATYPUS_CONFIG_DIR=/var/config/platypus \
PLATYPUS_CACHE_DIR=/var/cache/platypus \
platypus
```

`PLATYPUS_PLUGINS` only when the plugin folder must live apart from data.
Steam install roots are not in the generic resolver (issue #82): the Steam
plugins report the roots a game needs (`game.saveContext`) and `internal/steam`,
which the plugins themselves import, finds the install at
`~/.local/share/Steam` first with `$XDG_DATA_HOME/Steam` as an extra
candidate. `PLATYPUS_STEAM_ROOT` pins the Steam lookup to one folder
(packagers, test fixtures).

## Save discovery

Save backup discovery uses the store plugin's roots (`game.saveContext`) plus
the OS-native common folders from `internal/paths.SaveDirsFor`: `home`,
`xdgData` and `xdgConfig` on Linux; `home`, `documents`, `appData`,
`localAppData`, `localAppDataLow`, `public`, `programData` and `windir` on
Windows. Ludusavi's `<win…>` placeholders expand inside a Wine/Proton prefix's
`drive_c` when there is one; a native game on a Windows host uses those
folders directly, and on Linux they stay unresolved.

## Bundled plugins (issue #54)

The distributable ships the `steam`, `linux-compat` and `runner` plugins as
ready plugin folders, and the core installs each on startup when it is
missing — existing users lose nothing. The dev run builds them too, so
`bun run dev` behaves like the packaged app.

- Source: `$PLATYPUS_BUNDLED_PLUGINS` (a folder of ready plugin folders),
  else `<dir of the core executable>/plugins`. The dev script
  (`apps/desktop/scripts/run.mjs`) builds into `apps/desktop/.build/bundled-plugins`
  and points the core at it; the packaged build
  (`apps/desktop/scripts/package.mjs` + `packaging/electron-builder.yml`)
  stages `packaging/stage/bundled-plugins` next to the core binary.
  Both go through `apps/desktop/scripts/bundled-plugins.mjs`.
- Install: atomic (temp dir + rename) into `<plugins>/<id>`, then approved
  with trust pre-seeded for that manifest hash. It never deletes or
  overwrites a different plugin folder: an existing `<id>` folder whose
  manifest names another plugin is left alone with a warning.
- Updates: when the bundled copy's manifest version is newer than the
  installed one, it replaces it and re-pins the hash, keeping the user's
  choices (stays disabled when disabled, keeps its install folder and
  allowed folders). A user install from `plugins/install.sh` with the same
  version (even a modified one, different hash) or a newer version is left
  alone in dev: bump the bundled version to roll it out.
- Game ids stay `steam_<appid>` (the manifest `gameIdPrefix`) and snapshots
  from before the move have their art URLs mapped, so no data migration.

## umu-launcher (issue #48)

Windows games can run through umu-launcher (see `docs/umu.md`); Platypus
uses it when `umu-run` is installed and falls back to a direct Proton/Wine
launch otherwise. Recommendation: depend on the distro's `umu-launcher`
package (`pacman -S umu-launcher` on Arch, `dnf install umu-launcher` on
Nobara, `pkgs.umu-launcher` on NixOS) rather than bundling it. Where no
distro package exists (e.g. inside a Flatpak), bundle the `umu-run` zipapp
with its Python dependencies instead; Platypus never writes to the
Lutris-bundled copy under `~/.local/share/lutris/runtime/umu`.
