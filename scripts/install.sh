#!/usr/bin/env sh
# 编译并将 agy-accel 安装到 Antigravity 插件目录（macOS / Linux）
# 可通过环境变量 PLUGIN_DEST / VERSION / GO / ALLOWED_ROOTS（冒号分隔）覆盖默认配置。
set -eu

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
REPO_ROOT="$(dirname -- "$SCRIPT_DIR")"
PLUGIN_DEST="${PLUGIN_DEST:-${GEMINI_HOME:-$HOME/.gemini}/config/plugins/agy-accel}"
case "$PLUGIN_DEST" in
    "")
        echo "[agy-accel] PLUGIN_DEST 不能为空" >&2
        exit 1
        ;;
    /*) ;;
    *) PLUGIN_DEST="$PWD/$PLUGIN_DEST" ;;
esac
for relative_path in mcp_config.json rules/GEMINI.md agents/scout.md; do
    installed="$PLUGIN_DEST/$relative_path"
    if { [ -e "$installed" ] || [ -L "$installed" ]; } && [ ! -f "$REPO_ROOT/$relative_path" ]; then
        echo "[agy-accel] 目标目录包含旧版插件文件 $relative_path。请选用空的安装目录，或先备份并移走旧插件目录。" >&2
        exit 1
    fi
done

BIN_DIR="$REPO_ROOT/bin"
mkdir -p "$BIN_DIR"

GO_BIN="${GO:-go}"
if ! command -v "$GO_BIN" >/dev/null 2>&1; then
    echo "[agy-accel] 未找到 go 命令，请安装 Go 1.24+ (https://go.dev/dl/) 或通过环境变量 GO 指定路径。" >&2
    exit 1
fi

COMMIT="none"
if command -v git >/dev/null 2>&1; then
    COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo none)"
fi
if [ -z "${VERSION:-}" ]; then
    if command -v python3 >/dev/null 2>&1; then
        VERSION="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8")).get("version") or "dev")' "$REPO_ROOT/plugin.json" 2>/dev/null || echo dev)"
    elif command -v jq >/dev/null 2>&1; then
        VERSION="$(jq -r '.version // "dev"' "$REPO_ROOT/plugin.json" 2>/dev/null || echo dev)"
    else
        VERSION="dev"
    fi
fi
BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)"
PKG_VERSION="github.com/wegret/agy-accel/internal/version"
LDFLAGS="-s -w -X ${PKG_VERSION}.Version=${VERSION} -X ${PKG_VERSION}.Commit=${COMMIT} -X ${PKG_VERSION}.BuildDate=${BUILD_DATE}"

echo "[agy-accel] 正在编译原生二进制 (${VERSION} / ${COMMIT})..."
(cd "$REPO_ROOT" && "$GO_BIN" build -trimpath -ldflags "$LDFLAGS" -o "$BIN_DIR/agy-accel" ./cmd/agy-accel)

mkdir -p "$PLUGIN_DEST/bin"
PLUGIN_DEST="$(CDPATH= cd -- "$PLUGIN_DEST" && pwd)"
DEST_BIN="$PLUGIN_DEST/bin/agy-accel"

cp "$REPO_ROOT/plugin.json" "$PLUGIN_DEST/plugin.json"
for subdir in rules agents assets; do
    if [ -d "$REPO_ROOT/$subdir" ]; then
        mkdir -p "$PLUGIN_DEST/$subdir"
        cp -R "$REPO_ROOT/$subdir/." "$PLUGIN_DEST/$subdir/"
    fi
done

if [ -f "$REPO_ROOT/hooks.json" ]; then
    cp "$REPO_ROOT/hooks.json" "$PLUGIN_DEST/hooks.json"
fi

# 先写临时文件再 mv 替换，避免运行中二进制被直接截断。
cp "$BIN_DIR/agy-accel" "${DEST_BIN}.tmp"
chmod +x "${DEST_BIN}.tmp"
mv -f "${DEST_BIN}.tmp" "$DEST_BIN"

# 若包含 mcp_config.json，结构化写入绝对路径与可选授权 --root 参数（优先 python3/jq）。
if [ -f "$REPO_ROOT/mcp_config.json" ]; then
    ALLOWED_ROOTS_VAL="${ALLOWED_ROOTS:-}"
    if command -v python3 >/dev/null 2>&1; then
        python3 - "$REPO_ROOT/mcp_config.json" "$PLUGIN_DEST/mcp_config.json" "$DEST_BIN" "$ALLOWED_ROOTS_VAL" <<'PY'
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
        ' "$REPO_ROOT/mcp_config.json" > "$PLUGIN_DEST/mcp_config.json"
    else
        if [ -n "$ALLOWED_ROOTS_VAL" ]; then
            echo "[agy-accel] 错误：指定了 ALLOWED_ROOTS 但缺少 python3 或 jq，无法写入 --root 授权参数。" >&2
            exit 1
        fi
        echo "[agy-accel] 警告：缺少 python3 或 jq，无法结构化改写 mcp_config.json，请手动更新其中的 command 路径。" >&2
        cp "$REPO_ROOT/mcp_config.json" "$PLUGIN_DEST/mcp_config.json"
    fi
fi

echo "[agy-accel] 安装完成 -> $PLUGIN_DEST"
