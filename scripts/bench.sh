#!/usr/bin/env bash
# 用法: scripts/bench.sh [label]
# 跑一遍标准 bench（pp256/tg64）并追加一行到 docs/bench-log.md
set -euo pipefail
REPO="$(cd "$(dirname "$0")/.." && pwd)"
MODEL="${NEA_BENCH_MODEL:-$HOME/.local/share/ai/models/Qwen3-1.7B-Q4_K_M.gguf}"
BENCH="${NEA_BENCH_BIN:-$HOME/.local/bin/llama-bench}"
LABEL="${1:-adhoc}"
OUT="$REPO/docs/bench-log.md"

row="$($BENCH -m "$MODEL" -t 4 -ngl 99 --no-warmup -p 256 -n 64 -r 2 2>/dev/null)"
pp="$(echo "$row" | grep ' pp256 ' | awk -F'|' '{print $8}' | xargs)"
tg="$(echo "$row" | grep ' tg64 ' | awk -F'|' '{print $8}' | xargs)"

[ -f "$OUT" ] || printf '# bench-log\n\n| date | label | pp256 t/s | tg64 t/s | note |\n|---|---|---|---|---|\n' > "$OUT"
printf '| %s | %s | %s | %s | |\n' "$(date '+%F %H:%M')" "$LABEL" "$pp" "$tg" >> "$OUT"
tail -2 "$OUT"
