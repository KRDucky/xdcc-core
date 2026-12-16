# SPDX-License-Identifier: GPL-3.0-or-later
# E1 optional sender: WeeChat headless from the distribution.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update && apt-get install -y --no-install-recommends weechat-headless weechat-plugins \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -u 10002 w
USER w
WORKDIR /home/w
ENTRYPOINT ["weechat-headless", "--stdout", "--dir", "/tmp/wee"]
