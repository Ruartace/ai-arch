# bench-log

统一口径：`llama-bench -m Qwen3-1.7B-Q4_K_M.gguf -t 4 -ngl 99 --no-warmup -p 256 -n 64 -r 2`（Vulkan / Intel UHD JSL，双通道 2133MT/s）

| date | label | pp256 t/s | tg64 t/s | note |
|---|---|---|---|---|
| 2026-12-29 | baseline | 14.41 ± 0.01 | 3.59 ± 0.00 | 初始配置（t=4, ub=512, fa=auto, KV f16） |
| 2026-12-29 | -t 3 | 14.00 ± 0.59 | 3.55 ± 0.07 | 无差别 |
| 2026-12-29 | -ub 256 | 14.00 ± 0.59 | 3.55 ± 0.07 | 无差别 |
| 2026-12-29 | -fa on | 14.00 ± 0.59 | 3.55 ± 0.06 | 无差别 |
| 2026-12-29 | -fa on + kv q8_0 | 13.99 ± 0.67 | 3.51 ± 0.06 | 无差别 |
| 2026-12-29 | performance governor | 13.98 ± 0.59 | 3.57 ± 0.06 | 无差别，已回退 schedutil |
| 2026-12-29 | CPU-only backend (-t 4, native) | 4.88 ± 0.01 | 3.54 ± 0.01 | tg 持平，prefill 慢 3 倍 → 定论保留 Vulkan |
| 2026-12-29 12:13 | Q4_0 (Vulkan) | 14.10 ± 1.03 | 4.03 ± 0.18 | tg +12%（2 reps 有噪声），prefill 持平；Q4_0 质量略降，默认仍用 Q4_K_M |
