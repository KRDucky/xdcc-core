# SPDX-License-Identifier: GPL-3.0-or-later
# E1 local IRC server: ngircd from the distribution, no TLS, no services.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update && apt-get install -y --no-install-recommends ngircd \
    && rm -rf /var/lib/apt/lists/*
COPY ngircd.conf /etc/ngircd/ngircd.conf
EXPOSE 6667
CMD ["/usr/sbin/ngircd", "--nodaemon", "--config", "/etc/ngircd/ngircd.conf"]
