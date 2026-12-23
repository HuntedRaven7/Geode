# Debian live root autostart for the debknife TUI ISO
export PS1='debknife-live# '
if [ "$(tty)" = "/dev/tty1" ] && command -v debknife >/dev/null 2>&1; then
  clear
  exec debknife
fi
