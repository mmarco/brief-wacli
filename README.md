# wacli for Brief

Brief 1.110 connects to WhatsApp through WhatsApp Web in a Brief-owned Chrome profile. To connect an account, open Settings in Brief and choose WhatsApp. [Current setup guide](https://mmarco.github.io/brief/platform-setup.html)

This repository preserves the helper releases used by older versions of Brief. For those checkouts, consult the [public 1.102 helper lock](https://github.com/mmarco/brief/blob/804da98bd52f035ae81677506c9c61c11e779aab/wacli.lock.json). The commands below download and verify the historical releases.

## macOS

Download the universal binary archive and its checksum from [brief-v0.19.0.6](https://github.com/mmarco/brief-wacli/releases/tag/brief-v0.19.0.6). Continue when `shasum` reports `OK` for the archive.

```sh
release='https://github.com/mmarco/brief-wacli/releases/download/brief-v0.19.0.6'
archive='wacli_0.19.0-brief.6_universal_darwin_all.tar.gz'
curl -fL -o "$archive" "$release/$archive" &&
  curl -fL -o checksums.txt "$release/checksums.txt" &&
  shasum -a 256 -c checksums.txt
```

To rebuild a historical package, use the source input from the same release. Run this in the same shell to verify its SHA-256 against the archived lock.

```sh
source_archive='wacli-bca6d4c0bdff7c6bc6739e8e7d5cd00e45238dc1-source-input.tar.gz'
source_sha='ebfe43074ef87fc9938121df03011f666ebfbf6398716cf91ddac515c4750f72'
curl -fL -o "$source_archive" "$release/$source_archive" &&
  printf '%s  %s\n' "$source_sha" "$source_archive" | shasum -a 256 -c -
```

## Windows ARM64

Use PowerShell to download the files from [brief-v0.19.0.5-windows-arm64-70bbdb0e](https://github.com/mmarco/brief-wacli/releases/tag/brief-v0.19.0.5-windows-arm64-70bbdb0e) and check each one against `SHA256SUMS`. The ZIP contains the Windows binary. The source-input archive is used for packaging. The release also includes the original build record, `checksums-windows-arm64.txt`.

```powershell
$release = 'https://github.com/mmarco/brief-wacli/releases/download/brief-v0.19.0.5-windows-arm64-70bbdb0e'
$files = @(
    'wacli_0.19.0-brief.5_windows_arm64_70bbdb0e.zip'
    'wacli-3aeaf6ae1a55f8b58b340b6eb2f785b1333ac649-source-input.tar.gz'
    'checksums-windows-arm64.txt'
)
Invoke-WebRequest -UseBasicParsing "$release/SHA256SUMS" -OutFile SHA256SUMS -ErrorAction Stop
$manifest = Get-Content -LiteralPath SHA256SUMS -ErrorAction Stop
foreach ($file in $files) {
    Invoke-WebRequest -UseBasicParsing "$release/$file" -OutFile $file -ErrorAction Stop
    $hash = (Get-FileHash -LiteralPath $file -Algorithm SHA256 -ErrorAction Stop).Hash
    if ($manifest -notcontains "$hash  $file") { throw "Checksum mismatch for $file" }
    Write-Output "Verified $file"
}
```

## Source and build records

| Platform | Source used by the historical package | Build records |
| --- | --- | --- |
| macOS | [Source tree](macos/source/) at `bca6d4c0bdff7c6bc6739e8e7d5cd00e45238dc1` | [Helper lock and release checksum](macos/provenance/) |
| Windows ARM64 | [Patched source tree](windows-arm64/source/) based on `3aeaf6ae1a55f8b58b340b6eb2f785b1333ac649` | [Base source manifest, patch and build lock](windows-arm64/provenance/) · [Rebuild instructions](windows-arm64/provenance/REPRODUCE-windows-arm64.md) |

Both source trees include the upstream MIT license. [macOS license](macos/source/LICENSE) · [Windows license](windows-arm64/source/LICENSE)
