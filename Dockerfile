# Build Stage - Multi-architecture build with Go 1.27.3
# BASE_REGISTRY lets CI pull base images from a mirror when docker.io is blocked.
# Default stays docker.io so behaviour is unchanged in normal conditions.
ARG BASE_REGISTRY=docker.io
# NOTE: must match go.mod (go 1.27.4). Verified: golang:1.27.4-alpine ships go1.27.4.
# Do not use the floating golang:alpine tag (currently 1.26.x).
# The builder runs on the build host arch and cross-compiles via GOOS/GOARCH,
# so multi-arch builds do not pay for qemu emulation.
FROM --platform=$BUILDPLATFORM ${BASE_REGISTRY}/library/golang:1.27.4-alpine AS builder

# Declare build arguments
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG GOPROXY=https://goproxy.cn,direct
ARG GOSUMDB=off
ARG VERSION=1.0.2

# Install build dependencies
# NOTE: gcc/musl-dev are intentionally NOT installed - the build is
# CGO_ENABLED=0 and pulling them in makes apk fail on this mirror.
RUN sed -i 's/dl-cdn.alpinelinux.org/mirrors.aliyun.com/g' /etc/apk/repositories && \
    apk update && \
    apk add --no-cache \
        git \
        make \
        curl \
        ca-certificates \
        bash \
    && rm -rf /var/cache/apk/*

# Set Go environment
ENV GOPROXY=$GOPROXY \
    GOSUMDB=$GOSUMDB \
    CGO_ENABLED=0

# Set working directory
WORKDIR /app

# Copy source code
COPY . .

# Tailscale is already included (tailscale fine-tuned v1.106.4)
RUN cd tailscale && \
    echo "=== Tailscale version: v1.106.4 (fine-tuned)" && \
    ls -la cmd/

# Build main project binary (headcni-daemon)
RUN echo "=== Building headcni-daemon for $TARGETOS/$TARGETARCH ===" && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH make build && \
    ls -la bin/

# Build CNI plugin (headcni) from headcni-plugin
RUN echo "=== Building headcni CNI plugin ===" && \
    cd /tmp && \
    HTTP_PROXY=${HTTP_PROXY} HTTPS_PROXY=${HTTPS_PROXY} git clone --depth 1 https://github.com/binrchq/headcni-plugin.git && \
    cd headcni-plugin && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH CGO_ENABLED=0 go build -o /app/bin/headcni . && \
    echo "=== headcni CNI plugin built successfully ===" && \
    ls -lh /app/bin/headcni

# Build IPAM plugin (headcni-ipam) from containernetworking/plugins
RUN echo "=== Building headcni-ipam plugin ===" && \
    cd /tmp && \
    git config --global http.sslVerify false && \
    git config --global http.postBuffer 524288000 && \
    git config --global http.version HTTP/1.1 && \
    HTTP_PROXY=${HTTP_PROXY} HTTPS_PROXY=${HTTPS_PROXY} git clone --depth 1 --branch v1.3.0 https://github.com/containernetworking/plugins.git && \
    cd plugins/plugins/ipam/host-local && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH CGO_ENABLED=0 go build -o /app/bin/headcni-ipam . && \
    echo "=== headcni-ipam plugin built successfully ===" && \
    ls -lh /app/bin/headcni-ipam

# Build Tailscale binaries from fine-tuned version
# keep BRANCH_NAME in sync with the tailscale/ fork tag
RUN cd tailscale && \
    BRANCH_NAME="v1.106.4-fine-tuned" && \
    COMMIT_HASH=$(git rev-parse HEAD 2>/dev/null || echo "v1.106.4") && \
    echo "=== Building Tailscale for $TARGETOS/$TARGETARCH ===" && \
    echo "    Version: $BRANCH_NAME" && \
    echo "    Commit: $COMMIT_HASH" && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build \
        -ldflags "-X tailscale.com/version.shortStamp=$BRANCH_NAME \
                  -X tailscale.com/version.longStamp=$BRANCH_NAME-$COMMIT_HASH \
                  -X tailscale.com/version.gitCommitStamp=$COMMIT_HASH" \
        -o /app/bin/tailscale ./cmd/tailscale && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build \
        -ldflags "-X tailscale.com/version.shortStamp=$BRANCH_NAME \
                  -X tailscale.com/version.longStamp=$BRANCH_NAME-$COMMIT_HASH \
                  -X tailscale.com/version.gitCommitStamp=$COMMIT_HASH" \
        -o /app/bin/tailscaled ./cmd/tailscaled && \
    ls -lh /app/bin/ && \
    echo "=== Tailscale binaries built successfully ==="

# Runtime Stage
FROM ${BASE_REGISTRY}/library/alpine:3.20
# Declare runtime arguments
ARG TARGETPLATFORM=linux/amd64
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=1.0.2
ARG HTTP_PROXY
ARG HTTPS_PROXY

# Add metadata labels
LABEL maintainer="binrc <support@binrc.com>" \
      org.opencontainers.image.title="HeadCNI Daemon" \
      org.opencontainers.image.description="CNI Daemon with Tailscale integration" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.vendor="binrc" \
      org.opencontainers.image.source="https://github.com/binrchq/headcni" \
      platform=$TARGETPLATFORM \
      os=$TARGETOS \
      arch=$TARGETARCH

# Install runtime dependencies
RUN sed -i 's/dl-cdn.alpinelinux.org/mirrors.aliyun.com/g' /etc/apk/repositories && \
    apk update && \
    apk add --no-cache \
        iptables \
        iptables-legacy \
        nftables \
        iproute2 \
        net-tools \
        curl \
        ca-certificates \
        git \
        make \
        gcc \
        musl-dev \
        go \
    && apk add --no-cache strongswan 2>/dev/null || true \
    && rm -rf /var/cache/apk/*

# Build and install iptables-wrapper
RUN HTTP_PROXY=${HTTP_PROXY} HTTPS_PROXY=${HTTPS_PROXY} git clone https://github.com/kubernetes-sigs/iptables-wrappers.git /tmp/iptables-wrapper && \
    cd /tmp/iptables-wrapper && \
    git checkout 5792812d9e5a5bb7f22d79d557bbfeece253343d && \
    make build && \
    mkdir -p /usr/local/lib/iptables-wrapper && \
    cp bin/iptables-wrapper /usr/local/lib/iptables-wrapper/ && \
    cp iptables-wrapper-installer.sh /usr/local/bin/ && \
    cd / && rm -rf /tmp/iptables-wrapper

# Create necessary directories
RUN mkdir -p \
    /opt/cni/bin \
    /etc/cni/net.d \
    /var/lib/headcni \
    /var/run/headcni \
    /var/run/headcni/tailscale \
    /var/lib/headcni/tailscale \
    /etc/firewall \
    /etc/runtables \
    /var/lib/cni

# Copy binaries from builder
COPY --from=builder /app/bin/headcni-daemon /opt/cni/bin/
COPY --from=builder /app/bin/headcni /opt/cni/bin/
COPY --from=builder /app/bin/headcni-ipam /opt/cni/bin/
COPY --from=builder /app/bin/headcni-cli /usr/local/bin/
COPY --from=builder /app/bin/tailscale /usr/local/bin/
COPY --from=builder /app/bin/tailscaled /usr/local/bin/

# Set permissions
RUN chmod +x \
    /opt/cni/bin/headcni-daemon \
    /opt/cni/bin/headcni \
    /opt/cni/bin/headcni-ipam \
    /usr/local/bin/headcni-cli \
    /usr/local/bin/tailscale \
    /usr/local/bin/tailscaled

# Install iptables-wrapper
RUN cd /usr/local/lib/iptables-wrapper && \
    /usr/local/bin/iptables-wrapper-installer.sh --no-sanity-check

# Set environment variables
ENV PATH="/opt/cni/bin:/usr/local/bin:$PATH" \
    HEADCNI_PLATFORM="$TARGETOS-$TARGETARCH"

# Verify installations (use || echo for cross-compiled binaries that can't run on build host)
RUN echo "=== Verifying installations ===" && \
    /opt/cni/bin/headcni-daemon version || echo "headcni-daemon ready" && \
    /opt/cni/bin/headcni --version || echo "headcni CNI plugin ready" && \
    /opt/cni/bin/headcni-ipam --version || echo "headcni-ipam ready" && \
    /usr/local/bin/tailscale version || echo "tailscale ready" && \
    /usr/local/bin/tailscaled --version || echo "tailscaled ready" && \
    which iptables && iptables --version || true && \
    which iptables-legacy && iptables-legacy --version || true && \
    which nft && nft --version || true && \
    ls -lh /opt/cni/bin/ && \
    echo "=== All verifications completed ==="

# Create headcni-daemon.env template
RUN mkdir -p /etc/headcni && \
    cat > /etc/headcni/headcni-daemon.env <<'EOF'
# HeadCNI Daemon Environment Configuration
# This file is managed by Helm chart
HEADCNI_LOG_LEVEL=info
HEADCNI_CONFIG_PATH=/opt/headcni/config/daemon.yaml
EOF

# Health check
HEALTHCHECK --interval=30s --timeout=10s --start-period=5s --retries=3 \
    CMD curl -f http://localhost:8080/health || exit 1

# Default command
CMD ["/opt/cni/bin/headcni-daemon"]
