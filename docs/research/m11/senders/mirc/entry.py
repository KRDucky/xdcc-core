# SPDX-License-Identifier: GPL-3.0-or-later
"""Entry point of the M11 mIRC sender image (mIRC under Wine, evaluation copy).

Research artifact, not production code, not part of the Go module. Python 3
standard library only; run with `python3 -I`.

It validates the sender contract's environment, writes mIRC's settings
(mirc.ini from the template, sender.ini for the script), starts Xvfb and
mIRC under Wine, dismisses mIRC's evaluation dialog by pressing its own OK
button with the keyboard (the only GUI action; see README), waits for the script to finish,
copies the logs to /out and maps the script's result to an exit code:

  0  quit requested by the target, or TIMEOUT_S reached
  2  the container's own failure (bad environment, IRC unreachable, mIRC
     crashed or hung, evaluation dialog not dismissed)
  3  MODE=passive but mIRC could not enable passive DCC (/out/unsupported.txt)
  4  outside the evaluation window (see README, licensing)
"""
import datetime
import ipaddress
import os
import re
import shutil
import signal
import subprocess
import sys
import time

HOME = "/home/mirc"
RUN = HOME + "/run"
OUT = "/out"
APP = "/opt/mirc-sender"
MIRC_EXE = r"C:\mIRC\mirc.exe"
DISPLAY = ":99"

# mIRC [options] list entries changed by this image, as (line, index): value.
# Found by changing one setting at a time and diffing mirc.ini (README).
OPT_DCC_PORT_FIRST = ("n4", 12)
OPT_DCC_PORT_LAST = ("n4", 25)


def log(msg):
    line = f"[entry {time.strftime('%H:%M:%S')}] {msg}"
    print(line, flush=True)
    with open(os.path.join(OUT, "entry.log"), "a") as f:
        f.write(line + "\n")


def fail(code, msg):
    log(f"exit {code}: {msg}")
    sys.exit(code)


def env(name, default=None, required=True):
    v = os.environ.get(name, default)
    if required and (v is None or v == ""):
        fail(2, f"missing environment variable {name}")
    return v


def wine_path(p):
    return "Z:" + p.replace("/", "\\")


def check_env():
    c = {}
    c["host"] = env("IRC_HOST")
    c["port"] = env("IRC_PORT", "6667")
    c["nick"] = env("NICK")
    c["channel"] = env("CHANNEL")
    c["target"] = env("TARGET")
    c["file"] = env("FILE")
    c["mode"] = env("MODE", "active")
    c["dccip"] = env("DCC_IP", "", required=False)
    c["ports"] = env("DCC_PORTS", "", required=False)
    c["timeout"] = env("TIMEOUT_S", "600")
    # Optional, not part of the contract: mIRC's DCC packet size (/dcc
    # packetsize). Unset keeps mIRC's default.
    c["packetsize"] = env("MIRC_PACKETSIZE", "", required=False)
    if c["packetsize"] and not c["packetsize"].isdigit():
        fail(2, "MIRC_PACKETSIZE must be a number")
    for k in ("port", "timeout"):
        if not c[k].isdigit() or int(c[k]) <= 0:
            fail(2, f"{k} must be a positive integer")
    if c["mode"] not in ("active", "passive"):
        fail(2, "MODE must be active or passive")
    for k in ("nick", "channel", "target"):
        if not re.fullmatch(r"[^\s,\x00-\x1f]{1,50}", c[k]):
            fail(2, f"bad {k}")
    path = os.path.realpath(c["file"])
    if not path.startswith("/data/") or not os.path.isfile(path):
        fail(2, "FILE must be an existing file under /data")
    c["file_unix"] = path
    c["file"] = wine_path(path)
    if c["dccip"]:
        try:
            c["dccip"] = str(ipaddress.ip_address(c["dccip"]))
        except ValueError:
            fail(2, "DCC_IP must be an IP address")
    c["port_first"] = c["port_last"] = None
    if c["ports"]:
        m = re.fullmatch(r"(\d+)-(\d+)", c["ports"])
        if not m or not (1024 <= int(m[1]) <= int(m[2]) <= 65535):
            fail(2, "DCC_PORTS must look like 40000-40100")
        c["port_first"], c["port_last"] = int(m[1]), int(m[2])
    return c


def check_evaluation_window():
    """Refuses to run once the 30-day evaluation since EVAL_START has passed.
    mIRC itself keeps counting; this guard keeps the image inside the terms
    regardless of what mIRC's own counter shows in a fresh container."""
    start = os.environ.get("MIRC_EVAL_START", "")
    try:
        d0 = datetime.date.fromisoformat(start)
    except ValueError:
        fail(4, "MIRC_EVAL_START is not set in the image; see README, licensing")
    today = datetime.date.today()
    if today > d0 + datetime.timedelta(days=30):
        fail(4, f"evaluation window {d0}..{d0 + datetime.timedelta(days=30)} has passed; "
                "mIRC must be registered (owner decision) before further use")
    return d0


def write_ini(c):
    """Writes mirc.ini from the template, changing only the listed keys."""
    with open(os.path.join(APP, "mirc.ini")) as f:
        lines = f.read().splitlines()
    section = None
    out = []
    for line in lines:
        s = line.strip()
        if s.startswith("[") and s.endswith("]"):
            section = s[1:-1].lower()
        elif section == "mirc" and "=" in s:
            k = s.split("=", 1)[0]
            if k == "nick":
                line = "nick=" + c["nick"]
            elif k == "anick":
                line = "anick=" + c["nick"] + "_"
        elif section == "options" and "=" in s and c["port_first"]:
            k, v = s.split("=", 1)
            vals = v.split(",")
            for (key, idx), val in ((OPT_DCC_PORT_FIRST, c["port_first"]),
                                    (OPT_DCC_PORT_LAST, c["port_last"])):
                if k == key:
                    vals[idx] = str(val)
            line = k + "=" + ",".join(vals)
        out.append(line)
    os.makedirs(RUN, exist_ok=True)
    with open(os.path.join(RUN, "mirc.ini"), "w") as f:
        f.write("\r\n".join(out) + "\r\n")
    ircflags = "-6" if ":" in c["host"] or os.environ.get("IRC_IPV6") == "1" else ""
    cfg = dict(host=c["host"], port=c["port"], channel=c["channel"], target=c["target"],
               file=c["file"], mode=c["mode"], dccip=c["dccip"], timeout=c["timeout"],
               connect_timeout="60", ircflags=ircflags, packetsize=c["packetsize"])
    with open(os.path.join(RUN, "sender.ini"), "w") as f:
        f.write("[cfg]\r\n" + "".join(f"{k}={v}\r\n" for k, v in cfg.items()))
    shutil.copy(os.path.join(APP, "sender.mrc"), os.path.join(RUN, "sender.mrc"))
    # Replace mIRC's default server list (public networks) with the test
    # server only, so nothing in this run can name a public network.
    with open(os.path.join(RUN, "servers.ini"), "w") as f:
        f.write(f"[servers]\r\nn0=m11:test ircdSERVER:{c['host']}:{c['port']}GROUP:m11\r\n")


def x(cmd, check=False):
    return subprocess.run(cmd, capture_output=True, text=True, check=check,
                          env=dict(os.environ, DISPLAY=DISPLAY))


def find_window(title):
    r = x(["xdotool", "search", "--name", f"^{re.escape(title)}$"])
    ids = r.stdout.split()
    return ids[0] if ids else None


def mapped(wid):
    r = x(["xwininfo", "-id", wid])
    return "IsViewable" in r.stdout


def started():
    p = os.path.join(RUN, "events.log")
    return os.path.exists(p) and " start " in open(p, errors="replace").read()


def dismiss_evaluation_dialog(proc):
    """mIRC shows its "About mIRC" dialog at every start while unregistered,
    and runs no script, not even on START, until it is closed. No scripting
    route reaches it, so this is the image's only GUI action: the pointer is
    put on the dialog (Xvfb has no window manager, so keyboard focus follows
    the pointer), then Tab moves the dialog's focus from its Register button
    to its OK button and Space presses OK, as a user would. Nothing is read
    from the screen; success is the script's start line in events.log. A
    screenshot of the dialog goes to /out as evidence."""
    deadline = time.monotonic() + 90
    tries = 0
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            fail(2, "mIRC exited before its evaluation dialog was dismissed")
        if started():
            return
        wid = find_window("About mIRC")
        if wid and mapped(wid) and tries < 2:
            tries += 1
            time.sleep(1.5)
            if tries == 1:
                x(["sh", "-c", f"xwd -silent -id {wid} > {OUT}/evaluation-dialog.xwd"])
            g = dict(kv.split("=") for kv in x(["xdotool", "getwindowgeometry", "--shell", wid]).stdout.split())
            px, py = int(g["X"]) + int(g["WIDTH"]) // 2, int(g["Y"]) + 20
            log(f"evaluation dialog {wid} at {g['X']},{g['Y']} {g['WIDTH']}x{g['HEIGHT']}; "
                f"pointer to {px},{py}, keys Tab Space (try {tries})")
            x(["xdotool", "mousemove", str(px), str(py)])
            time.sleep(0.3)
            x(["xdotool", "key", "Tab"])
            time.sleep(0.3)
            x(["xdotool", "key", "space"])
            for _ in range(20):
                time.sleep(0.5)
                if started():
                    log("evaluation dialog closed; script started")
                    return
        time.sleep(0.5)
    if wid := find_window("About mIRC"):
        x(["sh", "-c", f"xwd -silent -id {wid} > {OUT}/evaluation-dialog-stuck.xwd"])
    fail(2, "evaluation dialog not dismissed or script did not start")


def collect():
    for name in ("events.log", "debug.log", "result.txt", "mirc.ini", "sender.ini"):
        p = os.path.join(RUN, name)
        if os.path.exists(p):
            shutil.copy(p, os.path.join(OUT, "mirc-" + name if name in ("mirc.ini",) else name))
    logs = os.path.join(RUN, "logs")
    if os.path.isdir(logs):
        shutil.copytree(logs, os.path.join(OUT, "mirc-logs"), dirs_exist_ok=True)
    if os.path.exists(os.path.join(RUN, "unsupported.txt")):
        shutil.copy(os.path.join(RUN, "unsupported.txt"), os.path.join(OUT, "unsupported.txt"))


def write_version():
    v = "unknown"
    p = os.path.join(RUN, "version.txt")
    if os.path.exists(p):
        v = open(p, errors="replace").read().strip()
    wine = subprocess.run(["wine", "--version"], capture_output=True, text=True).stdout.strip()
    with open(os.path.join(OUT, "version.txt"), "w") as f:
        f.write(f"mIRC {v} under Wine ({wine}), evaluation copy, not Windows\n")


def main():
    # Files in /out must stay removable by the host user that mounted it,
    # whatever its uid; the container runs as uid 10003 (Wine's prefix owner).
    os.umask(0)
    os.makedirs(OUT, exist_ok=True)
    c = check_env()
    d0 = check_evaluation_window()
    log(f"mode={c['mode']} target={c['target']} file={c['file_unix']} dcc_ip={c['dccip'] or '-'} "
        f"ports={c['ports'] or 'default'} timeout={c['timeout']}s evaluation-start={d0}")
    write_ini(c)
    xvfb = subprocess.Popen(["Xvfb", DISPLAY, "-screen", "0", "1280x1024x24", "-nolisten", "tcp"],
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    time.sleep(1)
    wine_log = open(os.path.join(OUT, "wine.log"), "w")
    proc = subprocess.Popen(["wine", MIRC_EXE, "-r" + wine_path(RUN), "-noreg"],
                            stdout=wine_log, stderr=subprocess.STDOUT,
                            env=dict(os.environ, DISPLAY=DISPLAY))

    def on_signal(signum, _frame):
        log(f"signal {signum}; stopping mIRC")
        subprocess.run(["wineserver", "-k"])
        collect()
        write_version()
        sys.exit(2)

    signal.signal(signal.SIGTERM, on_signal)
    signal.signal(signal.SIGINT, on_signal)
    dismiss_evaluation_dialog(proc)
    limit = time.monotonic() + int(c["timeout"]) + 90
    while proc.poll() is None and time.monotonic() < limit:
        time.sleep(1)
    hung = proc.poll() is None
    if hung:
        log("mIRC did not exit in time; killing wineserver")
        subprocess.run(["wineserver", "-k"])
    else:
        subprocess.run(["wineserver", "-w"], timeout=30)
    xvfb.terminate()
    collect()
    write_version()
    p = os.path.join(RUN, "result.txt")
    result = open(p, errors="replace").read().strip() if os.path.exists(p) else "none"
    log(f"script result: {result}")
    if hung:
        sys.exit(2)
    if result in ("quit", "timeout"):
        sys.exit(0)
    if result == "unsupported":
        sys.exit(3)
    sys.exit(2)


if __name__ == "__main__":
    main()
