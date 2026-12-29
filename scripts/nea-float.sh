#!/usr/bin/env bash
# nea 浮窗：供 KDE 全局快捷键调用（配合 KDE 窗口规则做居中/置顶）
exec kitty --class nea-float --title nea -e "$HOME/.local/bin/nea" chat
