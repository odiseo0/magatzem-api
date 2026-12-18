# Hardened Gotenberg v8 image for magatzem-api PDF generation.
# Pinned to 8.32+ (never floating :8) to mitigate CVE-2026-42595 /tmp traversal.
# Source: https://gotenberg.dev/docs/configuration
FROM gotenberg/gotenberg:8.32

USER root
RUN apt-get update && \
    apt-get install -y --no-install-recommends \
        fonts-dejavu-core \
        fonts-liberation \
        fonts-noto-core && \
    rm -rf /var/lib/apt/lists/*
USER gotenberg

EXPOSE 3000

CMD [ \
    "gotenberg", \
    "--chromium-disable-javascript=true", \
    "--chromium-deny-private-ips=true", \
    "--chromium-deny-public-ips=true", \
    "--chromium-deny-list=^file:(?!///tmp/).*", \
    "--chromium-restart-after=500", \
    "--chromium-max-queue-size=20", \
    "--libreoffice-disable-routes=true", \
    "--api-timeout=25s" \
]
