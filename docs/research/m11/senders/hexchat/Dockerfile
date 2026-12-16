# SPDX-License-Identifier: GPL-3.0-or-later
# M11 Tier 1 sender: HexChat (GTK) from Debian trixie under Xvfb, driven by a HexChat Python plugin.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
ARG HEXCHAT_VERSION=2.16.2-1+b6
RUN apt-get update && apt-get install -y --no-install-recommends \
        hexchat=${HEXCHAT_VERSION} hexchat-common=2.16.2-1 hexchat-python3=${HEXCHAT_VERSION} \
        xvfb python3 \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /tmp/.X11-unix && chmod 1777 /tmp/.X11-unix
COPY entry.py m11_sender.py /opt/m11/
# Any uid works (run with --user to match the owner of /out); state lives in the container's /tmp.
ENV HOME=/tmp/sender LANG=C.UTF-8 NO_AT_BRIDGE=1
USER 10002
ENTRYPOINT ["python3", "-I", "/opt/m11/entry.py"]
