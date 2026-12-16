# SPDX-License-Identifier: GPL-3.0-or-later
"""M11 sender entry point for KVIrc.

Research artifact, standard library only. Checks the sender contract's
environment, records the version, prepares a KVIrc settings directory so no
setup wizard or startup dialog opens (rc file with LocalKvircDirectory and the
numeric SourcesDate, config/main.kvc without startup dialogs), starts Xvfb and
KVIrc with -e "parse m11_sender.kvs". The KVS script does the IRC and DCC
work. The result maps to the contract's exit codes:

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
    ver = subprocess.run(["kvirc", "--version"], capture_output=True, text=True).stdout.strip()
    ver = " ".join(ver.splitlines()[:1])
    pkg = subprocess.run(["dpkg-query", "-W", "-f", "${Version}", "kvirc"],
                         capture_output=True, text=True).stdout.strip()
    write("version.txt", f"{ver} (Debian package kvirc {pkg})\n")
    env = check_env()
    local = os.path.join(STATE, "kvirc")
    os.makedirs(os.path.join(local, "config"), exist_ok=True)
    rc = os.path.join(STATE, "kvircrc")
    # KVIrc reads SourcesDate as an unsigned number: the hex date 0x20160102 of 5.2.6.
    with open(rc, "w") as f:
        f.write(f"[Main]\nLocalKvircDirectory={local}\nSourcesDate={0x20160102}\n")
    main = {
        "Frame": {"DoNotSuggestRestoreDefaultScript": "true",
                  "ShowServersConnectDialogOnStart": "false", "ShowTipAtStartup": "false"},
        "User": {"Nickname1": env["NICK"], "Username": env["NICK"], "Realname": "M11 sender"},
        "Logging": {"AutoLogConsole": "true"},
    }
    with open(os.path.join(local, "config", "main.kvc"), "w") as f:
        for group, kv in main.items():
            f.write(f"[{group}]\n" + "".join(f"{k}={v}\n" for k, v in kv.items()))
    timeout = int(env["TIMEOUT_S"])
    xlog = open(os.path.join(OUT, "xvfb.log"), "w")
    xvfb = subprocess.Popen(["Xvfb", ":99", "-screen", "0", "1024x768x24", "-nolisten", "tcp"],
                            stdin=subprocess.DEVNULL, stdout=xlog, stderr=subprocess.STDOUT)
    time.sleep(1.5)
    cenv = dict(os.environ, DISPLAY=":99")
    with open(os.path.join(OUT, "kvirc-stdout.log"), "w") as log:
        proc = subprocess.Popen(["kvirc", "-f", "-n", rc, "-e", "parse -e /opt/m11/m11_sender.kvs"],
                                stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT,
                                env=cenv)
        code = None
        deadline = time.monotonic() + timeout + 120
        status_seen = None
        while code is None:
            code = proc.poll()
            if code is not None:
                break
            if os.path.exists(os.path.join(OUT, "status.txt")) and status_seen is None:
                status_seen = time.monotonic()
            # quit -q normally ends KVIrc; stop it if it lingers after the script finished.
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
    if os.path.isdir(os.path.join(local, "log")):
        try:
            shutil.copytree(os.path.join(local, "log"), os.path.join(OUT, "kvirc-logs"), dirs_exist_ok=True)
        except (OSError, shutil.Error) as e:  # evidence only; never fail the run on it
            print(f"m11: could not copy KVIrc logs: {e}", file=sys.stderr)
    status = ""
    if os.path.exists(os.path.join(OUT, "status.txt")):
        with open(os.path.join(OUT, "status.txt")) as f:
            status = f.read().strip()
    print(f"m11: kvirc exit {code}, status: {status}", flush=True)
    if code != 0 and not status:
        return 4
    return 0 if status.startswith("ok") and code == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
