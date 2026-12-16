# SPDX-License-Identifier: GPL-3.0-or-later
"""M11 sender logic inside HexChat (a Python plugin in the config's addons dir).

Connects with /server, joins CHANNEL, waits until TARGET is in CHANNEL, then
runs HexChat's own /DCC SEND (MODE=active) or /DCC PSEND (MODE=passive). DCC
RESUME is left to HexChat's DCC code. "resend" from TARGET re-runs the send;
"quit" from TARGET or TIMEOUT_S ends the session with /QUIT and /KILLALL.
(/SERVER needs -insecure: HexChat 2.16 defaults to TLS.)
Events go to /out/events.log, incoming raw IRC lines to /out/hexchat-raw-in.log,
the final state to /out/status.txt.
"""
import os
import time

import hexchat

__module_name__ = "m11_sender"
__module_version__ = "1.0"
__module_description__ = "M11 DCC sender"

E = {k: os.environ[k] for k in ("IRC_HOST", "IRC_PORT", "NICK", "CHANNEL", "TARGET", "FILE",
                                "MODE", "DCC_IP", "DCC_PORTS", "TIMEOUT_S")}
S = dict(connected=False, joined=False, join_at=0.0, offers=0, done=False, t0=time.time())
DCC_EVENTS = ["DCC SEND Offer", "DCC SEND Connect", "DCC SEND Complete", "DCC SEND Failed",
              "DCC SEND Abort", "DCC RESUME Request", "DCC Stall", "DCC Timeout", "DCC Malformed",
              "DCC Conection Failed", "DCC Connection Failed", "DCC Generic Offer", "DCC Offer",
              "DCC Abort", "DCC Failed"]


def event(kind, detail=""):
    with open("/out/events.log", "a") as f:
        f.write(f"{time.time():.3f} {kind} {detail}".rstrip() + "\n")


def dcc_snapshot():
    out = []
    for d in hexchat.get_list("dcc") or []:
        size = d.size + (d.sizehigh << 32)
        pos = d.pos + (d.poshigh << 32)
        resume = d.resume + (d.resumehigh << 32)
        out.append(f"[type={d.type} status={d.status} nick={d.nick} file={d.file} port={d.port} "
                   f"size={size} pos={pos} resume={resume} cps={d.cps}]")
    return " ".join(out)


def finish(result, reason):
    if S["done"]:
        return
    S["done"] = True
    event("finish", f"{result} {reason} dcc={dcc_snapshot()}")
    with open("/out/status.txt", "w") as f:
        f.write(f"{result} {reason}\n")
    hexchat.command(f"quit m11 {reason}")
    # Run /KILLALL from HexChat's own /TIMER, not from inside a plugin callback.
    hexchat.command("timer 2 killall")


def channel_ctx():
    return hexchat.find_context(channel=E["CHANNEL"])


def in_channel(nick):
    ctx = channel_ctx()
    if ctx is None:
        return False
    return any(u.nick.lower() == nick.lower() for u in (ctx.get_list("users") or []))


def offer(why):
    S["offers"] += 1
    verb = "psend" if E["MODE"] == "passive" else "send"
    cmd = f"dcc {verb} {E['TARGET']} {E['FILE']}"
    event("offer", f"{why} /{cmd}")
    (channel_ctx() or hexchat.get_context()).command(cmd)


def tick(_):
    if S["done"]:
        return False
    age = time.time() - S["t0"]
    if not S["connected"]:
        if age > 60:
            finish("error", "no IRC connection within 60 s")
    elif not S["joined"]:
        if in_channel(E["NICK"]):
            S["joined"] = True
            event("joined", E["CHANNEL"])
        elif age > 90:
            finish("error", f"could not join {E['CHANNEL']}")
        elif time.time() - S["join_at"] > 10:
            S["join_at"] = time.time()
            hexchat.command(f"join {E['CHANNEL']}")
    elif S["offers"] == 0 and in_channel(E["TARGET"]):
        event("target_present", E["TARGET"])
        offer("target present")
    return True


def on_raw(word, word_eol, _):
    with open("/out/hexchat-raw-in.log", "a") as f:
        f.write(f"{time.time():.3f} {word_eol[0]}\n")
    return hexchat.EAT_NONE


def on_welcome(word, word_eol, _):
    if not S["connected"]:
        S["connected"] = True
        event("connected", f"{E['IRC_HOST']}/{E['IRC_PORT']}")
    return hexchat.EAT_NONE


def on_privmsg(word, word_eol, _):
    nick = word[0].lstrip(":").split("!", 1)[0]
    if nick.lower() != E["TARGET"].lower() or word[2].lower() != E["NICK"].lower():
        return hexchat.EAT_NONE
    text = word_eol[3].lstrip(":").strip()
    if text == "resend":
        offer("resend requested")
    elif text == "quit":
        finish("ok", "quit requested")
    return hexchat.EAT_NONE


def on_disconnect(word, word_eol, _):
    if not S["done"]:
        finish("error", "IRC connection lost")
    return hexchat.EAT_NONE


def on_dcc_event(word, word_eol, name):
    event(name, " | ".join(word) + f" dcc={dcc_snapshot()}")
    return hexchat.EAT_NONE


def on_timeout(_):
    finish("ok", "timeout")
    return False


event("start", " ".join(f"{k}={v}" for k, v in E.items()))
settings = {k: hexchat.get_prefs(k) for k in ("dcc_ip", "dcc_ip_from_server", "dcc_port_first",
                                              "dcc_port_last", "dcc_fast_send", "dcc_blocksize",
                                              "dcc_send_fillspaces", "dcc_timeout",
                                              "dcc_stall_timeout")}
event("settings", " ".join(f"{k}={v}" for k, v in settings.items()))
hexchat.hook_server("RAW LINE", on_raw)
hexchat.hook_server("001", on_welcome)
hexchat.hook_server("PRIVMSG", on_privmsg)
hexchat.hook_print("Disconnected", on_disconnect)
for name in DCC_EVENTS:
    hexchat.hook_print(name, on_dcc_event, name)
hexchat.hook_timer(1000, tick)
hexchat.hook_timer(int(E["TIMEOUT_S"]) * 1000, on_timeout)
# HexChat 2.16's /server uses TLS unless told otherwise; the M11 ircd is plain text.
hexchat.command(f"server -insecure {E['IRC_HOST']} {E['IRC_PORT']}")
