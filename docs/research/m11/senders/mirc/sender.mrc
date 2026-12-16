; SPDX-License-Identifier: GPL-3.0-or-later
; M11 Tier 1 sender: mIRC script that implements the sender contract.
;
; Loaded at startup through [rfiles] in mirc.ini. entry.py writes the
; settings to sender.ini ([cfg] section) before mIRC starts. Everything here
; is plain mIRC scripting: no DLLs, no COM, no screen reading. Event lines go
; to events.log ($ctime and $ticks, then the event), which entry.py copies to
; /out together with mIRC's own debug log (raw IRC lines) and window logs.
;
; Results from this script are "mIRC under Wine", not Windows.

alias -l m11cfg return $readini(sender.ini, n, cfg, $1)
alias -l m11ev write events.log $ctime $ticks $1-

; One offer to the target. mIRC handles DCC RESUME and ACCEPT natively; the
; script only starts sends and records what happens.
alias -l m11offer {
  if ($m11cfg(dccip) != $null) localinfo m11-sender $m11cfg(dccip)
  inc -e %m11.offers
  m11ev offer %m11.offers target $m11cfg(target) file $m11cfg(file) passive $passivedcc ip $ip
  dcc send -n $m11cfg(target) $qt($m11cfg(file))
}

; Ends the run. reason goes to result.txt; entry.py maps it to an exit code.
alias -l m11finish {
  if (%m11.finished) return
  set -e %m11.finished 1
  m11progress
  m11ev finish $1-
  write -c result.txt $1-
  .timerm11timeout off
  .timerm11connect off
  .timerm11progress off
  if ($status == connected) quit m11 sender done
  .timerm11exit -o 1 2 exit -n
}

; Progress of every DCC send window, every few seconds and at the end.
alias -l m11progress {
  var %i = 1
  while (%i <= $send(0)) {
    m11ev progress $send(%i) $send(%i).file status $send(%i).status size $send(%i).size sent $send(%i).sent lra $send(%i).lra resume $send(%i).resume secs $send(%i).secs cps $send(%i).cps done $send(%i).done ip $send(%i).ip
    inc %i
  }
}

on *:START:{
  write -c version.txt $version
  m11ev start version $version beta $beta mircdir $mircdir
  if ($m11cfg(mode) == passive) dcc passive on
  else dcc passive off
  m11ev passive $passivedcc mode $m11cfg(mode)
  if ($m11cfg(mode) == passive) && ($passivedcc != $true) {
    write -c unsupported.txt passive DCC could not be enabled with /dcc passive on
    m11finish unsupported
    return
  }
  if ($m11cfg(packetsize) != $null) dcc packetsize $m11cfg(packetsize)
  if ($m11cfg(dccip) != $null) localinfo m11-sender $m11cfg(dccip)
  debug -t debug.log
  .timerm11timeout -o 1 $m11cfg(timeout) m11finish timeout
  .timerm11connect -o 1 $m11cfg(connect_timeout) m11finish connect-failed
  .timerm11progress -o 0 5 m11progress
  server $m11cfg(ircflags) $m11cfg(host) $m11cfg(port)
}

on *:CONNECT:{
  .timerm11connect off
  m11ev connected $server $serverip me $me ip $ip
  if ($m11cfg(dccip) != $null) localinfo m11-sender $m11cfg(dccip)
  m11ev localinfo host $host ip $ip
  join $m11cfg(channel)
}

on *:DISCONNECT:{
  m11ev disconnected
  if (!%m11.finished) m11finish irc-disconnected
}

; End of NAMES for our channel: offer if the target is already there.
raw 366:*:{
  if ($2 == $m11cfg(channel)) && ($m11cfg(target) ison $2) && (!%m11.offers) {
    m11ev target-present $m11cfg(target)
    m11offer
  }
}

on *:JOIN:*:{
  if ($chan != $m11cfg(channel)) return
  if ($nick == $me) m11ev joined $chan
  elseif ($nick == $m11cfg(target)) && (!%m11.offers) {
    m11ev target-joined $nick
    m11offer
  }
}

on *:TEXT:resend:?:{
  if ($nick != $m11cfg(target)) return
  m11ev resend-request
  m11offer
}

on *:TEXT:quit:?:{
  if ($nick != $m11cfg(target)) return
  m11ev quit-request
  m11finish quit
}

; Record every DCC CTCP from the target (RESUME, passive replies). No /halt,
; so mIRC still handles them natively.
ctcp *:DCC *:?:{
  if ($nick == $m11cfg(target)) m11ev ctcp-in $1-
}

on *:FILESENT:*:{
  m11ev filesent $nick $filename size $send(-1).size sent $send(-1).sent lra $send(-1).lra resume $send(-1).resume secs $send(-1).secs done $send(-1).done
}

on *:SENDFAIL:*:{
  m11ev sendfail $nick $filename size $send(-1).size sent $send(-1).sent lra $send(-1).lra resume $send(-1).resume secs $send(-1).secs done $send(-1).done
}
