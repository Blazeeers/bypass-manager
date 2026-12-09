#!/usr/bin/env bash
# Переводит zapret в режим hostlist: десинкаются только домены из
# zapret-hosts-user.txt (Discord/YouTube), остальной трафик не трогается.
# Запуск: sudo bash ~/.local/share/omavpn/zapret-hostlist.sh
set -euo pipefail
_HERE="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=/dev/null
[ -f "$_HERE/zapret-env.sh" ] && . "$_HERE/zapret-env.sh"

# -h/--help — до проверки root и до любых изменений файлов.
case "${1:-}" in
  -h|--help)
    sed -n '2,4p' "$0" | sed 's/^# \{0,1\}//'
    exit 0 ;;
esac

if [ "$(id -u)" -ne 0 ]; then
  echo "Запусти через sudo: sudo bash $0"
  exit 1
fi

CFG="${ZAPRET_CONFIG:-/opt/zapret/config}"
LIST="${ZAPRET_ULIST:-/opt/zapret/ipset/zapret-hosts-user.txt}"

[ -f "$CFG" ] || { echo "Нет $CFG — zapret не установлен?"; exit 1; }

cp -a "$CFG" "$CFG.bak.hostlist.$(date +%Y%m%d-%H%M%S)"
sed -i -E 's/^#?\s*MODE_FILTER=.*/MODE_FILTER=hostlist/' "$CFG"
grep -q '^MODE_FILTER=' "$CFG" || echo 'MODE_FILTER=hostlist' >> "$CFG"

cat > "$LIST" <<'EOF'
discord.com
discord.gg
discordapp.com
discordapp.net
discord.co
discord.dev
discord.new
discord.media
discordmerch.com
discordstatus.com
discord-activities.com
discordactivities.com
discordpartygames.com
discordapp.io
discordcdn.com
youtube.com
youtu.be
ytimg.com
googlevideo.com
youtube-nocookie.com
youtubekids.com
youtubegaming.com
youtubeeducation.com
youtubemusic.com
ytstatic.com
youtube.googleapis.com
youtubei.googleapis.com
EOF
chmod 644 "$LIST"

echo "==> $(grep -E '^MODE_FILTER=' "$CFG")"
echo "==> hostlist: $(grep -c . "$LIST") доменов"
systemctl restart "$ZAPRET_SERVICE"
sleep 3
echo "==> status: $(systemctl is-active "$ZAPRET_SERVICE")"
pgrep -a "$NFQWS_BIN" | cut -c1-400
echo
