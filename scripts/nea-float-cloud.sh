#!/usr/bin/env bash
# nea 云端浮窗：供 KDE 全局快捷键调用（与本地浮窗 nea-float 并存）
# 强制 X11(XWayland) + XIM 保证 fcitx5 中文输入；chat 走云端（1~2 秒）。
export GTK_IM_MODULE=fcitx
export QT_IM_MODULE=fcitx
export XMODIFIERS=@im=fcitx
exec kitty --override linux_display_server=x11 --class nea-float-cloud --title "nea·云" -e "$HOME/.local/bin/nea" chat -m cloud
