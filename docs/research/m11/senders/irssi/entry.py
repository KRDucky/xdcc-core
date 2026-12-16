# SPDX-License-Identifier: GPL-3.0-or-later
"""M11 sender entry point for irssi.

Research artifact, standard library only. Checks the sender contract's
environment, records the version, and starts irssi inside a detached tmux
session (irssi needs a terminal; there is no headless mode) with the M11 Perl
script (m11_sender.pl) in its autorun directory. The script does the IRC and
DCC work. The result maps to the contract's exit codes:

  0 quit by TARGET or TIMEOUT_S reached    1 client-level failure (see status.txt)
  2 bad environment                        3 MODE not supported by this client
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
    ver = subprocess.run(["irssi", "--version"], capture_output=True, text=True).stdout.strip()
    pkg = subprocess.run(["dpkg-query", "-W", "-f", "${Version}", "irssi"],
                         capture_output=True, text=True).stdout.strip()
    write("version.txt", f"{ver} (Debian package irssi {pkg})\n")
    env = check_env()
    home = os.path.join(STATE, "irssi")
    os.makedirs(os.path.join(home, "scripts", "autorun"), exist_ok=True)
    shutil.copy("/opt/m11/m11_sender.pl", os.path.join(home, "scripts", "autorun"))
    rc_file = os.path.join(STATE, "irssi.rc")
    timeout = int(env["TIMEOUT_S"])
    inner = f"irssi --home={home} --noconnect; echo $? > {rc_file}"
    tmux = ["tmux", "-S", os.path.join(STATE, "tmux.sock")]
    subprocess.run(tmux + ["-f", "/dev/null", "new-session", "-d", "-s", "m11", "-x", "200", "-y", "50",
                           "-e", "TERM=screen", inner], check=True)
    deadline = time.monotonic() + timeout + 120
    while not os.path.exists(rc_file):
        if time.monotonic() > deadline:
            subprocess.run(tmux + ["kill-server"], check=False)
            write("status.txt", "error client hung past the backstop\n")
            return 4
        alive = subprocess.run(tmux + ["has-session", "-t", "m11"], capture_output=True).returncode == 0
        if not alive and not os.path.exists(rc_file):
            time.sleep(0.5)
            if not os.path.exists(rc_file):
                write("status.txt", "error irssi session vanished\n")
                return 4
        time.sleep(0.5)
    with open(rc_file) as f:
        code = int(f.read().strip() or "255")
    status = ""
    if os.path.exists(os.path.join(OUT, "status.txt")):
        with open(os.path.join(OUT, "status.txt")) as f:
            status = f.read().strip()
    print(f"m11: irssi exit {code}, status: {status}", flush=True)
    if code != 0 and not status:
        return 4
    return 0 if status.startswith("ok") and code == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
