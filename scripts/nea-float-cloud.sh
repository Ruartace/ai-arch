#!/usr/bin/env bash
# nea 云端浮窗：konsole(Qt) + fcitx5 中文输入；chat 走云端（1~2 秒）
export QT_IM_MODULE=fcitx
export GTK_IM_MODULE=fcitx
export XMODIFIERS=@im=fcitx
exec konsole -e bash -c 'printf "\033]0;nea·云\007"; exec "$HOME/.local/bin/nea" chat -m cloud'
