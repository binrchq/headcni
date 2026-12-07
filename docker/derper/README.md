# derper (自建)

从仓库内的 tailscale fork (`tailscale/`) 静态编译 `cmd/derper`，替换原先的
`ghcr.io/slchris/derp-server:latest`（停留在 tailscale v1.94.1）。

## 为什么

- 保证 derper 与 headcni/tailscaled 同版本（v1.106.4），避免协议与行为漂移
- `:latest` 会漂移：升级前 der01/der03 与 der02 的镜像 digest 就不一致
- 健康检查可修：旧镜像探测 `http://localhost:${DERP_HTTP_PORT}/`，而 `DERP_HTTP_PORT=-1`
  已关闭，永久 unhealthy

## 构建

```bash
# 1) 静态编译（Alpine 是 musl，必须 CGO_ENABLED=0）
cd tailscale && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /tmp/derp/derper ./cmd/derper
cp /tmp/derp/derper <本目录>/derper

# 2) 构建并推送
docker buildx build --platform linux/amd64 \
  -t registry.cn-hongkong.aliyuncs.com/binrc/derper:v1.106.4 \
  -t registry.cn-hongkong.aliyuncs.com/binrcbase/derper:v1.106.4 --push .
```

环境变量契约与原镜像完全一致：`DERP_DOMAIN / DERP_ADDR / DERP_STUN_PORT /
DERP_HTTP_PORT / DERP_VERIFY_CLIENTS / DERP_CERT_MODE / DERP_CERT_DIR /
DERP_MESH_WITH / DERP_MESH_PSK_FILE`。

`-mesh-with` / `-mesh-psk-file` 是上游 derper 原生 flag（`cmd/derper/mesh.go`），
不是第三方魔改，所以自建镜像不丢 mesh 能力。

## 运行参数（三台一致，仅域名/证书不同）

```bash
docker run -d --name derper --restart always \
  -p 3478:3478/udp -p 9443:443 \
  -e DERP_CERT_DIR=/app/certs -e DERP_ADDR=:443 -e DERP_STUN_PORT=3478 \
  -e DERP_DOMAIN=derXX.binrc.com \
  -e DERP_MESH_WITH=<其余两台>:9443 \
  -e DERP_STUN=true -e DERP_HTTP_PORT=-1 -e DERP_VERIFY_CLIENTS=false \
  -e DERP_CERT_MODE=manual -e DERP_MESH_PSK_FILE=/app/certs/mesh.psk -e TZ=UTC \
  -v /root/derp-config/entrypoint-mesh.sh:/app/entrypoint.sh:ro \
  -v /root/derp-config/mesh.psk:/app/certs/mesh.psk:ro \
  -v /etc/letsencrypt/live/binrc.com/fullchain.pem:/app/certs/derXX.binrc.com.crt:ro \
  -v /etc/letsencrypt/live/binrc.com/privkey.pem:/app/certs/derXX.binrc.com.key:ro \
  registry.cn-hongkong.aliyuncs.com/binrc/derper:v1.106.4
```
