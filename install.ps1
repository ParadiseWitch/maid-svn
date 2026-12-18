param([string]$InstallDir = (Join-Path $env:LOCALAPPDATA 'Programs\maid-svn'))

$ErrorActionPreference = 'Stop'
$arch = switch ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()) {
    'X64'   { 'amd64' }
    'Arm64' { 'arm64' }
    default { throw 'maid-svn 支持 Windows x64 和 ARM64。' }
}
$asset = "maid-svn-windows-$arch.exe"
$base = 'https://github.com/ParadiseWitch/maid-svn/releases/latest/download'
$download = New-TemporaryFile
$manifest = New-TemporaryFile
try {
    Invoke-WebRequest -UseBasicParsing "$base/$asset" -OutFile $download.FullName
    Invoke-WebRequest -UseBasicParsing "$base/checksums.txt" -OutFile $manifest.FullName
    $pattern = '^([a-fA-F0-9]{64})\s+\*?' + [regex]::Escape($asset) + '$'
    $line = Get-Content -LiteralPath $manifest.FullName |
        Where-Object { $_ -match $pattern } | Select-Object -First 1
    if (!$line -or $line -notmatch $pattern) { throw "发布清单没有 $asset 的 SHA-256。" }
    $expected = $Matches[1]
    $actual = (Get-FileHash -LiteralPath $download.FullName -Algorithm SHA256).Hash
    if ($expected -ne $actual) { throw '下载文件的 SHA-256 校验失败。' }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $InstallDir = (Resolve-Path -LiteralPath $InstallDir).Path
    $executable = Join-Path $InstallDir 'maid-svn.exe'
    Move-Item -LiteralPath $download.FullName -Destination $executable -Force
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (($userPath -split ';').TrimEnd('\') -notcontains $InstallDir.TrimEnd('\')) {
        $newPath = if ([string]::IsNullOrWhiteSpace($userPath)) { $InstallDir } else { "$($userPath.TrimEnd(';'));$InstallDir" }
        [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
    }
    if (($env:Path -split ';').TrimEnd('\') -notcontains $InstallDir.TrimEnd('\')) {
        $env:Path = "$($env:Path.TrimEnd(';'));$InstallDir"
    }
    & $executable version
    Write-Output "已安装到 $executable。输入 maid-svn 或 maid-svn web 启动。"
} finally {
    Remove-Item -LiteralPath $download.FullName, $manifest.FullName -Force -ErrorAction SilentlyContinue
}
