# SPDX-License-Identifier: GPL-3.0-or-later
"""M11 sender logic inside WeeChat (loaded by entry.py with /python load).

Connects, joins CHANNEL, waits until TARGET is in CHANNEL, then runs WeeChat's
own /dcc send. DCC RESUME is left to WeeChat's xfer plugin. "resend" from
TARGET re-runs /dcc send; "quit" from TARGET or TIMEOUT_S ends the session.
Events go to /out/events.log, the final state to /out/status.txt.
"""
import os
import time

import weechat

ENV = {k: os.environ[k] for k in ("IRC_HOST", "IRC_PORT", "NICK", "CHANNEL", "TARGET", "FILE",
                                  "MODE", "DCC_IP", "DCC_PORTS", "TIMEOUT_S")}
SRV = "m11"
S = dict(connected=False, joined=False, offers=0, done=False, t0=time.time())


def event(kind, detail=""):
    with open("/out/events.log", "a") as f:
        f.write(f"{time.time():.3f} {kind} {detail}".rstrip() + "\n")


def finish(result, reason):
    if S["done"]:
        return
    S["done"] = True
    event("finish", f"{result} {reason}")
    with open("/out/status.txt", "w") as f:
        f.write(f"{result} {reason}\n")
    weechat.command("", f"/quit -yes m11 {reason}")


def in_channel(nick):
    il = weechat.infolist_get("irc_nick", "", f"{SRV},{ENV['CHANNEL']},{nick}")
    found = False
    if il:
        found = bool(weechat.infolist_next(il))
        weechat.infolist_free(il)
    return found


def offer(why):
    buf = weechat.buffer_search("irc", f"server.{SRV}")
    S["offers"] += 1
    event("offer", f"{why} /dcc send {ENV['TARGET']} {ENV['FILE']}")
    weechat.command(buf, f"/dcc send {ENV['TARGET']} {ENV['FILE']}")


def tick(data, remaining):
    age = time.time() - S["t0"]
    if S["done"]:
        return weechat.WEECHAT_RC_OK
    if not S["connected"] and age > 60:
        finish("error", "no IRC connection within 60 s")
    elif S["connected"] and not S["joined"]:
        if in_channel(ENV["NICK"]):
            S["joined"] = True
            event("joined", ENV["CHANNEL"])
        elif age > 90:
            finish("error", f"could not join {ENV['CHANNEL']}")
    elif S["joined"] and S["offers"] == 0 and in_channel(ENV["TARGET"]):
        event("target_present", ENV["TARGET"])
        offer("target present")
    return weechat.WEECHAT_RC_OK


def on_timeout(data, remaining):
    finish("ok", "timeout")
    return weechat.WEECHAT_RC_OK


def on_connected(data, signal, sdata):
    if sdata == SRV:
        S["connected"] = True
        event("connected", f"{ENV['IRC_HOST']}/{ENV['IRC_PORT']}")
    return weechat.WEECHAT_RC_OK


def on_disconnected(data, signal, sdata):
    if sdata == SRV and not S["done"]:
        finish("error", "IRC connection lost")
    return weechat.WEECHAT_RC_OK


def on_privmsg(data, signal, sdata):
    m = weechat.info_get_hashtable("irc_message_parse", {"message": sdata})
    if m.get("nick", "").lower() != ENV["TARGET"].lower():
        return weechat.WEECHAT_RC_OK
    if m.get("channel", "").lower() != ENV["NICK"].lower():
        return weechat.WEECHAT_RC_OK
    text = m.get("text", "").strip()
    if text == "resend":
        offer("resend requested")
    elif text == "quit":
        finish("ok", "quit requested")
    return weechat.WEECHAT_RC_OK


def infolist_dump(il):
    out = {}
    fields = weechat.infolist_fields(il)
    for f in fields.split(","):
        if ":" not in f:
            continue
        t, name = f.split(":", 1)
        if t == "i":
            out[name] = weechat.infolist_integer(il, name)
        elif t == "s":
            out[name] = weechat.infolist_string(il, name)
    return out


def on_xfer(data, signal, sdata):
    keep = ("type_string", "protocol_string", "remote_nick", "filename", "size", "pos", "ack",
            "start_resume", "status_string", "remote_address_str", "local_address_str", "port",
            "token", "fast_send", "send_ack", "blocksize")
    detail = ""
    try:
        if sdata and weechat.infolist_next(sdata):
            d = infolist_dump(sdata)
            detail = " ".join(f"{k}={d[k]}" for k in keep if k in d)
            weechat.infolist_reset_item_cursor(sdata)
    except Exception as e:  # the infolist layout is an implementation detail
        detail = f"(unreadable: {e})"
    event(signal, detail)
    return weechat.WEECHAT_RC_OK


def shutdown():
    return weechat.WEECHAT_RC_OK


weechat.register("m11_sender", "xdcc-core M11", "1.0", "GPL3", "M11 DCC sender", "shutdown", "")
for c in [
    "/set logger.file.path /out/weechat-logs",
    "/set logger.file.flush_delay 0",
    "/set logger.level.core.weechat 9",
    f"/set xfer.network.own_ip {ENV['DCC_IP']}",
    f"/set xfer.network.port_range {ENV['DCC_PORTS']}",
] + ([f"/set xfer.network.fast_send {'on' if os.environ['M11_FAST_SEND'] == '1' else 'off'}"]
     if os.environ.get("M11_FAST_SEND") in ("0", "1") else []) + [
    f"/server add {SRV} {ENV['IRC_HOST']}/{ENV['IRC_PORT']} -notls",
    f"/set irc.server.{SRV}.nicks {ENV['NICK']}",
    f"/set irc.server.{SRV}.username {ENV['NICK']}",
    f"/set irc.server.{SRV}.autojoin {ENV['CHANNEL']}",
    f"/set irc.server.{SRV}.autoreconnect off",
]:
    weechat.command("", c)
event("start", " ".join(f"{k}={v}" for k, v in ENV.items()))
weechat.hook_signal("irc_server_connected", "on_connected", "")
weechat.hook_signal("irc_server_disconnected", "on_disconnected", "")
weechat.hook_signal(f"{SRV},irc_in2_privmsg", "on_privmsg", "")
weechat.hook_signal("xfer_*", "on_xfer", "")
weechat.hook_timer(1000, 0, 0, "tick", "")
weechat.hook_timer(int(ENV["TIMEOUT_S"]) * 1000, 0, 1, "on_timeout", "")
weechat.command("", f"/connect {SRV}")
