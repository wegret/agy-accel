# 编译并将 agy-accel 安装到 Antigravity 插件目录（Windows）
# 支持通过 -Dest 安装到全局目录或指定工作区 .agents/plugins/agy-accel。
param(
    [string]$Dest = (Join-Path $HOME ".gemini\config\plugins\agy-accel"),
    [string]$Version = "",
    [string]$GoExe = "",
    [string[]]$Root = @()
)

$ErrorActionPreference = "Stop"

function Resolve-FullPath {
    param([string]$InputPath)
    $Candidate = $InputPath.Trim()
    if ([System.IO.Path]::IsPathRooted($Candidate)) {
        return [System.IO.Path]::GetFullPath($Candidate)
    }
    return [System.IO.Path]::GetFullPath((Join-Path (Get-Location).ProviderPath $Candidate))
}

if ([string]::IsNullOrWhiteSpace($Dest)) {
    throw "-Dest 不能为空"
}
$Dest = Resolve-FullPath $Dest

$RepoRoot = Split-Path -Parent $PSScriptRoot
foreach ($RelativePath in @("mcp_config.json", "rules/GEMINI.md", "agents/scout.md")) {
    $Installed = Join-Path $Dest $RelativePath
    $Source = Join-Path $RepoRoot $RelativePath
    if ((Test-Path -LiteralPath $Installed) -and -not (Test-Path -LiteralPath $Source -PathType Leaf)) {
        throw "目标目录包含旧版插件文件 $RelativePath。请选用空的安装目录，或先备份并移走旧插件目录。"
    }
}

$BinDir = Join-Path $RepoRoot "bin"
New-Item -ItemType Directory -Force -Path $BinDir | Out-Null

if ([string]::IsNullOrWhiteSpace($GoExe)) {
    $GoCmd = Get-Command go -ErrorAction SilentlyContinue
    if (-not $GoCmd) {
        throw "未在 PATH 中找到 go 命令，请安装 Go 1.24+ (https://go.dev/dl/) 或通过 -GoExe 指定路径。"
    }
    $GoExe = $GoCmd.Source
}

$PluginMeta = Get-Content -Raw -Encoding UTF8 (Join-Path $RepoRoot "plugin.json") | ConvertFrom-Json
if ([string]::IsNullOrWhiteSpace($Version)) {
    $Version = if ($PluginMeta.version) { [string]$PluginMeta.version } else { "dev" }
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
$LdFlags = "-s -w -X $PkgVersion.Version=$Version -X $PkgVersion.Commit=$Commit -X $PkgVersion.BuildDate=$BuildDate"

$BuiltBin = Join-Path $BinDir "agy-accel.exe"
Write-Host "[agy-accel] 正在编译原生二进制 ($Version / $Commit)..."
Push-Location $RepoRoot
try {
    & $GoExe build -trimpath -ldflags $LdFlags -o $BuiltBin ./cmd/agy-accel
    if ($LASTEXITCODE -ne 0) { throw "Go 编译失败" }
} finally {
    Pop-Location
}

$DestBinDir = Join-Path $Dest "bin"
$DestBinPath = Join-Path $DestBinDir "agy-accel.exe"
New-Item -ItemType Directory -Force -Path $DestBinDir | Out-Null

Copy-Item -Force (Join-Path $RepoRoot "plugin.json") (Join-Path $Dest "plugin.json")
foreach ($SubDir in @("rules", "agents", "assets")) {
    $SrcSub = Join-Path $RepoRoot $SubDir
    if (Test-Path $SrcSub) {
        $DstSub = Join-Path $Dest $SubDir
        New-Item -ItemType Directory -Force -Path $DstSub | Out-Null
        Copy-Item -Force -Recurse (Join-Path $SrcSub "*") $DstSub
    }
}

# Windows 允许重命名运行中的 exe 但不允许覆盖写，借此支持宿主在线热替换。
$OldBinPath = "$DestBinPath.old"
Remove-Item -Force $OldBinPath -ErrorAction SilentlyContinue
try {
    Copy-Item -Force $BuiltBin $DestBinPath
} catch {
    Move-Item -Force $DestBinPath $OldBinPath
    Copy-Item -Force $BuiltBin $DestBinPath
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

# 结构化改写 hooks.json，为 Windows cmd /c 提供原生反斜杠相对路径。
$HooksSrc = Join-Path $RepoRoot "hooks.json"
if (Test-Path $HooksSrc) {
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

# 若包含 mcp_config.json，结构化写入安装后的二进制绝对路径与可选授权 --root 参数。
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

$McpSrc = Join-Path $RepoRoot "mcp_config.json"
if (Test-Path $McpSrc) {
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
                    $ExtraArgs = @()
                    foreach ($R in $ResolvedRoots) {
                        $ExtraArgs += @("--root", $R)
                    }
                    $SrvProp.Value | Add-Member -Force -NotePropertyName "args" -NotePropertyValue (@($BaseArgs) + @($ExtraArgs))
                }
            }
        }
    }
    Write-Utf8NoBom -Path (Join-Path $Dest "mcp_config.json") -Content ($McpObj | ConvertTo-Json -Depth 10)
}

Write-Host "[agy-accel] 安装完成 -> $Dest"
