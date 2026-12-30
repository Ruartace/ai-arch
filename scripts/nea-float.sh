#!/usr/bin/env bash
# nea 浮窗：供 KDE 全局快捷键调用（配合 KDE 窗口规则做居中/置顶）
# 强制 X11(XWayland) 后端 + XIM：本机 fcitx5 的 Wayland text-input 未接通，
# 走 XIM(XMODIFIERS=@im=fcitx) 才能保证中文输入可用。
export GTK_IM_MODULE=fcitx
export QT_IM_MODULE=fcitx
export XMODIFIERS=@im=fcitx
exec kitty --override linux_display_server=x11 --class nea-float --title "nea·本地" -e "$HOME/.local/bin/nea" chat
