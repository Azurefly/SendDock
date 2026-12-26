#!/bin/sh
# Per-user install only. No autostart or password is configured here.
set -eu
umask 077
cd "$(dirname "$0")"
target="$HOME/.local/bin"
apps="$HOME/.local/share/applications"
icons="$HOME/.local/share/icons/hicolor/scalable/apps"
mkdir -p "$target" "$apps" "$icons" "$HOME/.config/systemd/user"
install -m 0755 senddock "$target/senddock"
install -m 0644 mark.svg "$icons/senddock.svg"
install -m 0644 senddock-agent.service "$HOME/.config/systemd/user/senddock-agent.service"
case "$HOME" in
  *\"*|*%*|*\\*|*\$*|*\`*) printf 'CLI installed. Skipping desktop entry for this path.\n'; exit 0 ;;
esac
cat > "$apps/senddock.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=SendDock
Comment=Private file transfers
Icon=senddock
Exec="$target/senddock" desk -- %F
Terminal=false
Categories=Network;FileTransfer;
EOF
chmod 0644 "$apps/senddock.desktop"
printf 'SendDock installed at %s/senddock\n' "$target"
