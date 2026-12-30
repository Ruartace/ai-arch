#!/usr/bin/env bash
# ai-arch bootstrap：把一台 Arch 变成 nea 助手（幂等；需要交互输入 sudo 密码）
set -euo pipefail

say() { printf '\n== %s ==\n' "$*"; }

say "1/6 pacman 依赖（整机升级，勿用 -S 造成 partial upgrade）"
sudo pacman -Syu --needed --noconfirm base-devel cmake ninja git go python \
  vulkan-headers vulkan-icd-loader vulkan-tools shaderc vulkan-intel aria2

say "2/6 llama.cpp（Vulkan + 本机指令集）"
if [ ! -x "$HOME/.local/bin/llama-server" ]; then
  mkdir -p "$HOME/.local/share/ai"
  [ -d "$HOME/.local/share/ai/llama.cpp" ] || \
    git clone --depth 1 https://github.com/ggml-org/llama.cpp.git "$HOME/.local/share/ai/llama.cpp"
  cd "$HOME/.local/share/ai/llama.cpp"
  cmake -B build -G Ninja -DCMAKE_BUILD_TYPE=Release \
    -DGGML_VULKAN=ON -DGGML_NATIVE=ON -DLLAMA_CURL=OFF \
    -DCMAKE_INSTALL_PREFIX="$HOME/.local"
  ninja -C build -j"$(nproc)"
  ninja -C build install
fi
if [ -d "$HOME/.local/lib" ] && [ ! -f /etc/ld.so.conf.d/local-lib.conf ]; then
  echo "$HOME/.local/lib" | sudo tee /etc/ld.so.conf.d/local-lib.conf >/dev/null
  sudo ldconfig
fi

say "3/6 编译 nea / nead（附脚本）"
REPO="$(cd "$(dirname "$0")/.." && pwd)"
mkdir -p "$HOME/.local/bin"
(cd "$REPO" && go build -o "$HOME/.local/bin/nead" ./cmd/nead && go build -o "$HOME/.local/bin/nea" ./cmd/nea)
install -m 755 "$REPO/scripts/ai-models.sh" "$HOME/.local/bin/ai-models"
install -m 755 "$REPO/scripts/nea-float.sh" "$HOME/.local/bin/nea-float"
install -m 755 "$REPO/scripts/nea-float-cloud.sh" "$HOME/.local/bin/nea-float-cloud"

say "4/6 模型（Qwen3-1.7B Q4_K_M，约 1.1G）"
MODEL="$HOME/.local/share/ai/models/Qwen3-1.7B-Q4_K_M.gguf"
if [ ! -f "$MODEL" ]; then
  mkdir -p "$(dirname "$MODEL")"
  curl -L -C - -o "$MODEL" \
    "https://hf-mirror.com/unsloth/Qwen3-1.7B-GGUF/resolve/main/Qwen3-1.7B-Q4_K_M.gguf"
fi
EMBED_MODEL="$HOME/.local/share/ai/models/bge-small-zh-v1.5-q8_0.gguf"
if [ ! -f "$EMBED_MODEL" ]; then
  curl -L -C - -o "$EMBED_MODEL" \
    "https://hf-mirror.com/CompendiumLabs/bge-small-zh-v1.5-gguf/resolve/main/bge-small-zh-v1.5-q8_0.gguf"
fi

say "5/6 配置与数据目录"
mkdir -p "$HOME/.config/nea" "$HOME/.local/share/nea"
[ -f "$HOME/.config/nea/nead.json" ] || cp "$REPO/config/nead.json.example" "$HOME/.config/nea/nead.json"
[ -f "$HOME/.config/nea/profile.md" ] || cp "$REPO/config/profile.md" "$HOME/.config/nea/profile.md"
[ -f "$HOME/.config/nea/agent.json" ] || echo '{"write_roots": ["~/Projects"]}' > "$HOME/.config/nea/agent.json"
[ -f "$HOME/.local/share/nea/memory.md" ] || : > "$HOME/.local/share/nea/memory.md"
[ -f "$HOME/.config/nea/env" ] || { : > "$HOME/.config/nea/env"; chmod 600 "$HOME/.config/nea/env"; }
grep -q '.local/bin' "$HOME/.bashrc" 2>/dev/null || echo 'export PATH="$HOME/.local/bin:$PATH"' >> "$HOME/.bashrc"

say "6/6 systemd 用户服务"
mkdir -p "$HOME/.config/systemd/user"
cp "$REPO/config/nead.service" "$HOME/.config/systemd/user/nead.service"
cp "$REPO/config/nea-embed.service" "$HOME/.config/systemd/user/nea-embed.service"
export XDG_RUNTIME_DIR="/run/user/$(id -u)"
systemctl --user daemon-reload
systemctl --user enable --now nead
systemctl --user enable --now nea-embed
systemctl --user try-restart nead nea-embed || true
sleep 1
curl -sf http://127.0.0.1:8787/healthz >/dev/null && echo "healthz OK" || echo "healthz 未就绪（稍后 curl 127.0.0.1:8787/healthz 确认）"

say "完成。试试：nea \"你好\"（首次会冷启动本地模型；云路由另行在 ~/.config/nea/nead.json + env 配置）"
