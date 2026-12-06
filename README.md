# wacli source snapshots

These local snapshots contain the Brief-maintained wacli source for the 2 pinned platforms. Each `source/` folder contains the upstream MIT `LICENSE`. The folders contain no Git history or executable release assets.

| Platform | Source | Exact pin |
| --- | --- | --- |
| macOS | `macos/source/` | `brief-v0.19.0.6`, commit `bca6d4c0bdff7c6bc6739e8e7d5cd00e45238dc1` |
| Windows ARM64 | `windows-arm64/source/` | `brief-v0.19.0.5-windows-arm64-70bbdb0e`, base commit `3aeaf6ae1a55f8b58b340b6eb2f785b1333ac649`, plus the pinned patch |

The Windows `source/` folder contains the patched build input. The source manifest in `windows-arm64/provenance/` describes the base Git tree. The patch and build lock describe the change from that tree. The Windows provenance folder also contains the release build instructions, toolchain lock, and checksum record.

The macOS provenance folder contains Brief's helper lock and the release checksum record. The source folder matches the pinned Git tree. The release archive hash matches the helper lock. This snapshot does not claim a local rebuild of the macOS executable.

For the macOS pin, read `macos/provenance/wacli.lock.json` and `macos/provenance/checksums.txt`. For the Windows ARM64 pin, read `windows-arm64/provenance/wacli.source.lock.json`, `wacli.build.lock.json`, `wacli-win32-arm64.patch`, and `REPRODUCE-windows-arm64.md` in that folder. Keep this snapshot local until the full review approves a destination.
