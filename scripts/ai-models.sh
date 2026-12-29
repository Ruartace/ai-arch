#!/usr/bin/env bash
# ai-models：列出/切换 nea 的本地模型（改 nead.json 并重启 nead）
set -euo pipefail
MODELS_DIR="$HOME/.local/share/ai/models"
CFG="$HOME/.config/nea/nead.json"

usage() { echo "用法: ai-models list | ai-models use <文件名.gguf>"; }

cmd="${1:-list}"
case "$cmd" in
  list)
    cur=$(python3 -c "import json,sys;print(json.load(open(sys.argv[1]))['local']['model'])" "$CFG" 2>/dev/null || echo "")
    echo "当前模型: $cur"
    echo "可用模型:"
    for f in "$MODELS_DIR"/*.gguf; do
      [ -e "$f" ] || continue
      sz=$(du -h "$f" | cut -f1)
      mark=""
      [ "$f" = "$cur" ] && mark="  <- 当前"
      printf "  %-42s %6s%s\n" "$(basename "$f")" "$sz" "$mark"
    done
    ;;
  use)
    name="${2:-}"
    [ -n "$name" ] || { usage; exit 1; }
    target="$MODELS_DIR/$name"
    [ -f "$target" ] || { echo "找不到模型: $target"; exit 1; }
    python3 - "$CFG" "$target" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1]))
cfg.setdefault('local', {})['model'] = sys.argv[2]
json.dump(cfg, open(sys.argv[1], 'w'), ensure_ascii=False, indent=2)
print('已写入 model =', sys.argv[2])
PY
    export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
    systemctl --user restart nead && echo "nead 已重启，下一次请求生效"
    ;;
  *)
    usage; exit 1;;
esac
