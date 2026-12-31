param(
    [string]$OutDir = "$PSScriptRoot\..\artifacts\v053\windows-amd64"
)
$ErrorActionPreference = "Stop"
$Root = Resolve-Path "$PSScriptRoot\.."
$Bundle = Join-Path $OutDir "LocalAIStudio"
$Res = Join-Path $Bundle "Resources"
New-Item -ItemType Directory -Force -Path $Res | Out-Null

Push-Location (Join-Path $Root "backend")
try {
    $env:CGO_ENABLED = "0"
    $env:GOOS = "windows"
    $env:GOARCH = "amd64"
    go build -trimpath -ldflags="-s -w" -o (Join-Path $Res "localai-backend.exe") .
    if ($LASTEXITCODE -ne 0) { throw "Go build failed" }
} finally {
    Pop-Location
}

$LauncherSrc = Join-Path $Root "desktop\windows\LocalAIStudio.c"
$LauncherOut = Join-Path $Bundle "LocalAIStudio.exe"
$IconResource = Join-Path $env:TEMP "localai-icon-$PID.res"
Push-Location (Join-Path $Root "desktop\windows")
try {
 if ((Get-Command gcc -ErrorAction SilentlyContinue) -and (Get-Command windres -ErrorAction SilentlyContinue)) {
    & windres StudioIcon.rc -O coff -o $IconResource
    if ($LASTEXITCODE -ne 0) { throw "Icon resource build failed" }
    & gcc -Os -s -mwindows $LauncherSrc $IconResource -luser32 -lgdi32 -lshell32 -ladvapi32 -o $LauncherOut
 } elseif (Get-Command zig -ErrorAction SilentlyContinue) {
    & zig rc /fo $IconResource StudioIcon.rc
    if ($LASTEXITCODE -ne 0) { throw "Icon resource build failed" }
    & zig cc -target x86_64-windows-gnu -Os -s "-Wl,--subsystem,windows" $LauncherSrc $IconResource -luser32 -lgdi32 -lshell32 -ladvapi32 -o $LauncherOut
 } elseif ((Get-Command cl -ErrorAction SilentlyContinue) -and (Get-Command rc -ErrorAction SilentlyContinue)) {
    & rc /fo $IconResource StudioIcon.rc
    if ($LASTEXITCODE -ne 0) { throw "Icon resource build failed" }
    & cl /O2 /Fe:$LauncherOut $LauncherSrc $IconResource user32.lib gdi32.lib shell32.lib advapi32.lib /link /SUBSYSTEM:WINDOWS
 } else { throw "No compiler and compatible resource compiler found" }
} finally { Pop-Location }

if ($LASTEXITCODE -ne 0) { throw "Desktop build failed" }
Remove-Item $IconResource -Force
Copy-Item (Join-Path $Root "python\worker.py") $Res -Force
Copy-Item (Join-Path $Root "python\voice.py") $Res -Force
Copy-Item (Join-Path $Root "scripts\runtime.py") $Res -Force
Copy-Item (Join-Path $Root "THIRD_PARTY_NOTICES.md") $Res -Force
Set-Content -Path (Join-Path $Res "studio-version.txt") -Value "0.5.7" -Encoding ASCII
Write-Host "Built Windows x64 bundle at $Bundle"
