# SPDX-License-Identifier: GPL-3.0-or-later
"""M11 sender entry point for HexChat.

Research artifact, standard library only. Checks the sender contract's
environment, records the version, writes a minimal hexchat.conf (DCC address
and port range, no server-list dialog), starts Xvfb and HexChat with the M11
Python plugin (m11_sender.py) in its addons directory. The plugin does the IRC
and DCC work. The result maps to the contract's exit codes:

  0 quit by TARGET or TIMEOUT_S reached    1 client-level failure (see status.txt)
  2 bad environment                        3 not supported by this client (IPv6 DCC_IP)
  4 client crashed or hung past the backstop
"""
import ipaddress
import os
import re
import shutil
import subprocess
import sys
import time

OUT = "/out"
STATE = "/tmp/sender"


def fail_env(msg):
    write("status.txt", f"error bad environment: {msg}\n")
    print(f"m11: bad environment: {msg}", file=sys.stderr)
    sys.exit(2)


def write(name, text):
    with open(os.path.join(OUT, name), "w") as f:
        f.write(text)


def check_env():
    need = ["IRC_HOST", "IRC_PORT", "NICK", "CHANNEL", "TARGET", "FILE", "MODE", "DCC_IP",
            "DCC_PORTS", "TIMEOUT_S"]
    env = {k: os.environ.get(k, "") for k in need}
    missing = [k for k, v in env.items() if not v]
    if missing:
        fail_env("missing " + ", ".join(missing))
    if env["MODE"] not in ("active", "passive"):
        fail_env("MODE must be active or passive")
    if not re.fullmatch(r"\d+-\d+", env["DCC_PORTS"]):
        fail_env("DCC_PORTS must look like 40000-40100")
    try:
        ipaddress.ip_address(env["DCC_IP"])
        int(env["IRC_PORT"])
        int(env["TIMEOUT_S"])
    except ValueError as e:
        fail_env(str(e))
    if not os.path.isfile(env["FILE"]):
        fail_env(f"FILE {env['FILE']} is not a file")
    return env


def main():
    if not os.access(OUT, os.W_OK):
        print("m11: /out is not writable by this uid; run with --user matching its owner",
              file=sys.stderr)
        return 2
    ver = subprocess.run(["hexchat", "--version"], capture_output=True, text=True).stdout.strip()
    pkg = subprocess.run(["dpkg-query", "-W", "-f", "${Version}", "hexchat"],
                         capture_output=True, text=True).stdout.strip()
    write("version.txt", f"{ver} (Debian package hexchat {pkg})\n")
    env = check_env()
    if ipaddress.ip_address(env["DCC_IP"]).version == 6:
        # Observed in the M11 check: with an IPv6 dcc_ip HexChat silently offers the IRC
        # socket's IPv4 address instead. Refuse, so a v6 cell never passes over IPv4.
        write("unsupported.txt",
              "ipv6: HexChat 2.16 DCC is IPv4-only (the offer carries a 32-bit address). "
              "Given an IPv6 dcc_ip it falls back to the IRC connection's local IPv4 address.\n")
        write("status.txt", "unsupported ipv6\n")
        return 3
    cfg = os.path.join(STATE, "hexchat")
    os.makedirs(os.path.join(cfg, "addons"), exist_ok=True)
    shutil.copy("/opt/m11/m11_sender.py", os.path.join(cfg, "addons"))
    first, last = env["DCC_PORTS"].split("-")
    conf = {
        "gui_slist_skip": "1", "gui_join_dialog": "0", "gui_quit_dialog": "0", "gui_tray": "0",
        "gui_autoopen_send": "0", "gui_autoopen_recv": "0", "gui_autoopen_chat": "0",
        "irc_nick1": env["NICK"], "irc_nick2": env["NICK"] + "_", "irc_nick3": env["NICK"] + "__",
        "irc_user_name": env["NICK"], "irc_real_name": "M11 sender", "irc_logging": "1",
        "dcc_ip": env["DCC_IP"], "dcc_ip_from_server": "0",
        "dcc_port_first": first, "dcc_port_last": last,
    }
    if os.environ.get("M11_FAST_SEND") in ("0", "1"):
        conf["dcc_fast_send"] = os.environ["M11_FAST_SEND"]
    with open(os.path.join(cfg, "hexchat.conf"), "w") as f:
        f.write("version = 2.16.2\n" + "".join(f"{k} = {v}\n" for k, v in conf.items()))
    timeout = int(env["TIMEOUT_S"])
    xlog = open(os.path.join(OUT, "xvfb.log"), "w")
    xvfb = subprocess.Popen(["Xvfb", ":99", "-screen", "0", "1024x768x24", "-nolisten", "tcp"],
                            stdin=subprocess.DEVNULL, stdout=xlog, stderr=subprocess.STDOUT)
    time.sleep(1.5)
    cenv = dict(os.environ, DISPLAY=":99")
    with open(os.path.join(OUT, "hexchat-stdout.log"), "w") as log:
        proc = subprocess.Popen(["hexchat", "-a", "-d", cfg], stdin=subprocess.DEVNULL, stdout=log,
                                stderr=subprocess.STDOUT, env=cenv)
        code = None
        deadline = time.monotonic() + timeout + 120
        status_seen = None
        while code is None:
            code = proc.poll()
            if code is not None:
                break
            if os.path.exists(os.path.join(OUT, "status.txt")) and status_seen is None:
                status_seen = time.monotonic()
            # /KILLALL normally ends HexChat; stop it if it lingers after the plugin finished.
            if (status_seen and time.monotonic() - status_seen > 15) or time.monotonic() > deadline:
                proc.terminate()
                try:
                    code = proc.wait(10)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    code = proc.wait()
                if not status_seen:
                    write("status.txt", "error client hung past the backstop\n")
                    xvfb.terminate()
                    return 4
                code = 0
            time.sleep(0.5)
    xvfb.terminate()
    if os.path.isdir(os.path.join(cfg, "logs")):
        try:
            shutil.copytree(os.path.join(cfg, "logs"), os.path.join(OUT, "hexchat-logs"), dirs_exist_ok=True)
        except (OSError, shutil.Error) as e:  # evidence only; never fail the run on it
            print(f"m11: could not copy HexChat logs: {e}", file=sys.stderr)
    status = ""
    if os.path.exists(os.path.join(OUT, "status.txt")):
        with open(os.path.join(OUT, "status.txt")) as f:
            status = f.read().strip()
    print(f"m11: hexchat exit {code}, status: {status}", flush=True)
    if code != 0 and not status:
        return 4
    return 0 if status.startswith("ok") and code == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
