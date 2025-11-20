#!/bin/bash

# 测试无缓存构建脚本

echo "=== 测试无缓存构建 ==="

# 清理现有缓存
echo "1. 清理现有缓存..."
docker buildx prune -f
rm -rf /tmp/.buildx-cache

# 运行构建脚本
echo "2. 运行构建脚本..."
./scripts/build-multiarch.sh build

# 检查镜像时间
echo "3. 检查镜像创建时间..."
docker inspect binrc/headcni:latest --format='{{.Created}}'

echo "4. 当前时间..."
date

echo "=== 测试完成 ==="