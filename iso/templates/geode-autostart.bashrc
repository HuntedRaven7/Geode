# Debian live root autostart for the Geode TUI ISO
export PS1='geode-live# '
if [ "$(tty)" = "/dev/tty1" ] && command -v geode >/dev/null 2>&1; then
  clear
  exec geode
fi
