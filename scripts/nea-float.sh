#!/usr/bin/env bash
# nea 本地浮窗：改用 konsole(Qt)，fcitx5 中文输入稳定（kitty 的 Wayland/X11 IME 路径在本机不可靠）
export QT_IM_MODULE=fcitx
export GTK_IM_MODULE=fcitx
export XMODIFIERS=@im=fcitx
exec konsole -e bash -c 'printf "\033]0;nea·本地\007"; exec "$HOME/.local/bin/nea" chat'
