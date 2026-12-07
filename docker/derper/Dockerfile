FROM docker.m.daocloud.io/library/alpine:3.20
RUN apk add --no-cache ca-certificates curl netcat-openbsd tzdata
COPY derper /app/derper
COPY entrypoint.sh /app/entrypoint.sh
RUN chmod +x /app/derper /app/entrypoint.sh && mkdir -p /app/certs
LABEL org.opencontainers.image.title="derper" \
      org.opencontainers.image.description="Tailscale DERP server with mesh support, built from the headcni fork" \
      org.opencontainers.image.version="1.106.4"
HEALTHCHECK --interval=30s --timeout=10s --start-period=5s --retries=3 CMD nc -z 127.0.0.1 443 || exit 1
ENTRYPOINT ["/app/entrypoint.sh"]
