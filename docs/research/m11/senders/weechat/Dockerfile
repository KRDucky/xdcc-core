# SPDX-License-Identifier: GPL-3.0-or-later
# M11 Tier 1 sender: WeeChat (headless) from Debian trixie, driven by a WeeChat Python script.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
ARG WEECHAT_VERSION=4.6.3-1
RUN apt-get update && apt-get install -y --no-install-recommends \
        weechat-headless=${WEECHAT_VERSION} weechat-plugins=${WEECHAT_VERSION} \
        weechat-python=${WEECHAT_VERSION} python3 \
    && rm -rf /var/lib/apt/lists/*
COPY entry.py m11_sender.py /opt/m11/
# Any uid works (run with --user to match the owner of /out); state lives in the container's /tmp.
ENV HOME=/tmp/sender
USER 10002
ENTRYPOINT ["python3", "-I", "/opt/m11/entry.py"]
