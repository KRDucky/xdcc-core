# SPDX-License-Identifier: GPL-3.0-or-later
# M11 Tier 1 sender: irssi from Debian trixie in a detached tmux, driven by an irssi Perl script.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
ARG IRSSI_VERSION=1.4.5-1+b5
RUN apt-get update && apt-get install -y --no-install-recommends \
        irssi=${IRSSI_VERSION} tmux python3 \
    && rm -rf /var/lib/apt/lists/*
COPY entry.py m11_sender.pl /opt/m11/
# Any uid works (run with --user to match the owner of /out); state lives in the container's /tmp.
ENV HOME=/tmp/sender USER=m11 LANG=C.UTF-8
USER 10002
ENTRYPOINT ["python3", "-I", "/opt/m11/entry.py"]
