param(
    [switch]$Console,
    [switch]$RebuildRes,
    [string]$Version = ""
)

$ErrorActionPreference = "Stop"
$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"

function ConvertTo-GoRsrcSyso {
    param([string]$Path)
    $raw = [System.IO.File]::ReadAllBytes($Path)
    $machine = [BitConverter]::ToUInt16($raw, 0)
    $numSec = [int][BitConverter]::ToUInt16($raw, 2)
    $symOff = [int][BitConverter]::ToUInt32($raw, 8)

    $r1Ptr = 0; $r1Size = 0; $r1RelPtr = 0; $r1NumRel = 0
    $r2Ptr = 0; $r2Size = 0
    for ($i = 0; $i -lt $numSec; $i++) {
        $off = 20 + $i * 40
        $name = [System.Text.Encoding]::ASCII.GetString($raw, $off, 8).TrimEnd([char]0)
        $size = [int][BitConverter]::ToUInt32($raw, $off + 16)
        $ptr  = [int][BitConverter]::ToUInt32($raw, $off + 20)
        $rPtr = [int][BitConverter]::ToUInt32($raw, $off + 24)
        $nRel = [int][BitConverter]::ToUInt16($raw, $off + 32)
        if ($name -eq ".rsrc`$01") { $r1Ptr = $ptr; $r1Size = $size; $r1RelPtr = $rPtr; $r1NumRel = $nRel }
        elseif ($name -eq ".rsrc`$02") { $r2Ptr = $ptr; $r2Size = $size }
    }
    if ($r1Size -eq 0 -or $r2Size -eq 0) { throw "Unexpected cvtres COFF layout in $Path" }

    $r1Aligned = ($r1Size + 7) -band (-bnot 7)
    $merged = New-Object byte[] ($r1Aligned + $r2Size)
    [Array]::Copy($raw, $r1Ptr, $merged, 0, $r1Size)
    [Array]::Copy($raw, $r2Ptr, $merged, $r1Aligned, $r2Size)

    $relocs = New-Object System.Collections.Generic.List[object]
    for ($i = 0; $i -lt $r1NumRel; $i++) {
        $off = $r1RelPtr + $i * 10
        $va = [BitConverter]::ToUInt32($raw, $off)
        $symIdx = [int][BitConverter]::ToUInt32($raw, $off + 4)
        $rtype = [BitConverter]::ToUInt16($raw, $off + 8)
        $sVal = [BitConverter]::ToUInt32($raw, $symOff + $symIdx * 18 + 8)
        $existing = [BitConverter]::ToUInt32($merged, [int]$va)
        $patched = [BitConverter]::GetBytes([uint32]($r1Aligned + $sVal + $existing))
        [Array]::Copy($patched, 0, $merged, [int]$va, 4)
        $relocs.Add(@{ VA = $va; Type = $rtype })
    }

    $dataPtr = [uint32](20 + 40)
    $relPtrOut = [uint32]($dataPtr + $merged.Length)
    $symPtrOut = [uint32]($relPtrOut + $relocs.Count * 10)

    $ms = New-Object System.IO.MemoryStream
    $bw = New-Object System.IO.BinaryWriter($ms)
    # COFF header
    $bw.Write([uint16]$machine)
    $bw.Write([uint16]1)
    $bw.Write([uint32]0)
    $bw.Write([uint32]$symPtrOut)
    $bw.Write([uint32]1)
    $bw.Write([uint16]0)
    $bw.Write([uint16]0)
    # .rsrc section header
    $secName = [byte[]](0x2E, 0x72, 0x73, 0x72, 0x63, 0x00, 0x00, 0x00)
    $bw.Write($secName)
    $bw.Write([uint32]0)
    $bw.Write([uint32]0)
    $bw.Write([uint32]$merged.Length)
    $bw.Write([uint32]$dataPtr)
    $bw.Write([uint32]$relPtrOut)
    $bw.Write([uint32]0)
    $bw.Write([uint16]$relocs.Count)
    $bw.Write([uint16]0)
    $bw.Write([uint32]0x40000040)
    # Raw data + relocs + single .rsrc symbol + empty string table
    $bw.Write($merged)
    foreach ($r in $relocs) {
        $bw.Write([uint32]$r.VA)
        $bw.Write([uint32]0)
        $bw.Write([uint16]$r.Type)
    }
    $bw.Write($secName)
    $bw.Write([uint32]0)
    $bw.Write([int16]1)
    $bw.Write([uint16]0)
    $bw.Write([byte]3)
    $bw.Write([byte]0)
    $bw.Write([uint32]4)
    $bw.Flush()
    [System.IO.File]::WriteAllBytes($Path, $ms.ToArray())
    $bw.Dispose()
    $ms.Dispose()
}

$repoRoot = $PSScriptRoot
if (-not $repoRoot) {
    $repoRoot = (Get-Location).Path
}

$goSumPath = Join-Path $repoRoot "go.sum"
if (-not (Test-Path $goSumPath)) {
    Write-Host "[Soide] Resolving go.sum via go mod tidy..." -ForegroundColor Cyan
    Push-Location $repoRoot
    try {
        go mod tidy
        if ($LASTEXITCODE -ne 0) {
            throw "go mod tidy failed with exit code $LASTEXITCODE"
        }
    } finally {
        Pop-Location
    }
}

$cmdDir = Join-Path $repoRoot "cmd\soide"
$sysoPath = Join-Path $cmdDir "soide_windows_amd64.syso"
$resInputs = @(
    (Join-Path $cmdDir "soide.rc"),
    (Join-Path $cmdDir "soide.manifest"),
    (Join-Path $cmdDir "soide.ico")
)

$needsResBuild = $RebuildRes -or -not (Test-Path $sysoPath)
if (-not $needsResBuild) {
    $sysoMtime = (Get-Item $sysoPath).LastWriteTimeUtc
    foreach ($resInput in $resInputs) {
        if ((Test-Path $resInput) -and ((Get-Item $resInput).LastWriteTimeUtc -gt $sysoMtime)) {
            $needsResBuild = $true
            break
        }
    }
}

if ($needsResBuild) {
    $rc = Get-ChildItem "C:\Program Files (x86)\Windows Kits\10\bin\*\x64\rc.exe" -ErrorAction SilentlyContinue | Select-Object -Last 1 -ExpandProperty FullName
    $incUm = Get-ChildItem "C:\Program Files (x86)\Windows Kits\10\Include\*\um" -ErrorAction SilentlyContinue | Select-Object -Last 1 -ExpandProperty FullName
    $incShared = Get-ChildItem "C:\Program Files (x86)\Windows Kits\10\Include\*\shared" -ErrorAction SilentlyContinue | Select-Object -Last 1 -ExpandProperty FullName
    $cvtres = Get-ChildItem "C:\Program Files*\Microsoft Visual Studio" -Recurse -Filter "cvtres.exe" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName
    if ($rc -and $incUm -and $incShared -and $cvtres) {
        Write-Host "[Soide] Compiling embedded PE resources (icon, version info, UAC manifest)..." -ForegroundColor Cyan
        Push-Location $cmdDir
        try {
            & $rc /nologo /i "$incUm" /i "$incShared" /fo soide.res soide.rc
            if ($LASTEXITCODE -ne 0) { throw "rc.exe failed with exit code $LASTEXITCODE" }
            & $cvtres /nologo /machine:amd64 /out:soide_windows_amd64.syso soide.res
            if ($LASTEXITCODE -ne 0) { throw "cvtres.exe failed with exit code $LASTEXITCODE" }
            Remove-Item soide.res -Force -ErrorAction SilentlyContinue
            ConvertTo-GoRsrcSyso $sysoPath
        } finally {
            Pop-Location
        }
    } elseif (-not (Test-Path $sysoPath)) {
        Write-Host "[Soide] Warning: rc.exe/cvtres.exe not found; building without embedded .syso resources." -ForegroundColor Yellow
    } else {
        Write-Host "[Soide] Warning: rc.exe/cvtres.exe not found; reusing existing .syso resources." -ForegroundColor Yellow
    }
}

# 仅省略 DWARF 调试段（-w），保留 PE COFF 符号表（不加 -s），以降低杀毒引擎对剥壳 Go 程序的启发式误报
$ldflags = "-w"
if (-not $Console) {
    # 默认隐藏控制台黑框（-once / -headless / -h 会自动挂载并重绑父终端输入输出）
    $ldflags += " -H=windowsgui"
}
if ($Version.Trim()) {
    $ldflags += " -X soide/internal/config.AppVersion=$($Version.Trim())"
}

$distDir = Join-Path $repoRoot "dist"
if (-not (Test-Path $distDir)) {
    New-Item -ItemType Directory -Force -Path $distDir | Out-Null
}
$outExe = Join-Path $distDir "soide.exe"

Write-Host "[Soide] Building Windows x64 Native D3D11/Mica binary (CGO_ENABLED=0)..." -ForegroundColor Cyan
Push-Location $repoRoot
try {
    go build -trimpath -ldflags="$ldflags" -o $outExe ./cmd/soide
    if ($LASTEXITCODE -ne 0) {
        throw "go build failed with exit code $LASTEXITCODE"
    }
} finally {
    Pop-Location
}

$sizeMB = [math]::Round((Get-Item $outExe).Length / 1MB, 2)
if (Test-Path $sysoPath) {
    Write-Host "[Soide] Done -> dist\soide.exe ($sizeMB MB, embedded icon + manifest + version info)" -ForegroundColor Green
} else {
    Write-Host "[Soide] Done -> dist\soide.exe ($sizeMB MB, no embedded .syso resources)" -ForegroundColor Yellow
}
