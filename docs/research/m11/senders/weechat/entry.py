# SPDX-License-Identifier: GPL-3.0-or-later
"""M11 sender entry point for WeeChat (headless).

Research artifact, standard library only. Checks the sender contract's
environment, records the version, starts weechat-headless with the M11 Python
script (m11_sender.py), which does the IRC and DCC work, and maps the result
to the contract's exit codes:

  0 quit by TARGET or TIMEOUT_S reached    1 client-level failure (see status.txt)
  2 bad environment                        3 MODE not supported by this client
  4 client crashed or hung past the backstop
"""
import ipaddress
import os
import re
import subprocess
import sys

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
    ver = subprocess.run(["weechat-headless", "--version"], capture_output=True, text=True).stdout.strip()
    pkg = subprocess.run(["dpkg-query", "-W", "-f", "${Version}", "weechat-headless"],
                         capture_output=True, text=True).stdout.strip()
    write("version.txt", f"WeeChat {ver} (Debian package weechat-headless {pkg})\n")
    env = check_env()
    if env["MODE"] == "passive":
        write("unsupported.txt",
              "passive: WeeChat cannot initiate a passive (reverse, port 0 + token) DCC SEND. "
              "/dcc send always listens and offers ip/port; WeeChat only answers passive offers "
              "as a receiver.\n")
        write("status.txt", "unsupported passive\n")
        return 3
    os.makedirs(STATE, exist_ok=True)
    timeout = int(env["TIMEOUT_S"])
    cmd = ["weechat-headless", "--stdout", "--dir", os.path.join(STATE, "wee"),
           "-r", "/python load /opt/m11/m11_sender.py"]
    with open(os.path.join(OUT, "weechat-stdout.log"), "w") as log:
        proc = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT)
        try:
            code = proc.wait(timeout=timeout + 120)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
            write("status.txt", "error client hung past the backstop\n")
            return 4
    status = ""
    if os.path.exists(os.path.join(OUT, "status.txt")):
        with open(os.path.join(OUT, "status.txt")) as f:
            status = f.read().strip()
    print(f"m11: weechat exit {code}, status: {status}", flush=True)
    if code != 0 and not status:
        return 4
    return 0 if status.startswith("ok") and code == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
