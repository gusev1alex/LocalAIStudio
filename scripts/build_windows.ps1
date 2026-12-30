param(
    [string]$OutDir = "$PSScriptRoot\..\artifacts\v051\windows-amd64"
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
if (Get-Command gcc -ErrorAction SilentlyContinue) {
    & gcc -Os -s -mwindows $LauncherSrc -luser32 -lgdi32 -lshell32 -ladvapi32 -o $LauncherOut
} elseif (Get-Command zig -ErrorAction SilentlyContinue) {
    & zig cc -target x86_64-windows-gnu -Os -s -Wl,--subsystem,windows $LauncherSrc -luser32 -lgdi32 -lshell32 -ladvapi32 -o $LauncherOut
} elseif (Get-Command cl -ErrorAction SilentlyContinue) {
    & cl /O2 /Fe:$LauncherOut $LauncherSrc user32.lib gdi32.lib shell32.lib advapi32.lib /link /SUBSYSTEM:WINDOWS
} else {
    throw "No C compiler (MinGW gcc, zig, or MSVC cl.exe) found on PATH to compile LocalAIStudio.exe"
}

if ($LASTEXITCODE -ne 0) { throw "Desktop build failed" }
Copy-Item (Join-Path $Root "python\worker.py") $Res -Force
Copy-Item (Join-Path $Root "python\voice.py") $Res -Force
Copy-Item (Join-Path $Root "scripts\runtime.py") $Res -Force
Copy-Item (Join-Path $Root "THIRD_PARTY_NOTICES.md") $Res -Force
Set-Content -Path (Join-Path $Res "studio-version.txt") -Value "0.5.1" -Encoding ASCII
Write-Host "Built Windows x64 bundle at $Bundle"
