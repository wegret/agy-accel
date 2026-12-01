# 安装 agy-accel 到 Antigravity 插件目录（Windows）
# 默认优先从 GitHub Release 下载对应架构预编译包（无需安装 Go）；
# 传入 --from-source / -FromSource 或预编译包不可用且处于源码仓库内时，回退本地 go build。
$ScriptRootDir = $PSScriptRoot

function Install-AgyAccel {
    [CmdletBinding(PositionalBinding = $false)]
    param(
        [string]$Dest = (Join-Path $HOME ".gemini\config\plugins\agy-accel"),
        [string]$Version = "",
        [string]$GoExe = "",
        [string[]]$Root = @(),
        [switch]$FromSource,
        [string]$ReleaseBaseUrl = "",
        [Parameter(ValueFromRemainingArguments = $true)]
        [string[]]$ExtraArgs = @()
    )

    $ErrorActionPreference = "Stop"

    # 兼容开发者跨平台习惯传入 GNU 风格长参数（如 --from-source / --dest / --version / --root）。
    $Idx = 0
    while ($Idx -lt $ExtraArgs.Count) {
        $Arg = $ExtraArgs[$Idx]
        switch -Regex ($Arg) {
            '^--from-source$' {
                $FromSource = $true
                $Idx++
            }
            '^--dest=(.+)$' {
                $Dest = $Matches[1]
                $Idx++
            }
            '^--dest$' {
                if ($Idx + 1 -ge $ExtraArgs.Count) { throw "Missing value for --dest" }
                $Dest = $ExtraArgs[$Idx + 1]
                $Idx += 2
            }
            '^--version=(.+)$' {
                $Version = $Matches[1]
                $Idx++
            }
            '^--version$' {
                if ($Idx + 1 -ge $ExtraArgs.Count) { throw "Missing value for --version" }
                $Version = $ExtraArgs[$Idx + 1]
                $Idx += 2
            }
            '^--root=(.+)$' {
                $Root += $Matches[1]
                $Idx++
            }
            '^--root$' {
                if ($Idx + 1 -ge $ExtraArgs.Count) { throw "Missing value for --root" }
                $Root += $ExtraArgs[$Idx + 1]
                $Idx += 2
            }
            '^--release-base-url=(.+)$' {
                $ReleaseBaseUrl = $Matches[1]
                $Idx++
            }
            '^--release-base-url$' {
                if ($Idx + 1 -ge $ExtraArgs.Count) { throw "Missing value for --release-base-url" }
                $ReleaseBaseUrl = $ExtraArgs[$Idx + 1]
                $Idx += 2
            }
            default {
                throw "Unknown argument: $Arg"
            }
        }
    }

    if (-not $FromSource -and ($env:AGY_ACCEL_FROM_SOURCE -match '^(1|true|yes|on)$')) {
        $FromSource = $true
    }
    if ([string]::IsNullOrWhiteSpace($ReleaseBaseUrl) -and -not [string]::IsNullOrWhiteSpace($env:AGY_ACCEL_RELEASE_BASE_URL)) {
        $ReleaseBaseUrl = $env:AGY_ACCEL_RELEASE_BASE_URL.Trim()
    }

    function Resolve-FullPath {
        param([string]$InputPath)
        $Candidate = $InputPath.Trim()
        if ([System.IO.Path]::IsPathRooted($Candidate)) {
            return [System.IO.Path]::GetFullPath($Candidate)
        }
        return [System.IO.Path]::GetFullPath((Join-Path (Get-Location).ProviderPath $Candidate))
    }

    if ([string]::IsNullOrWhiteSpace($Dest)) {
        throw "-Dest cannot be empty."
    }
    $Dest = Resolve-FullPath $Dest

    # 阻断旧版 rules/GEMINI.md 残留与新版 rules/AGENTS.md 双重加载冲突。
    $LegacyGeminiRule = Join-Path $Dest "rules\GEMINI.md"
    if (Test-Path -LiteralPath $LegacyGeminiRule) {
        throw "Legacy file detected at '$LegacyGeminiRule'. Please remove or back up the old plugin directory before installing."
    }

    $ResolvedRoots = @()
    $SeenRoots = @{}
    foreach ($RawRoot in $Root) {
        if ([string]::IsNullOrWhiteSpace($RawRoot)) { continue }
        $AbsRoot = Resolve-FullPath $RawRoot
        $Key = $AbsRoot.ToLowerInvariant()
        if (-not $SeenRoots.ContainsKey($Key)) {
            $SeenRoots[$Key] = $true
            $ResolvedRoots += $AbsRoot
        }
    }

    # 仅在确认 go.mod 属于本仓库时才认定处于源码目录，防止在其它 Go 项目内执行 irm | iex 时误判。
    function Find-LocalRepoRoot {
        $Candidates = @()
        if (-not [string]::IsNullOrWhiteSpace($ScriptRootDir)) {
            $Candidates += (Split-Path -Parent $ScriptRootDir)
        }
        $Candidates += (Get-Location).ProviderPath
        foreach ($Cand in $Candidates) {
            if ([string]::IsNullOrWhiteSpace($Cand)) { continue }
            $GoMod = Join-Path $Cand "go.mod"
            $MainGo = Join-Path $Cand "cmd\agy-accel\main.go"
            if ((Test-Path -LiteralPath $GoMod -PathType Leaf) -and (Test-Path -LiteralPath $MainGo -PathType Leaf)) {
                $ModText = Get-Content -Raw -Encoding UTF8 $GoMod
                if ($ModText -match 'module\s+github\.com/wegret/agy-accel\b') {
                    return $Cand
                }
            }
        }
        return ""
    }

    function Get-TargetArch {
        try {
            $OsArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToUpperInvariant()
            if ($OsArch -eq "X64" -or $OsArch -eq "AMD64") { return "amd64" }
            if ($OsArch -eq "ARM64") { return "arm64" }
        } catch {}
        $RawArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
        switch -Regex ([string]$RawArch) {
            '^(AMD64|X64)$' { return "amd64" }
            '^ARM64$' { return "arm64" }
            default { return "" }
        }
    }

    function Write-Utf8NoBom {
        param([string]$Path, [string]$Content)
        [System.IO.File]::WriteAllText($Path, $Content + "`n", [System.Text.UTF8Encoding]::new($false))
    }

    function Rewrite-HookCommand {
        param([string]$Command)
        if ($Command -match '^\./bin/agy-accel(\s+.*)?$') {
            return "bin\agy-accel.exe" + $Matches[1]
        }
        return $Command
    }

    $TempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("agy-accel-install-" + [System.Guid]::NewGuid().ToString("N"))
    $StageDir = Join-Path $TempDir "stage"
    New-Item -ItemType Directory -Force -Path $StageDir | Out-Null

    try {
        $StagedReady = $false
        $DownloadErrorMsg = ""

        if (-not $FromSource) {
            $Arch = Get-TargetArch
            if ([string]::IsNullOrWhiteSpace($Arch)) {
                $DownloadErrorMsg = "unsupported Windows architecture"
            } else {
                $AssetName = "agy-accel_windows_$Arch.zip"
                $BaseUrl = $ReleaseBaseUrl.TrimEnd('/')
                if ([string]::IsNullOrWhiteSpace($BaseUrl)) {
                    if ([string]::IsNullOrWhiteSpace($Version) -or $Version -eq "latest") {
                        $BaseUrl = "https://github.com/wegret/agy-accel/releases/latest/download"
                    } else {
                        $Tag = if ($Version.StartsWith("v")) { $Version } else { "v$Version" }
                        $BaseUrl = "https://github.com/wegret/agy-accel/releases/download/$Tag"
                    }
                }

                $ZipPath = Join-Path $TempDir $AssetName
                $ChecksumsPath = Join-Path $TempDir "checksums.txt"

                # PowerShell 5.1 默认可能未启用 TLS 1.2，访问 GitHub Release 前显式开启。
                try {
                    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12 -bor [Net.ServicePointManager]::SecurityProtocol
                } catch {}

                $DownloadedZip = $false
                try {
                    Write-Host "[agy-accel] Downloading prebuilt package $AssetName ..."
                    Invoke-WebRequest -UseBasicParsing -Uri "$BaseUrl/$AssetName" -OutFile $ZipPath
                    $DownloadedZip = $true
                } catch {
                    $DownloadErrorMsg = $_.Exception.Message
                }

                if ($DownloadedZip) {
                    try {
                        Invoke-WebRequest -UseBasicParsing -Uri "$BaseUrl/checksums.txt" -OutFile $ChecksumsPath
                    } catch {
                        throw "Downloaded $AssetName but failed to fetch checksums.txt for verification: $($_.Exception.Message)"
                    }

                    $ExpectedHash = ""
                    foreach ($Line in (Get-Content -Encoding UTF8 $ChecksumsPath)) {
                        $TrimmedLine = $Line.Trim()
                        if ($TrimmedLine -match '^([0-9a-fA-F]{64})\s+\*?(.+)$') {
                            if ($Matches[2].Trim() -eq $AssetName) {
                                $ExpectedHash = $Matches[1].ToLowerInvariant()
                                break
                            }
                        }
                    }
                    if ([string]::IsNullOrWhiteSpace($ExpectedHash)) {
                        throw "Checksum entry for $AssetName not found in checksums.txt."
                    }

                    $ActualHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $ZipPath).Hash.ToLowerInvariant()
                    if ($ActualHash -ne $ExpectedHash) {
                        throw "SHA-256 mismatch for ${AssetName}: expected $ExpectedHash, got $ActualHash."
                    }

                    Add-Type -AssemblyName System.IO.Compression.FileSystem
                    [System.IO.Compression.ZipFile]::ExtractToDirectory($ZipPath, $StageDir)

                    if (-not (Test-Path -LiteralPath (Join-Path $StageDir "plugin.json") -PathType Leaf) -or
                        -not (Test-Path -LiteralPath (Join-Path $StageDir "bin\agy-accel.exe") -PathType Leaf)) {
                        throw "Invalid prebuilt archive: missing plugin.json or bin/agy-accel.exe."
                    }
                    $StagedReady = $true
                }
            }
        }

        if (-not $StagedReady) {
            $RepoRoot = Find-LocalRepoRoot
            if ([string]::IsNullOrWhiteSpace($RepoRoot)) {
                if ($FromSource) {
                    throw "--from-source requires running inside a cloned agy-accel repository."
                }
                throw "Prebuilt package unavailable ($DownloadErrorMsg), and no local agy-accel source repository was found. Clone https://github.com/wegret/agy-accel and install Go 1.24+ to build with --from-source."
            }

            if (-not $FromSource -and -not [string]::IsNullOrWhiteSpace($DownloadErrorMsg)) {
                Write-Host "[agy-accel] Prebuilt package unavailable ($DownloadErrorMsg); falling back to local Go build..."
            }

            if ([string]::IsNullOrWhiteSpace($GoExe)) {
                $GoCmd = Get-Command go -ErrorAction SilentlyContinue
                if (-not $GoCmd) {
                    throw "Go toolchain not found in PATH. Install Go 1.24+ (https://go.dev/dl/) or omit --from-source once a prebuilt release is available."
                }
                $GoExe = $GoCmd.Source
            }

            $PluginMeta = Get-Content -Raw -Encoding UTF8 (Join-Path $RepoRoot "plugin.json") | ConvertFrom-Json
            $BuildVer = $Version
            if ([string]::IsNullOrWhiteSpace($BuildVer) -or $BuildVer -eq "latest") {
                $BuildVer = if ($PluginMeta.version) { [string]$PluginMeta.version } else { "dev" }
            } elseif ($BuildVer.StartsWith("v") -and $BuildVer.Length -gt 1) {
                $BuildVer = $BuildVer.Substring(1)
            }

            $Commit = "none"
            $GitCmd = Get-Command git -ErrorAction SilentlyContinue
            if ($GitCmd) {
                $GitOut = & $GitCmd.Source -C $RepoRoot rev-parse --short HEAD 2>$null
                if ($LASTEXITCODE -eq 0 -and -not [string]::IsNullOrWhiteSpace($GitOut)) {
                    $Commit = $GitOut.Trim()
                }
            }
            $BuildDate = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
            $PkgVersion = "github.com/wegret/agy-accel/internal/version"
            $LdFlags = "-s -w -X $PkgVersion.Version=$BuildVer -X $PkgVersion.Commit=$Commit -X $PkgVersion.BuildDate=$BuildDate"

            $StageBinDir = Join-Path $StageDir "bin"
            New-Item -ItemType Directory -Force -Path $StageBinDir | Out-Null
            $BuiltBin = Join-Path $StageBinDir "agy-accel.exe"

            Write-Host "[agy-accel] Building from source ($BuildVer / $Commit)..."
            $PrevCgo = $env:CGO_ENABLED
            $env:CGO_ENABLED = "0"
            Push-Location $RepoRoot
            try {
                & $GoExe build -trimpath -ldflags $LdFlags -o $BuiltBin ./cmd/agy-accel
                if ($LASTEXITCODE -ne 0) { throw "go build failed." }
            } finally {
                Pop-Location
                $env:CGO_ENABLED = $PrevCgo
            }

            foreach ($FileRel in @("plugin.json", "hooks.json", "mcp_config.json")) {
                $SrcFile = Join-Path $RepoRoot $FileRel
                if (Test-Path -LiteralPath $SrcFile -PathType Leaf) {
                    Copy-Item -Force $SrcFile (Join-Path $StageDir $FileRel)
                }
            }
            foreach ($SubDir in @("rules", "agents", "assets")) {
                $SrcSub = Join-Path $RepoRoot $SubDir
                if (Test-Path -LiteralPath $SrcSub -PathType Container) {
                    $DstSub = Join-Path $StageDir $SubDir
                    New-Item -ItemType Directory -Force -Path $DstSub | Out-Null
                    Copy-Item -Force -Recurse (Join-Path $SrcSub "*") $DstSub
                }
            }
        }

        $DestBinDir = Join-Path $Dest "bin"
        $DestBinPath = Join-Path $DestBinDir "agy-accel.exe"
        New-Item -ItemType Directory -Force -Path $DestBinDir | Out-Null

        Copy-Item -Force (Join-Path $StageDir "plugin.json") (Join-Path $Dest "plugin.json")
        foreach ($SubDir in @("rules", "agents", "assets")) {
            $SrcSub = Join-Path $StageDir $SubDir
            if (Test-Path -LiteralPath $SrcSub -PathType Container) {
                $DstSub = Join-Path $Dest $SubDir
                New-Item -ItemType Directory -Force -Path $DstSub | Out-Null
                Copy-Item -Force -Recurse (Join-Path $SrcSub "*") $DstSub
            }
        }

        # Windows 允许重命名运行中的 exe 但不允许直接覆盖写，借此支持宿主在线热替换。
        $StageBinPath = Join-Path $StageDir "bin\agy-accel.exe"
        $OldBinPath = "$DestBinPath.old"
        Remove-Item -Force $OldBinPath -ErrorAction SilentlyContinue
        try {
            Copy-Item -Force $StageBinPath $DestBinPath
        } catch {
            Move-Item -Force $DestBinPath $OldBinPath
            Copy-Item -Force $StageBinPath $DestBinPath
        }

        # 结构化改写 hooks.json，为 Windows cmd /c 提供原生反斜杠相对路径。
        $HooksSrc = Join-Path $StageDir "hooks.json"
        if (Test-Path -LiteralPath $HooksSrc -PathType Leaf) {
            $HooksObj = Get-Content -Raw -Encoding UTF8 $HooksSrc | ConvertFrom-Json
            foreach ($GroupProp in $HooksObj.PSObject.Properties) {
                foreach ($EventProp in $GroupProp.Value.PSObject.Properties) {
                    foreach ($Entry in @($EventProp.Value)) {
                        if ($Entry.PSObject.Properties["command"]) {
                            $Entry.command = Rewrite-HookCommand ([string]$Entry.command)
                        }
                        if ($Entry.PSObject.Properties["hooks"]) {
                            foreach ($Inner in @($Entry.hooks)) {
                                if ($Inner.PSObject.Properties["command"]) {
                                    $Inner.command = Rewrite-HookCommand ([string]$Inner.command)
                                }
                            }
                        }
                    }
                }
            }
            Write-Utf8NoBom -Path (Join-Path $Dest "hooks.json") -Content ($HooksObj | ConvertTo-Json -Depth 10)
        }

        $McpSrc = Join-Path $StageDir "mcp_config.json"
        if (Test-Path -LiteralPath $McpSrc -PathType Leaf) {
            $McpObj = Get-Content -Raw -Encoding UTF8 $McpSrc | ConvertFrom-Json
            $DestBinForward = $DestBinPath.Replace('\', '/')
            if ($McpObj.PSObject.Properties["mcpServers"]) {
                foreach ($SrvProp in $McpObj.mcpServers.PSObject.Properties) {
                    if ($SrvProp.Value.PSObject.Properties["command"] -and $SrvProp.Value.command -eq "./bin/agy-accel") {
                        $SrvProp.Value.command = $DestBinForward
                        if ($ResolvedRoots.Count -gt 0) {
                            $BaseArgs = @()
                            if ($SrvProp.Value.PSObject.Properties["args"] -and $null -ne $SrvProp.Value.args) {
                                $BaseArgs = @($SrvProp.Value.args)
                            }
                            $ExtraArgsList = @()
                            foreach ($R in $ResolvedRoots) {
                                $ExtraArgsList += @("--root", $R)
                            }
                            $SrvProp.Value | Add-Member -Force -NotePropertyName "args" -NotePropertyValue (@($BaseArgs) + @($ExtraArgsList))
                        }
                    }
                }
            }
            Write-Utf8NoBom -Path (Join-Path $Dest "mcp_config.json") -Content ($McpObj | ConvertTo-Json -Depth 10)
        }

        Write-Host "[agy-accel] Installed -> $Dest"
    } finally {
        Remove-Item -Recurse -Force $TempDir -ErrorAction SilentlyContinue
    }
}

Install-AgyAccel @args
