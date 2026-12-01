#!/usr/bin/env sh
# 安装 agy-accel 到 Antigravity 插件目录（macOS / Linux）
# 默认优先从 GitHub Release 下载对应平台预编译包（无需安装 Go）；
# 传入 --from-source 或预编译包不可用且处于源码仓库内时，回退本地 go build。
set -eu

FROM_SOURCE="${AGY_ACCEL_FROM_SOURCE:-0}"
PLUGIN_DEST="${PLUGIN_DEST:-${GEMINI_HOME:-$HOME/.gemini}/config/plugins/agy-accel}"
REQ_VERSION="${VERSION:-}"
GO_BIN="${GO:-go}"
ALLOWED_ROOTS_VAL="${ALLOWED_ROOTS:-}"
RELEASE_BASE_URL="${AGY_ACCEL_RELEASE_BASE_URL:-}"

append_root() {
    if [ -z "$ALLOWED_ROOTS_VAL" ]; then
        ALLOWED_ROOTS_VAL="$1"
    else
        ALLOWED_ROOTS_VAL="${ALLOWED_ROOTS_VAL}:$1"
    fi
}

while [ $# -gt 0 ]; do
    case "$1" in
        --from-source)
            FROM_SOURCE=1
            shift
            ;;
        --dest)
            [ $# -ge 2 ] || { echo "[agy-accel] 缺少 --dest 参数值" >&2; exit 2; }
            PLUGIN_DEST="$2"
            shift 2
            ;;
        --dest=*)
            PLUGIN_DEST="${1#*=}"
            shift
            ;;
        --version)
            [ $# -ge 2 ] || { echo "[agy-accel] 缺少 --version 参数值" >&2; exit 2; }
            REQ_VERSION="$2"
            shift 2
            ;;
        --version=*)
            REQ_VERSION="${1#*=}"
            shift
            ;;
        --root)
            [ $# -ge 2 ] || { echo "[agy-accel] 缺少 --root 参数值" >&2; exit 2; }
            append_root "$2"
            shift 2
            ;;
        --root=*)
            append_root "${1#*=}"
            shift
            ;;
        --release-base-url)
            [ $# -ge 2 ] || { echo "[agy-accel] 缺少 --release-base-url 参数值" >&2; exit 2; }
            RELEASE_BASE_URL="$2"
            shift 2
            ;;
        --release-base-url=*)
            RELEASE_BASE_URL="${1#*=}"
            shift
            ;;
        -h|--help)
            cat <<'EOF'
用法: install.sh [--from-source] [--dest <dir>] [--version <ver>] [--root <dir>]
EOF
            exit 0
            ;;
        *)
            echo "[agy-accel] 未知参数: $1" >&2;
            exit 2
            ;;
    esac
done

case "$PLUGIN_DEST" in
    "")
        echo "[agy-accel] PLUGIN_DEST 不能为空" >&2
        exit 1
        ;;
    /*) ;;
    *) PLUGIN_DEST="$PWD/$PLUGIN_DEST" ;;
esac

if [ -e "$PLUGIN_DEST/rules/GEMINI.md" ] || [ -L "$PLUGIN_DEST/rules/GEMINI.md" ]; then
    echo "[agy-accel] 目标目录包含旧版插件文件 rules/GEMINI.md。请选用空的安装目录，或先备份并移走旧插件目录。" >&2
    exit 1
fi

# 仅在确认 go.mod 属于本仓库时才认定处于源码目录，防止在其它项目内执行 curl | sh 时误判。
find_local_repo_root() {
    if [ -f "$0" ]; then
        script_dir="$(CDPATH= cd -- "$(dirname -- "$0")" 2>/dev/null && pwd || true)"
        if [ -n "$script_dir" ]; then
            cand="$(dirname -- "$script_dir")"
            if [ -f "$cand/go.mod" ] && [ -f "$cand/cmd/agy-accel/main.go" ] && grep -q 'github.com/wegret/agy-accel' "$cand/go.mod" 2>/dev/null; then
                echo "$cand"
                return 0
            fi
        fi
    fi
    if [ -f "$PWD/go.mod" ] && [ -f "$PWD/cmd/agy-accel/main.go" ] && grep -q 'github.com/wegret/agy-accel' "$PWD/go.mod" 2>/dev/null; then
        echo "$PWD"
        return 0
    fi
    echo ""
}

detect_os() {
    case "$(uname -s 2>/dev/null || echo unknown)" in
        Linux) echo "linux" ;;
        Darwin) echo "darwin" ;;
        *) echo "" ;;
    esac
}

detect_arch() {
    case "$(uname -m 2>/dev/null || echo unknown)" in
        x86_64|amd64) echo "amd64" ;;
        arm64|aarch64) echo "arm64" ;;
        *) echo "" ;;
    esac
}

download_file() {
    url="$1"
    out="$2"
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL --retry 2 -o "$out" "$url"
    elif command -v wget >/dev/null 2>&1; then
        wget -qO "$out" "$url"
    else
        return 127
    fi
}

compute_sha256() {
    target="$1"
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$target" | awk '{print tolower($1)}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$target" | awk '{print tolower($1)}'
    elif command -v openssl >/dev/null 2>&1; then
        openssl dgst -sha256 "$target" | awk '{print tolower($NF)}'
    else
        return 1
    fi
}

TMP_DIR="$(mktemp -d 2>/dev/null || mktemp -d -t agy-accel-install)"
STAGE_DIR="$TMP_DIR/stage"
mkdir -p "$STAGE_DIR"
trap 'rm -rf "$TMP_DIR"' EXIT INT TERM

STAGED_READY=0
DOWNLOAD_REASON=""

case "$FROM_SOURCE" in
    1|true|yes|on) FROM_SOURCE=1 ;;
    *) FROM_SOURCE=0 ;;
esac

if [ "$FROM_SOURCE" -eq 0 ]; then
    TARGET_OS="$(detect_os)"
    TARGET_ARCH="$(detect_arch)"
    if [ -z "$TARGET_OS" ] || [ -z "$TARGET_ARCH" ]; then
        DOWNLOAD_REASON="当前平台不受预编译包支持"
    else
        ASSET_NAME="agy-accel_${TARGET_OS}_${TARGET_ARCH}.tar.gz"
        BASE_URL="${RELEASE_BASE_URL%/}"
        if [ -z "$BASE_URL" ]; then
            if [ -z "$REQ_VERSION" ] || [ "$REQ_VERSION" = "latest" ]; then
                BASE_URL="https://github.com/wegret/agy-accel/releases/latest/download"
            else
                case "$REQ_VERSION" in
                    v*) TAG="$REQ_VERSION" ;;
                    *) TAG="v$REQ_VERSION" ;;
                esac
                BASE_URL="https://github.com/wegret/agy-accel/releases/download/$TAG"
            fi
        fi

        ARCHIVE_PATH="$TMP_DIR/$ASSET_NAME"
        CHECKSUMS_PATH="$TMP_DIR/checksums.txt"
        echo "[agy-accel] 正在下载预编译包 $ASSET_NAME ..."
        if download_file "$BASE_URL/$ASSET_NAME" "$ARCHIVE_PATH"; then
            if ! download_file "$BASE_URL/checksums.txt" "$CHECKSUMS_PATH"; then
                echo "[agy-accel] 错误：已下载 $ASSET_NAME，但拉取 checksums.txt 校验文件失败。" >&2
                exit 1
            fi

            EXPECTED_HASH="$(awk -v name="$ASSET_NAME" '
                NF >= 2 {
                    f = $2
                    sub(/^\*/, "", f)
                    if (f == name) { print tolower($1); exit }
                }
            ' "$CHECKSUMS_PATH")"
            if [ -z "$EXPECTED_HASH" ]; then
                echo "[agy-accel] 错误：checksums.txt 中缺少 $ASSET_NAME 的校验记录。" >&2
                exit 1
            fi

            ACTUAL_HASH="$(compute_sha256 "$ARCHIVE_PATH" || true)"
            if [ -z "$ACTUAL_HASH" ]; then
                echo "[agy-accel] 错误：未找到 sha256sum / shasum / openssl，无法验证安装包完整性。" >&2
                exit 1
            fi
            if [ "$ACTUAL_HASH" != "$EXPECTED_HASH" ]; then
                echo "[agy-accel] 错误：$ASSET_NAME SHA-256 校验不匹配（期望 $EXPECTED_HASH，实际 $ACTUAL_HASH）。" >&2
                exit 1
            fi

            tar -xzf "$ARCHIVE_PATH" -C "$STAGE_DIR"
            if [ ! -f "$STAGE_DIR/plugin.json" ] || [ ! -f "$STAGE_DIR/bin/agy-accel" ]; then
                echo "[agy-accel] 错误：预编译包结构无效，缺少 plugin.json 或 bin/agy-accel。" >&2
                exit 1
            fi
            STAGED_READY=1
        else
            DOWNLOAD_REASON="无法下载 $BASE_URL/$ASSET_NAME"
        fi
    fi
fi

if [ "$STAGED_READY" -eq 0 ]; then
    REPO_ROOT="$(find_local_repo_root)"
    if [ -z "$REPO_ROOT" ]; then
        if [ "$FROM_SOURCE" -eq 1 ]; then
            echo "[agy-accel] 错误：--from-source 需要先克隆源码仓库并在仓库内执行。" >&2
        else
            echo "[agy-accel] 错误：预编译包不可用（${DOWNLOAD_REASON}），且当前不在源码仓库内，无法回退本地编译。若需从源码构建，请安装 Go 1.24+ 并克隆仓库后执行 sh scripts/install.sh --from-source。" >&2
        fi
        exit 1
    fi

    if [ "$FROM_SOURCE" -eq 0 ] && [ -n "$DOWNLOAD_REASON" ]; then
        echo "[agy-accel] 预编译包不可用（${DOWNLOAD_REASON}），回退本地源码编译..."
    fi

    if ! command -v "$GO_BIN" >/dev/null 2>&1; then
        echo "[agy-accel] 未找到 go 命令，请安装 Go 1.24+ (https://go.dev/dl/) 或等待预编译版本发布后直接安装。" >&2
        exit 1
    fi

    COMMIT="none"
    if command -v git >/dev/null 2>&1; then
        COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo none)"
    fi
    BUILD_VER="$REQ_VERSION"
    if [ -z "$BUILD_VER" ] || [ "$BUILD_VER" = "latest" ]; then
        if command -v python3 >/dev/null 2>&1; then
            BUILD_VER="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8")).get("version") or "dev")' "$REPO_ROOT/plugin.json" 2>/dev/null || echo dev)"
        elif command -v jq >/dev/null 2>&1; then
            BUILD_VER="$(jq -r '.version // "dev"' "$REPO_ROOT/plugin.json" 2>/dev/null || echo dev)"
        else
            BUILD_VER="dev"
        fi
    else
        BUILD_VER="${BUILD_VER#v}"
    fi
    BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)"
    PKG_VERSION="github.com/wegret/agy-accel/internal/version"
    LDFLAGS="-s -w -X ${PKG_VERSION}.Version=${BUILD_VER} -X ${PKG_VERSION}.Commit=${COMMIT} -X ${PKG_VERSION}.BuildDate=${BUILD_DATE}"

    mkdir -p "$STAGE_DIR/bin"
    echo "[agy-accel] 正在从源码编译原生二进制 (${BUILD_VER} / ${COMMIT})..."
    (cd "$REPO_ROOT" && CGO_ENABLED=0 "$GO_BIN" build -trimpath -ldflags "$LDFLAGS" -o "$STAGE_DIR/bin/agy-accel" ./cmd/agy-accel)

    for rel_file in plugin.json hooks.json mcp_config.json; do
        if [ -f "$REPO_ROOT/$rel_file" ]; then
            cp "$REPO_ROOT/$rel_file" "$STAGE_DIR/$rel_file"
        fi
    done
    for subdir in rules agents assets; do
        if [ -d "$REPO_ROOT/$subdir" ]; then
            mkdir -p "$STAGE_DIR/$subdir"
            cp -R "$REPO_ROOT/$subdir/." "$STAGE_DIR/$subdir/"
        fi
    done
fi

mkdir -p "$PLUGIN_DEST/bin"
PLUGIN_DEST="$(CDPATH= cd -- "$PLUGIN_DEST" && pwd)"
DEST_BIN="$PLUGIN_DEST/bin/agy-accel"

cp "$STAGE_DIR/plugin.json" "$PLUGIN_DEST/plugin.json"
for subdir in rules agents assets; do
    if [ -d "$STAGE_DIR/$subdir" ]; then
        mkdir -p "$PLUGIN_DEST/$subdir"
        cp -R "$STAGE_DIR/$subdir/." "$PLUGIN_DEST/$subdir/"
    fi
done

if [ -f "$STAGE_DIR/hooks.json" ]; then
    cp "$STAGE_DIR/hooks.json" "$PLUGIN_DEST/hooks.json"
fi

# 先写临时文件再 mv 替换，避免运行中二进制被直接截断。
cp "$STAGE_DIR/bin/agy-accel" "${DEST_BIN}.tmp"
chmod +x "${DEST_BIN}.tmp"
mv -f "${DEST_BIN}.tmp" "$DEST_BIN"

if [ -f "$STAGE_DIR/mcp_config.json" ]; then
    if command -v python3 >/dev/null 2>&1; then
        python3 - "$STAGE_DIR/mcp_config.json" "$PLUGIN_DEST/mcp_config.json" "$DEST_BIN" "$ALLOWED_ROOTS_VAL" <<'PY'
import json, os, sys
src, dst, bin_path, raw_roots = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
roots = []
seen = set()
for item in raw_roots.split(os.pathsep):
    s = item.strip()
    if not s:
        continue
    abs_root = os.path.abspath(s)
    if abs_root not in seen:
        seen.add(abs_root)
        roots.append(abs_root)
with open(src, "r", encoding="utf-8") as f:
    data = json.load(f)
for srv in (data.get("mcpServers") or {}).values():
    if isinstance(srv, dict) and srv.get("command") == "./bin/agy-accel":
        srv["command"] = bin_path
        if roots:
            args = list(srv.get("args") or [])
            for r in roots:
                args.extend(["--root", r])
            srv["args"] = args
with open(dst, "w", encoding="utf-8") as f:
    json.dump(data, f, indent=2, ensure_ascii=False)
    f.write("\n")
PY
    elif command -v jq >/dev/null 2>&1; then
        EXTRA_ARGS="[]"
        if [ -n "$ALLOWED_ROOTS_VAL" ]; then
            OLD_IFS="$IFS"
            IFS=':'
            set -f
            for item in $ALLOWED_ROOTS_VAL; do
                [ -z "$item" ] && continue
                case "$item" in
                    /*) abs_root="$item" ;;
                    *) abs_root="$PWD/$item" ;;
                esac
                EXTRA_ARGS="$(jq -n --argjson arr "$EXTRA_ARGS" --arg r "$abs_root" '$arr + ["--root", $r]')"
            done
            set +f
            IFS="$OLD_IFS"
        fi
        jq --arg bin "$DEST_BIN" --argjson extra "$EXTRA_ARGS" '
            if .mcpServers then
                .mcpServers |= with_entries(
                    if .value.command == "./bin/agy-accel" then
                        .value.command = $bin
                        | if ($extra | length) > 0 then .value.args = ((.value.args // []) + $extra) else . end
                    else . end
                )
            else . end
        ' "$STAGE_DIR/mcp_config.json" > "$PLUGIN_DEST/mcp_config.json"
    else
        if [ -n "$ALLOWED_ROOTS_VAL" ]; then
            echo "[agy-accel] 错误：指定了 ALLOWED_ROOTS 但缺少 python3 或 jq，无法写入 --root 授权参数。" >&2
            exit 1
        fi
        echo "[agy-accel] 警告：缺少 python3 或 jq，无法结构化改写 mcp_config.json，请手动更新其中的 command 路径。" >&2
        cp "$STAGE_DIR/mcp_config.json" "$PLUGIN_DEST/mcp_config.json"
    fi
fi

echo "[agy-accel] 安装完成 -> $PLUGIN_DEST"
