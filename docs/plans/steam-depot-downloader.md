# Plan: a Go Steam depot downloader for steam-standalone

Status: shipped. The code is in `internal/depot`, `internal/steamcm` and
`plugins/steam-standalone/cmd/platypus-steam-dl`.

## Goal

Replace DepotDownloader in the `steam-standalone` plugin with our own Go
downloader that:

1. **Downloads at least as fast as the Steam client** on the same line. On the
   user's machine Steam reaches 325–711 Mbps; DepotDownloader manages
   1.4 MiB/s with 8 connections and 5 MiB/s with 24.
2. **Removes the .NET and DepotDownloader requirements.** The plugin should
   need only its own binaries (and `steam` for launch mode c).
3. Is **resumable, verifiable and incremental**: updates fetch only changed
   chunks, interrupted installs continue, and "verify files" repairs damage.

It downloads only what the logged-in account owns: Steam hands out depot keys
and manifest request codes only for licensed depots. No DRM or licence
bypass, and no Steam API emulators (same rule as the rest of the plugin plan).

## Why DepotDownloader is slow (the measured cause)

`~/.local/share/Steam/logs/content_log.txt` shows the Steam client:
- gets 32 download sources from `GetServersForSteamPipe` (CellID 14);
- uses only **9–11 connections**, raising the count while the rate keeps rising
  ("Increasing target number of download connections to 9 … 10 … 11");
- spreads them over **8–12 hosts at once** (`cache1-par1` … `cache12-par1`,
  some `ams1`).

DepotDownloader (v3.4.0, `CDNClientPool.cs`) sends every request to **one**
host: `GetConnection()` returns `servers[nextServer % servers.Count]`, and
`nextServer` only advances in `ReturnBrokenConnection()`. Adding connections
(`-max-downloads`) or forcing a region (`-cellid`) can't fix that. The cure is
a scheduler that spreads chunks over many hosts, which is the core of this plan.

## References

Study these to learn the protocol, then write our own code. Don't translate
files line by line: SteamKit2 is LGPL-2.1 and DepotDownloader is GPL-2.0, and
Platypus has no licence chosen yet.

| What | Where |
|---|---|
| CM connection, logon, service calls (ours, working) | `plugins/steam-standalone/bin/steam_cm.py` |
| Service RPCs: `GetServersForSteamPipe`, `GetManifestRequestCode`, `GetCDNAuthToken` | SteamKit2 `SteamKit2/Steam/Handlers/SteamContent/SteamContent.cs` |
| Depot keys (`ClientGetDepotDecryptionKey`), PICS product info and access tokens, licence list | SteamKit2 `SteamKit2/Steam/Handlers/SteamApps/SteamApps.cs` |
| CDN URLs, manifest download, timeouts | SteamKit2 `SteamKit2/Steam/CDN/Client.cs` |
| Chunk decrypt, decompress, checksum | SteamKit2 `SteamKit2/Steam/CDN/DepotChunk.cs` |
| Manifest binary format, filename decryption | SteamKit2 `SteamKit2/Types/DepotManifest.cs` |
| VZip (LZMA) and VSZa (zstd) containers | SteamKit2 `SteamKit2/Util/VZipUtil.cs`, `VZstdUtil.cs` |
| End-to-end flow: depot selection, updates, chunk reuse, validation | DepotDownloader `DepotDownloader/ContentDownloader.cs` |
| What to avoid: single-host pool | DepotDownloader `DepotDownloader/CDNClientPool.cs` |
| `.proto` definitions (content manifest, client/server messages, content system service) | SteamDatabase/Protobufs: `steam/content_manifest.proto`, `steam/steammessages_clientserver*.proto`, `steam/steammessages_contentsystem.steamclient.proto`, `steam/enums_clientserver.proto` |
| How the real client behaves on this account (hosts, connections, rates) | `~/.local/share/Steam/logs/content_log.txt` |
| Text KeyValues parser (PICS app info is text KV) | `internal/steam/kv.go` (ours) |

Repos: github.com/SteamRE/SteamKit, github.com/SteamRE/DepotDownloader,
github.com/SteamDatabase/Protobufs.

## Protocol facts (checked in the references above, 2026-10-07)

- **Manifest URL:** `depot/{depotId}/manifest/{manifestId}/5/{requestCode}`
  (`MANIFEST_VERSION = 5`; without a request code the last segment is
  omitted). **Chunk URL:** `depot/{depotId}/chunk/{chunkIdHex}`. The scheme is
  `http` or `https` according to the server entry. Some hosts need a CDN auth
  token from `ContentServerDirectory.GetCDNAuthToken` (`app_id`, `depot_id`,
  `host_name`).
- **Request codes** come from `ContentServerDirectory.GetManifestRequestCode`
  (`app_id`, `depot_id`, `manifest_id`, `app_branch`, `branch_password_hash`)
  and expire after about 5 minutes.
- **Server list:** `ContentServerDirectory.GetServersForSteamPipe` (`cell_id`,
  `max_servers`). DepotDownloader keeps types `SteamCache` and `CDN`, honours
  `allowed_app_ids`, and sorts by penalty, then `weighted_load`;
  `num_entries_in_client_list` repeats a server in the list.
- **Manifest file:** a zip with one entry. The entry is a sequence of
  `<uint32 magic><uint32 length><protobuf>` sections: payload `0x71F617D0`,
  metadata `0x1F4812BE`, signature `0x1B81B817`, end `0x32C415AB`. File names
  are encrypted when the metadata says so: base64, then the same AES scheme
  as chunks.
- **Chunk:** first 16 bytes are the IV encrypted with AES-256-ECB (depot key);
  the rest is AES-256-CBC with PKCS7. Then decompress by magic: `VSZa` = zstd,
  `VZa` = LZMA (VZip), `PK\x03\x04` = zip. Verify Adler-32 **seeded with 0**
  (not the usual 1) of the uncompressed data against `ChunkData.Checksum`.
- **VZip:** `'V' 'Z'` (0x5A56 LE), version `'a'`, uint32 CRC or timestamp,
  1 byte LZMA properties, uint32 dictionary size, LZMA stream, then a 10-byte
  footer: uint32 CRC, int32 decompressed size, `'z' 'v'` (0x767A LE).
- **Manifest data:** files carry name, flags (directory, executable, symlink
  with `LinkTarget`), total size and SHA-1 `FileHash`; chunks carry
  `ChunkID` (SHA-1), `Checksum`, `Offset`, `CompressedLength`,
  `UncompressedLength`. One chunk id can appear in several files.
- **Depot selection** (PICS app info, text KeyValues): `depots/<id>/config`
  with `oslist`, `osarch`, `language`, `lowviolence`; manifests at
  `depots/<id>/manifests/<branch>/gid`; `depotfromapp` points to another app's
  depot; password branches need `CheckAppBetaPassword`. PICS needs an access
  token per app (`ClientPICSAccessTokenRequest`) before `ClientPICSProductInfoRequest`.

Look up EMsg numbers in `enums_clientserver.proto`, not from memory.

## Live results (2026-10-07 and 2026-10-08, real account)

- **Speed:** SUPERHOT (1.13 GB download, 4.4 GB on disk) peaks at 355 Mbps
  and averages 237 Mbps, over 32 hosts with 8 to 11 connections. The Steam
  client reaches 325–711 Mbps on the same line.
- **Sizes** match DepotDownloader to the byte on three games: KAMI (Windows)
  and the Linux depots of Containment and Pressure.
- **Resume:** an install killed at 94.9% continues with the same job id and
  passes a full SHA-1 check.
- **Repair:** verify restores a deleted file and a corrupted one, and the next
  check is clean.
- **Update:** switching between two branches with the same content fetches zero
  bytes.
- **Password branches** answer the private-beta PICS call, and the manifest of
  one of their depots downloads and parses (issue #176).

Open live checks are in the
[plugin README](../../plugins/steam-standalone/README.md#not-checked-live-yet).
