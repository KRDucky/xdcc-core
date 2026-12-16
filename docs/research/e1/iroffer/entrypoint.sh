#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
# Writes the E1 bot config and runs iroffer in the foreground.
# MIRC_DCC64=1 adds the mirc_dcc64 option. Logs go to /logs (a bind mount).
set -eu
IRCD_HOST=${IRCD_HOST:-xdcc-e1-ircd}
cfg=/tmp/e1.config
{
  echo "pidfile /tmp/e1.pid"
  echo "logfile /logs/bot.log"
  echo "statefile /tmp/e1.state"
  echo "xdcclistfile /tmp/e1.txt"
  echo "network local"
  echo "server $IRCD_HOST 6667"
  echo "channel #e1 -noannounce"
  echo "user_nick e1bot"
  echo "user_realname E1 research bot"
  echo "user_modes +i"
  echo "loginname e1bot"
  echo "downloadhost *!*@*"
  echo "slotsmax 4"
  echo "maxtransfersperperson 1"
  echo "queuesize 10"
  echo "nomd5sum"
  echo "nocrc32"
  echo "autoadd_dir /data"
  echo "autoadd_time 1"
  echo "autoadd_delay 0"
  echo "debug ${BOT_DEBUG:-0}"
  if [ "${MIRC_DCC64:-0}" = "1" ]; then echo "mirc_dcc64"; fi
} > "$cfg"
cp "$cfg" /logs/bot.config
exec /usr/local/bin/iroffer -n -s "$cfg"
