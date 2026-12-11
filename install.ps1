# Installs the latest oopsguard release on Windows.
#   irm https://raw.githubusercontent.com/saiarung27/oops-guard/main/install.ps1 | iex
# Options: $env:OOPS_VERSION = "v0.1.0"; $env:OOPS_INSTALL_DIR = "C:\tools"
$ErrorActionPreference = "Stop"
$repo = "saiarung27/oops-guard"
$base = if ($env:OOPS_DOWNLOAD_BASE) { $env:OOPS_DOWNLOAD_BASE } else { "https://github.com/$repo/releases" }
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
$url = if ($env:OOPS_VERSION) { "$base/download/$($env:OOPS_VERSION)" } else { "$base/latest/download" }
$file = "oopsguard_windows_$arch.zip"

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("oopsguard-" + [Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Write-Host "Downloading $file..."
    Invoke-WebRequest -UseBasicParsing "$url/$file" -OutFile "$tmp\$file"
    Invoke-WebRequest -UseBasicParsing "$url/checksums.txt" -OutFile "$tmp\checksums.txt"
    $line = Select-String -Path "$tmp\checksums.txt" -Pattern " $([Regex]::Escape($file))$" | Select-Object -First 1
    $want = if ($line) { $line.Line.Split(" ")[0] } else { "" }
    $got = (Get-FileHash -Algorithm SHA256 "$tmp\$file").Hash.ToLower()
    if (-not $want -or $want -ne $got) { throw "checksum mismatch for $file; not installing" }
    Expand-Archive -Path "$tmp\$file" -DestinationPath $tmp -Force

    $dir = if ($env:OOPS_INSTALL_DIR) { $env:OOPS_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA "Programs\oopsguard" }
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    Copy-Item "$tmp\oops.exe" (Join-Path $dir "oops.exe") -Force

    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    if (-not ($userPath -split ";" | Where-Object { $_ -eq $dir })) {
        $newPath = (@($userPath -split ";" | Where-Object { $_ }) + $dir) -join ";"
        [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
        $env:Path = "$env:Path;$dir"
        Write-Host "Added $dir to your PATH (open a new terminal to pick it up)."
    }
    & (Join-Path $dir "oops.exe") version
    Write-Host "Next: oops install   (adds the hook to Claude Code, Codex, Cursor and Gemini CLI)"
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
