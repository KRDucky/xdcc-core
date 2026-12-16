# SPDX-License-Identifier: GPL-3.0-or-later
# M11 Tier 1 sender: KVIrc (Qt) from Debian trixie under Xvfb, driven by a KVS script.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
ARG KVIRC_VERSION=4:5.2.6-2+b1
RUN apt-get update && apt-get install -y --no-install-recommends \
        kvirc=${KVIRC_VERSION} kvirc-data=4:5.2.6-2 xvfb python3 \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /tmp/.X11-unix && chmod 1777 /tmp/.X11-unix
COPY entry.py m11_sender.kvs /opt/m11/
# Any uid works (run with --user to match the owner of /out); state lives in the container's /tmp.
ENV HOME=/tmp/sender LANG=C.UTF-8 QT_QPA_PLATFORM=xcb NO_AT_BRIDGE=1
USER 10002
ENTRYPOINT ["python3", "-I", "/opt/m11/entry.py"]
