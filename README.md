# ai-arch

**nea** —— 袁鑫的 Arch Linux 个人 AI 助手（从零自建，无框架，Go 标准库零依赖）。

## 架构

```
  nea CLI / kitty 浮窗 / 管道
            │  OpenAI 兼容 (127.0.0.1:8787)
            ▼
      nead  网关: 路由 + 用量记账 + 月预算熔断
        ├── local → llama-server (:18080) → Qwen3-1.7B Q4_K_M（Vulkan，按需启停）
        └── cloud → 云 API（OpenAI 兼容，key 走环境变量）
```

- **nea**：CLI 入口（一问一答 / 交互 chat / 管道 / remember）
- **nead**：常驻网关（systemd 用户服务），本地模型按需拉起、空闲自动杀
- 模型：`~/.local/share/ai/models/Qwen3-1.7B-Q4_K_M.gguf`
- 引擎：`~/.local/bin/llama-server`（llama.cpp，Vulkan + 本机指令集）

## 目录

- `cmd/nead` 网关；`cmd/nea` CLI
- `config/profile.md` nea 的人格设定；`config/nead.json.example` 配置模板；`config/nead.service` systemd 单元
- `scripts/bootstrap.sh` 新机一键复现
- `docs/tool-radar.md` GitHub 工具雷达

## 快速使用

```bash
nea "把 systemctl 列出失败服务的命令给我"
nea chat                    # 交互会话（/clear /remember /exit）
journalctl -b | nea "总结错误"
nea remember "我的笔记本是 arch-rte，Vulkan 跑 llama.cpp"
nea -m cloud "难题走云"
nea do "列出 ~/Projects/ai-arch 并一句话总结 README"   # 只读 agent（M2：fs_list/fs_read/fs_search/sys_info，日志 ~/.local/share/nea/agent-log.jsonl）
nea do -y "在 ~/Projects/demo 下写 hello.txt 内容 hello"  # 写操作（先确认；-y 跳过交互确认）
nea undo --list     # 看事务；nea undo 撤销最近一笔；nea undo <txn-id> 指定
nea stats            # 本月/今日用量与预算占比
```

## 写操作（M3-mini）

- 只允许在 `~/.config/nea/agent.json` 的 `write_roots` 内写（默认 `~/Projects`），敏感路径仍拒
- `max_steps`：本地/auto agent 单次任务最多工具步数（默认 8）；`max_steps_cloud`：云端步数上限（默认 16，云端能力强可放宽）；范围 1~30，在 agent.json 配。这是防失控护栏，不是思考
- `fs_write`：创建/整文件覆盖（覆盖前备份旧内容，原子写）；`fs_edit`：局部替换（old→new 必须唯一）；`fs_trash`：文件或目录移入撤销区（非真删）
- 交互模式下每次写前显示预览并询问 `[y/N]`；非交互模式必须加 `-y`，否则拒绝
- 事务目录：`~/.local/share/nea/txn/`（`index.jsonl` + 每个事务的 backup/trashfile），撤销后目录改名 `.undone`
- `nea undo --list`（摘要+最近 15 条，`--all` 看全部）；`nea undo --prune [days]` 清理已撤销事务目录（默认 7 天）

## 快照 / 回滚（P1）

- `nea snapshot [label]`：对 write_roots 做一次完整文件级快照，存 `~/.local/share/nea/snapshots/<id>/`（含 manifest.json）
- `nea snapshot --list`：列出所有快照（id、时间、文件数、大小）
- `nea rollback [-y] [--no-pre] <id>`：把 write_roots 恢复到快照状态（快照里没有的文件会被删掉）；回滚前自动再打一份 `pre-rollback` 快照做安全网

## 配置

- `~/.config/nea/nead.json`：网关配置（云 API base_url/model、预算、本地参数）
- `~/.config/nea/env`：`NEA_CLOUD_KEY=...`（chmod 600，别进 git）
- `~/.config/nea/profile.md` + `~/.local/share/nea/memory.md`：人格与长期记忆
- 数据：`~/.local/share/nea/usage.jsonl`（用量）、`llama-server.log`

## KDE 热键浮窗（可选）

- 脚本：`~/.local/bin/nea-float`（即 `kitty --class nea-float --title nea -e nea chat`）
- 快捷键：系统设置 → 键盘 → 快捷键 → 添加 → 命令或脚本 → 填 `/home/rte/.local/bin/nea-float` → 绑定（如 Meta+A）
- 窗口规则（可选）：系统设置 → 窗口管理 → 窗口规则 → 新增：窗口类 `nea-float` → 保持在上方（强制）+ 大小 720×460（强制）

## 云路由

- `~/.config/nea/nead.json` 的 `cloud` 段填 `base_url` / `model`（OpenAI 兼容）
- `~/.config/nea/env` 写 `NEA_CLOUD_KEY=...`（chmod 600，不进 git）
- 用法：`nea -m cloud "..."` 强制云；`nea -m local` 强制本地
- 默认 auto：短对话走本地；prompt 超过 `auto.cloud_when_chars_over`（默认 1200 字）直接走云；本地不可用时降级云
- 本地与云端用量都写 `usage.jsonl`；`nea stats` 看本月/今日（在 `agent.json` 配 `cloud_price_in_per_1m`/`cloud_price_out_per_1m` 可显示估算费用）

## P2 小工具

- `nea stats [--month YYYY-MM]`：本月 local/cloud 次数与 tokens、预算占比、今日统计
- `ai-models list` / `ai-models use <文件名.gguf>`：列出/切换本地模型（改 nead.json 并重启 nead）
- `profile.md` 已精简（约 60 token），减少冷启动前缀重算

## P3 · 受控命令与角色

- `run_cmd`（agent 工具）：argv 数组执行、**无 shell**、只读白名单（默认 `systemctl --user status <unit>` / `--failed` / `free -h` / `df -h` / `uname -a` / `ip addr` / `ss -tlnp` / `ps aux` / `git status|log|diff`）；可在 `~/.config/nea/agent.json` 用 `cmd_allow` 覆盖（支持尾部 `*` 通配）；20s 超时、输出截断
- 角色（矩阵第一步）：`nea -r reviewer "..."`（一次问答）、`nea do -r reviewer "任务"`（agent）、`nea chat -r router`（会话）
  - 角色定义在 `nead.json` 的 `roles`：`system_suffix`（追加系统提示）、`route`（local/cloud/auto）、`max_tokens`
  - 内置示例：`reviewer`（复核者，走云）、`router`（分类器，走本地只输出标签）

## RAG（P3）

- embedding：`nea-embed.service`（llama-server `--embedding --pooling cls`，`127.0.0.1:18090`，模型 `bge-small-zh-v1.5-q8_0.gguf` 26MB）
- `nea rag index [dir...]`：默认索引 `~/devops` + `~/Projects/ai-arch/docs` 的 .md/.txt（可在 `~/.config/nea/rag.json` 配 `dirs`），分块 420 字/重叠 60，存 `~/.local/share/nea/rag/index.jsonl`
- `nea rag status`：查看索引块数/文件数/维度
- `nea rag "问题"`：检索 top-3 片段 → 拼 prompt → 回答（短走本地、长自动走云）；资料不足会直说

## 矩阵任务队列（P3）

- `nea queue add [-m route | -r 角色] "任务"`：入队（存 `~/.local/share/nea/queue/queue.jsonl`）
- `nea queue list`：查看状态（pending/running/done/failed + 结果文件）
- `nea queue run [--allow-write]`：一次性处理所有 pending（= `nea worker --once`）
- `nea worker [--interval 30] [--allow-write]`：常驻轮询队列；夜批可用 `nohup nea worker &` 或 systemd timer
- 后台/非交互模式下写操作默认被拒（安全）；要放行加 `--allow-write`
- 结果落 `~/.local/share/nea/queue/results/<id>.md`；`worker.lock` 防并发；每步仍写 `agent-log.jsonl`

## 诊断与打磨（P4）

- `nea doctor`：一键体检（二进制/配置/模型/云 env/网关/embed/RAG/写入白名单），异常项带 `→` 修复提示
- 网关/云端错误会翻译成人话：连不上 nead → `systemctl --user start nead`；`local unavailable` → 看 `llama-server.log` 或 `nea -m cloud`；`budget exceeded` → 调 `budget.monthly_cloud_token_limit`
- `nead` 云上游 `ResponseHeaderTimeout=90s` 防挂死；`healthz` 增加 `cloud_base_set` / `cloud_key_set` 便于排查

## 评测循环（`nea eval`）

- `nea eval`：跑 12 条回归用例（工具选择×5、失败自纠×1、写操作×2、自动路由×2、RAG×2），逐条 ✓/✗ 带耗时，结果追加 `~/.local/share/nea/eval-log.jsonl`
- `nea eval --list` 看用例清单；`nea eval --only 07` 单跑某条
- 用例内置在 `cmd/nea/eval.go`（改断言/加用例直接改代码重编译）；agent 类用例强制 `Route=local` 评的就是本地模型
- 用法定例：改 prompt/参数/换模型后跑一遍 `nea eval`，对比通过率

## 已知坑（这台机器）

- **Vulkan `device lost` 与 ubatch 几何相关**（Intel UHD JSL，2026-12-29 实测）：
  - 老驱动（vulkan-intel 26.2.7）：分块 prefill 挂 → 当时用 `-ub 2048` 整块过（pp≈14 t/s）
  - 新驱动（26.3.3，全量升级后）：`-ub 512/2048` 在 prompt ≥~1100 token 必挂；**`-ub 1024` 稳定且快**（warm prefill 44~88 t/s，1812 token 都过）→ 现行配置 `-c 2048 -ub 1024 -b 2048`
  - 驱动升级后首次跑 `llama-bench --no-warmup` 会因 shader 缓存重建虚低，带 warmup 复测为准
- `nead` 收到上游 `Compute error` 时会自动 hard-kill llama-server 并重试一次（自愈）。
- 显存与内存共享（UMA），推理时别开大内存程序。
- **别做 partial upgrade**：`pacman -S <几个包>` 会把 `vulkan-intel` 等升成缺依赖（曾缺 `libdisplay-info.so.4`）→ Vulkan 加载失败、推理**静默退回 CPU**（pp 14→4.9 t/s，全线变慢还以为是过热）。装依赖一律 `pacman -Syu`；自检：`vulkaninfo --summary | grep deviceName` 应见 Intel UHD，`llama-bench --list-devices` 应见 Vulkan0。

## 安全边界

- 网关和 llama-server 都只监听 127.0.0.1
- 云端 key 只经环境变量进进程，不落日志
- 预算熔断：`monthly_cloud_token_limit` 超了直接 429
- 本机的 sshd 已密钥登录、禁止密码
