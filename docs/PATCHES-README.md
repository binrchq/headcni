# HeadCNI MTU 和 Host 模式修复补丁

## 快速应用

```bash
cd /coreon/tails/headcni

# 应用所有补丁
git am 0001-pass-mtu-to-tailscale.patch
git am 0002-add-dynamic-mtu-update.patch
git am 0003-remove-host-mode.patch

# 或者一次性应用
git am 000*.patch
```

## 补丁说明

### 0001-pass-mtu-to-tailscale.patch
- **功能**: 将 values.yaml 中的 MTU 配置传递给 tailscale-tune
- **修改**: 在启动 tailscaled 时添加 `TS_DEBUG_MTU` 环境变量
- **文件**: 
  - `pkg/backend/tailscale/service.go` (+13行)
  - `pkg/daemon/service_tailscalemgr.go` (+1行)

### 0002-add-dynamic-mtu-update.patch
- **功能**: 支持运行时动态更新 MTU（通过 SIGHUP 触发）
- **修改**: 
  - 添加 `Reload()` 方法到 CNI 和 Tailscale 服务
  - 实现 `updateNetworkInterfacesMTU()` 和 `updateTailscaleMTU()`
- **文件**:
  - `pkg/daemon/daemon.go` (+7行)
  - `pkg/daemon/service_cnimgr.go` (+79行)
  - `pkg/daemon/service_tailscalemgr.go` (+62行)

### 0003-remove-host-mode.patch
- **功能**: 移除废弃的 host 模式支持
- **修改**: 删除所有 host 模式相关代码和配置
- **文件**:
  - `cmd/daemon/config/config.go` (-11行)
  - `pkg/backend/tailscale/service.go` (-39行)
  - `pkg/constants/server.go` (-3行)
  - `pkg/daemon/service_headscalemonit.go` (-12行)
  - `pkg/daemon/service_tailscalemgr.go` (-113行)

## 验证

### 1. 编译测试

```bash
cd /coreon/tails/headcni
make build

# 应该成功编译，无错误
```

### 2. 部署测试

```bash
# 构建镜像
docker build -t your-registry/headcni:mtu-fix .
docker push your-registry/headcni:mtu-fix

# 更新配置
helm upgrade headcni /coreon/tails/chart \
  --set image.repository=your-registry/headcni:mtu-fix \
  --set config.tailscale.mtu=1400 \
  --set config.network.mtu=1400 \
  --reuse-values

# 重启
kubectl rollout restart ds/headcni -n kube-system
```

### 3. 验证 MTU 传递

```bash
# 检查 Tailscale TUN 设备 MTU
kubectl exec -n kube-system ds/headcni -- ip link show tailscale1 | grep mtu
# 应该显示: mtu 1400

# 检查环境变量
kubectl exec -n kube-system ds/headcni -- ps aux | grep tailscaled
kubectl exec -n kube-system ds/headcni -- cat /proc/$(pgrep tailscaled)/environ | tr '\0' '\n' | grep TS_DEBUG_MTU
# 应该显示: TS_DEBUG_MTU=1400
```

### 4. 验证动态更新

```bash
# 更新 MTU 配置
helm upgrade headcni /coreon/tails/chart \
  --set config.tailscale.mtu=1380 \
  --set config.network.mtu=1380 \
  --reuse-values

# 发送 SIGHUP 触发重载
kubectl exec -n kube-system ds/headcni -- kill -HUP 1

# 等待 5 秒后检查
sleep 5
kubectl exec -n kube-system ds/headcni -- ip link show tailscale1 | grep mtu
# 应该显示: mtu 1380

# 查看日志
kubectl logs -n kube-system ds/headcni --tail=50 | grep -i mtu
# 应该看到:
# "Tailscale MTU changed from 1400 to 1380"
# "Updated Tailscale interface tailscale1 MTU from 1400 to 1380"
# "Updating network interfaces MTU to 1380"
```

### 5. 验证 Host 模式已移除

```bash
# 尝试设置 host 模式（应该失败或被忽略）
helm upgrade headcni /coreon/tails/chart \
  --set config.tailscale.mode=host
# 配置应该被拒绝或忽略

# 检查日志中没有 host 模式
kubectl logs -n kube-system ds/headcni | grep -i "host mode"
# 应该没有输出
```

## 回滚

如果需要回滚补丁：

```bash
cd /coreon/tails/headcni

# 回滚最后一个补丁
git reset --hard HEAD~1

# 回滚所有三个补丁
git reset --hard HEAD~3

# 或者使用 git revert
git revert HEAD~2..HEAD
```

## 注意事项

1. **Pod 需要重建**: MTU 动态更新只影响宿主机的网络接口（tailscale1、cni0、veth），已经运行的 Pod 内部的 eth0 MTU 不会改变。需要重建 Pod：
   ```bash
   kubectl delete pods --all -n <namespace>
   ```

2. **推荐 MTU 值**: 
   - 标准以太网: 1420
   - PPPoE 家庭网络: 1400
   - 保守/未知环境: 1280

3. **Host 模式迁移**: 如果之前使用 host 模式，应用补丁后需要切换到 daemon 模式：
   ```yaml
   # values.yaml - 移除 mode 配置
   config:
     tailscale:
       # mode: "daemon"  # 不再需要这个配置
       mtu: 1400
   ```

## 问题排查

如果遇到问题，检查：

```bash
# 1. 查看 HeadCNI 日志
kubectl logs -n kube-system ds/headcni

# 2. 检查 Tailscale 是否运行
kubectl exec -n kube-system ds/headcni -- ps aux | grep tailscaled

# 3. 检查网络接口
kubectl exec -n kube-system ds/headcni -- ip link show

# 4. 测试网络连通性
kubectl run test --image=busybox --rm -it -- ping -c 5 8.8.8.8
```

## 相关文档

- [MTU 配置问题分析](/coreon/tails/docs/mtu-configuration-fix.md)
- [Tailscale MTU 推荐](/coreon/tails/docs/tailscale-mtu-recommendations.md)
- [家庭网络 MTU 指南](/coreon/tails/docs/home-network-mtu-guide.md)
- [CNI MTU 一致性](/coreon/tails/docs/cni-mtu-consistency.md)

---

**作者**: HeadCNI Team  
**日期**: 2026-06-22  
**版本**: 1.0
